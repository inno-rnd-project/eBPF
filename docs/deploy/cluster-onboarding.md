# 신규 클러스터 온보딩 runbook

본 문서는 netobs 관측 스택 (netobs-agent 와 gpuobs-agent 와 correlation-exporter 와 rca-summarizer) 을 새 Kubernetes 클러스터에 올리는 절차다. 컴포넌트별 복사용 템플릿 (`deploy/<comp>/overlays/_template`) 과 일괄 배포 스크립트 (`scripts/deploy-cluster.sh`, #288) 를 전제로 하며, overlay 이름 규약은 `deploy/<comp>/overlays/<cluster>` 다. dev 전용 workload-injector 와 Grafana sidecar 의존인 dashboards 패키지는 본 절차 밖이다.

## 전제 조건

배포 전에 타깃 클러스터가 다음을 갖춰야 한다. 스크립트 preflight 가 일부를 점검하지만 생성하지는 않는다.

- 커널: 기능별 하한이 다르므로 [kernel-matrix.md](kernel-matrix.md) 를 따른다. 실질 하한은 event 수집 (BPF ringbuf) 의 5.8 이고 CUDA/NCCL uprobe 는 6.6 이 필요하며, `/sys/kernel/btf/vmlinux` 노출 (`CONFIG_DEBUG_INFO_BTF=y`) 이 전제다
- NVIDIA runtime: GPU 노드에 NVIDIA driver 와 container toolkit (GPU Operator 또는 수동 설치) 이 있어야 gpuobs-agent 가 NVML 을 질의한다
- Prometheus Operator: kube-prometheus-stack 류가 설치되어 `servicemonitors` 와 `prometheusrules` 와 `prometheuses` CRD 가 존재해야 한다
- 외부 exporter 메트릭: recording rule 과 correlation-exporter 가 아래 [외부 exporter 메트릭 의존](#외부-exporter-메트릭-의존) 표의 메트릭에 의존한다. 배포 스크립트 preflight 가 대표 메트릭의 존재를 점검해 부재 시 영향 범위를 경고한다 (배포는 진행)
- 로컬 도구: `kubectl` (kustomize 내장) 과 대상 클러스터 kube context

## 외부 exporter 메트릭 의존

kube-state-metrics 와 cadvisor 와 node_exporter 는 kube-prometheus-stack 번들이라 대부분의 클러스터에 존재하지만, dcgm-exporter 는 별도 설치라 없는 클러스터에서는 해당 신호가 조용히 비활성된다.

| 메트릭 (대표) | 공급 exporter | 부재 시 영향 |
|---|---|---|
| `kube_pod_container_resource_limits`, `kube_pod_info` | kube-state-metrics (번들) | pod 단위 memory/cpu pressure score 계열 rule 이 빈 결과가 되고 gpu-rca 의 노드 pod 매칭이 비활성 |
| `container_cpu_cfs_*`, `container_memory_*`, `container_network_*`, `container_cpu_usage_seconds_total` | cadvisor (kubelet 내장, 번들 scrape) | cpu throttle 과 memory pressure 와 network 시계열 rule, node-vitals 프록시가 빈 결과 |
| `node_memory_MemAvailable_bytes`, `node_memory_MemTotal_bytes`, `node_uname_info` | node_exporter (번들) | 노드 실측 memory pressure 와 health (#274) 산출 불가. `node_uname_info` 는 node 라벨 조인이라 단독 부재로도 동일 영향 |
| `DCGM_FI_DEV_PCIE_REPLAY_COUNTER` | dcgm-exporter (별도 설치) | `node:dcgm_pcie_replay_score:5m` 이 비고 `GPUIdleWithDCGMPCIeReplay` alert 와 dcgm_pcie_replay cause 가 조용히 비활성 |

## 클러스터별 변경값

템플릿을 복사한 뒤 `CHANGEME` 주석 자리를 아래 표대로 채운다. 표에 없는 값은 base 기본값을 따른다.

| 값 | 위치 | 기본값 | 설명 |
|---|---|---|---|
| operator release 라벨 | 각 컴포넌트 `kustomization.yaml` 의 `labels` | `kube-prometheus-stack` | operator 의 `serviceMonitorSelector` / `ruleSelector` 가 보는 라벨. `helm ls -n monitoring` 의 release 이름과 일치해야 하며 어긋나면 메트릭과 rule 이 조용히 누락된다. `includeSelectors: false` 라 selector 에는 주입되지 않는다 |
| `PROMETHEUS_URL` | correlation 과 rca-summarizer 의 `patch-configmap.yaml` | in-cluster kube-prometheus-stack service | 타깃 클러스터의 Prometheus 주소. release 이름과 네임스페이스에 따라 service 명이 달라진다 |
| `RECONCILE_INTERVAL` | correlation 의 `patch-configmap.yaml` | `5m` | correlation 분석 cadence. series 수가 많은 대형 클러스터는 늘려 fetch 부하를 줄인다 |
| `NIC_CAPACITY_BYTES_PER_SEC` | netobs 의 `patch-daemonset.yaml` | `1.25e9` (10GbE) | network throughput score 정규화 분모. 25GbE 는 `3.125e9` |
| `GPU_POLL_INTERVAL` | gpuobs 의 `patch-daemonset.yaml` | `5s` | NVML 폴링 주기. GPU 수가 많은 노드는 늘린다 |
| gpuobs `nodeSelector` | gpuobs 의 `patch-daemonset.yaml` | `accelerator: nvidia` + opt-in 라벨 | gpuobs 를 GPU 노드로 한정하는 스케줄 라벨. GPU 노드 라벨 스킴이 다른 클러스터 (예: `nvidia.com/gpu.present`) 는 이 값을 맞춘다. non-GPU 노드 상주는 NVML init 실패 후 비활성 pod 만 남는 낭비다. GPU 노드의 `nvidia.com/gpu` taint 는 base toleration 이 허용한다 (#295) |
| CUDA/NCCL 라이브러리 경로 | gpuobs 의 `patch-daemonset.yaml` (env) | (empty = 자동 순회) | 미지정 시 Debian multiarch 와 RHEL lib64 와 GPU Operator driver 컨테이너 후보를 순회해 첫 실존 경로에 attach 한다 (#296). 후보 밖 특수 경로만 `GPUOBS_CUDA_LIBCUDA_PATH` 와 `GPUOBS_NCCL_LIB_PATH` 로 고정한다 |
| 이미지 `newTag` | 각 `kustomization.yaml` | 현재 `VERSION` | `make bump` 이 overlays 전체를 자동 갱신하므로 손대지 않는다 |
| control-plane 관측 포함 | 노드 라벨 (매니페스트 변경 없음) | 미포함 | control-plane 노드에 opt-in 라벨을 붙이면 netobs 가 배치된다 (#341, base 의 control-plane taint toleration 은 스케줄 허용만). apiserver 와 etcd 통신 관측이 열리고 master 의 hostNetwork pod 귀속은 cgroup 역매핑이 담당한다. etcd latency 에 민감한 환경은 라벨 미부여를 권고한다. gpuobs 는 GPU 가 없어 대상이 아니다 |

## 절차

1. 템플릿 복사. `<cluster>` 는 배포 스크립트에 넘길 overlay 이름이 된다.

   ```sh
   for comp in netobs gpuobs correlation rca-summarizer; do
     cp -r "deploy/$comp/overlays/_template" "deploy/$comp/overlays/<cluster>"
   done
   grep -rn CHANGEME deploy/*/overlays/<cluster>/
   ```

2. 위 변경값 표대로 `CHANGEME` 자리를 채우고 `kubectl kustomize deploy/<comp>/overlays/<cluster>` 로 렌더를 확인한다.

3. 관측 대상 노드를 라벨링한다. netobs 는 opt-in 라벨, gpuobs 는 GPU 라벨까지 요구한다.

   ```sh
   kubectl --context <ctx> label nodes <node...> observability.netobs/enabled=true
   kubectl --context <ctx> label nodes <gpu-node...> accelerator=nvidia
   ```

   dev overlay 를 쓰는 클러스터는 netobs 가 `observability.netobs/canary=true` 라벨 단독 opt-in 이라 (#312) 관측 대상 워커 전부에 canary 라벨을 부여한다. GPU 라벨은 gpuobs 전용이며 netobs 스케줄에 요구되지 않는다. control-plane 노드를 관측에 포함하려면 같은 opt-in 라벨을 붙인다 (#341, 위 변경값 표의 결정 기준 참고).

4. GHCR pull secret 을 생성한다. namespace 는 netobs base 가 생성하지만 secret 을 먼저 두려면 namespace 를 선생성한다.

   cluster에 넣는 token은 pull 전용으로 따로 발급한다. 이 secret은 노드의 kubelet이 읽으므로 hostPID로 도는 agent 나 노드가 침해되면 유출될 수 있고, 그때 피해가 "비공개 이미지 읽기" 로 끝나게 하려는 것이다.

   - 개인 계정의 token을 넣지 않는다. pull 전용 계정을 만들어 이 프로젝트의 패키지 (`netobs-agent`, `gpuobs-agent`, `correlation-exporter`, `workload-injector`, `rca-summarizer`)에만 Read를 준다 (Package settings의 Manage access). 다른 패키지나 저장소 권한은 주지 않는다
   - token은 classic PAT에 scope `read:packages` 하나만 넣고 만료일을 둔다 (GHCR은 fine-grained token을 받지 않는다). `write:packages`, `delete:packages`, `repo`는 넣지 않는다. 쓰기 권한이 있으면 유출 시 이미지를 덮어쓸 수 있고 cluster는 그 이미지를 host 권한으로 실행한다
   - `make image-push-*`에 쓰는 push token (`write:packages`)은 빌드하는 장비에만 두고 이 secret에 넣지 않는다. cluster 노드에서 push 했다면 끝난 뒤 `docker logout ghcr.io`로 노드의 자격 증명을 지운다
   - secret은 `ebpf-project`에만 둔다. 부하 pod namespace (`ebpf-stress`)에는 복제하지 않는다. 부하 pod는 공개 이미지만 쓴다

   token을 명령줄 인자로 쓰면 shell history와 프로세스 목록에 남으므로 파일에서 읽는다.

   ```sh
   kubectl --context <ctx> create namespace ebpf-project --dry-run=client -o yaml | kubectl --context <ctx> apply -f -
   # token을 한 줄로 담은 파일 (권한 600). 생성 후 지운다.
   kubectl --context <ctx> create secret docker-registry ghcr-creds -n ebpf-project \
     --docker-server=ghcr.io --docker-username=<pull-account> --docker-password="$(cat ./ghcr-pull-token)"
   rm ./ghcr-pull-token
   ```

   만료 전에 새 token으로 같은 명령을 `--dry-run=client -o yaml | kubectl apply -f -` 형태로 다시 적용해 교체한다. token이 만료되면 이미 떠 있는 pod는 영향이 없고, 이미지가 없는 노드로 옮겨 가는 pod가 `ImagePullBackOff`가 된다.

5. 일괄 배포를 실행한다. preflight 가 context 연결과 CRD 와 release 라벨 정합을 fail-fast 로 점검하고, 의존 순서 배포 후 rollout 과 Prometheus 채택까지 검증한다.

   ```sh
   make deploy-cluster ENV=<cluster> CONTEXT=<ctx>
   ```

6. 배포 후 확인. 스크립트의 자동 검증 (netobs-agent target 과 recording rule 채택) 에 더해 다음을 수동 확인한다.

   ```sh
   # 에이전트 target 이 모두 up 인지. 쿼리는 up{job=~"netobs-agent|gpuobs-agent"} 의 URL 인코딩으로,
   # 중괄호 등 RFC 비허용 문자를 apiserver 버전과 무관하게 안전히 전달한다.
   kubectl --context <ctx> get --raw \
     "/api/v1/namespaces/<monitoring-ns>/services/prometheus-operated:9090/proxy/api/v1/query?query=up%7Bjob%3D~%22netobs-agent%7Cgpuobs-agent%22%7D"
   # 합성 API 가 응답하는지 (노드 health 와 pressure 가 채워지기까지 recording rule 5m 윈도우 필요)
   kubectl --context <ctx> -n ebpf-project port-forward svc/correlation-exporter 9830:9830 &
   curl -s "http://127.0.0.1:9830/api/v1/overview"
   ```

## 노드 간 모니터링 포트 개방 (#430)

Prometheus가 상주하는 gpu 노드에서 나머지 노드의 host-network 엔드포인트를 scrape하므로, gpu 노드로부터의 인바운드가 노드 간 네트워크 계층(allowlist)에서 개방되어 있어야 한다. 2026-08 장애에서 gpu 노드가 나머지 3대보다 늦게 합류해 allowlist에서 누락됐고, 52개 target 중 15개(전부 타 노드 host-network 엔드포인트)가 down인 상태가 alert 없이 지속됐다. 양쪽 호스트의 iptables INPUT은 ACCEPT였고 SYN이 정상 송출되는데 대상 노드에 패킷이 0개 도달해, 차단 지점이 OS 방화벽이 아니라 노드 사이 네트워크 계층임이 진단됐다.

개방된 포트(gpu 노드 발신 기준 인바운드):

- 3대 공통: `9100`(node-exporter), `9962`(cilium-agent), `9965`(hubble-metrics), `10249`(kube-proxy)
- master와 worker2: `9963`
- master: `2381`(etcd 메트릭. `2379`가 아니라 `2381`이다)

노드를 추가할 때는 위 포트를 신규 노드에도 개방하고, Prometheus 노드가 바뀌면 발신 기준을 그 노드로 갱신해야 한다. 검증 명령:

```sh
# target 전수 up 확인 (0 이어야 정상. ScrapeTargetDown alert 가 10분 지속 down 을 발화한다)
kubectl --context <ctx> get --raw \
  "/api/v1/namespaces/<monitoring-ns>/services/prometheus-operated:9090/proxy/api/v1/query?query=count(up%20%3D%3D%200)"
# 노드별 health 4종 보유 확인 (GPU 미보유 노드는 gpu 차원이 no_gpu 로 생략되는 것이 정상,
# health_notes 로 사유가 구분된다)
curl -s "http://<correlation-exporter>:9830/api/v1/node/<node>" | jq '{health, health_notes}'
```

## 3.0.8 이하에서 올릴 때: 단일 PrometheusRule에서 도메인별 5개 리소스로 전환

이 절은 3.0.8 이하 버전이 배포된 클러스터를 올릴 때만 필요하다. 신규 클러스터와 3.0.9 이상에서 올리는 클러스터는 건너뛴다. 3.0.9부터 gpuobs rule이 단일 `netobs-gpuobs-correlation` 리소스에서 `netobs-gpuobs-{network,idle-cause,device,capacity-anomaly,alerts}` 5개 리소스로 분리됐다 (#412). kustomize apply는 prune을 하지 않으므로 3.0.8 이하에서 올라오는 클러스터는 구 리소스를 1회 수동 삭제해야 한다. 삭제하지 않으면 동일 record가 구/신 두 그룹에서 중복 평가되어 시리즈와 rule 평가에 혼선이 생긴다.

```sh
kubectl -n ebpf-project delete prometheusrule netobs-gpuobs-correlation
# 구 리소스 부재와 신규 5개 리소스 존재 확인 (기대: netobs-gpuobs-* 5개)
kubectl -n ebpf-project get prometheusrule
```

## 문제 해결

- preflight 가 release 라벨 불일치로 실패하면 `helm ls -n <monitoring-ns>` 의 release 이름을 각 overlay `labels` 에 반영한다
- 메트릭이 비는데 target 은 up 이면 recording rule 채택을 확인한다 (`/api/v1/rules` 에 `netobs-gpuobs.*` 그룹 존재 여부)
- `ImagePullBackOff`면 `ghcr-creds` secret과 token의 scope (`read:packages`), 만료 여부, pull 계정의 패키지별 Read 권한을 확인한다
- gpuobs pod 가 스케줄되지 않으면 GPU 노드 라벨 2종 (`accelerator=nvidia`, `observability.netobs/enabled=true`) 을 확인한다
