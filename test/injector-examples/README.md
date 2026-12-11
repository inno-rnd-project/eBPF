# workload-injector 예제

`cmd/workload-injector`의 cpu, memory, network, gpu 부하를 dev cluster에서 one-shot으로 실행하는 Job 매니페스트다(`cpu.yaml`, `memory.yaml`, `network.yaml`, `gpu.yaml`). 운영자가 예제의 image와 target을 환경에 맞춘 뒤 적용해 메트릭 emit 흐름을 검증한다.

## 사전 조건

- `make deploy-injector-dev` 가 적용되어 ServiceAccount / ClusterRole / ConfigMap / PrometheusRule / PodMonitor 가 cluster 에 존재함
- dev cluster Node 가 `environment=dev` 라벨을 보유함 (안전 가드 통과 조건)
- target Pod 가 `correlation-stress` namespace 의 `victim` 으로 존재 (`kubectl apply -k test/correlation-stress/`)
- gpu 예제만 추가로 NVIDIA GPU Operator 가 설치된 노드와 GPU 점유 가능한 target Pod 가 필요
- 예제 yaml의 image를 실제로 쓸 수 있는 이미지에 맞춘다. 예제는 `imagePullPolicy: Never`에 옛 태그(`cpu.yaml`, `network.yaml`, `gpu.yaml`은 `workload-injector:0.4.8`, `memory.yaml`은 `workload-injector:0.6.1`)를 적어 두었고, `make image-build-workload-injector`는 `workload-injector:<VERSION 파일의 값>` 태그로 빌드한다. 두 태그가 다르므로 적용하기 전에 yaml의 `image`를 노드에 있는 태그로 고친다

## 사용법

### cpu kind (5 분 부하)

각 예제는 독립적인 Job manifest다. 운영자가 yaml의 image, TARGET_POD, INTENSITY, DURATION을 직접 고친 뒤 apply한다. Job은 `ebpf-project`에 생기고, 부하 pod는 ConfigMap `workload-injector`의 `SPAWN_NAMESPACE`(배포 기본값 `ebpf-stress`)에 생긴다.

```sh
# 1) image와 TARGET_POD 등을 환경에 맞게 직접 edit (vim / sed)
vim test/injector-examples/cpu.yaml

# 2) Job 적용
kubectl apply -f test/injector-examples/cpu.yaml

# 3) 메트릭 확인 (Job 의 Pod 가 1/1 Running 진입 후 ~30 초)
PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=injector_active' | jq

# 4) DURATION (기본 5 분) 종료 후 결과 확인
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=correlation_blast_radius_score{kind=%22cpu%22}' | jq

# 5) Job 정리 (ttlSecondsAfterFinished 120 으로 자동 삭제되지만 수동 정리 가능)
kubectl delete -f test/injector-examples/cpu.yaml
```

### memory kind

```sh
kubectl apply -f test/injector-examples/memory.yaml
```

### network kind

```sh
kubectl apply -f test/injector-examples/network.yaml
```

network kind 는 iperf3 server (target 노드) 와 client (별도 노드) 두 Pod 를 spawn 한다. server 측 트래픽이 victim Pod 의 latency 에 영향을 주는지 측정한다.

### gpu kind

```sh
kubectl apply -f test/injector-examples/gpu.yaml
```

gpu kind 는 NVIDIA GPU Operator 가 설치되지 않은 노드에서는 Pod 가 Pending 으로 남는다. dev cluster 의 gpu 노드에서만 사용한다.

## 검증

수용 조건 네 가지를 다음 절차로 검증한다(#52).

1. `kubectl apply -f test/injector-examples/cpu.yaml` 직후 `injector_active=1` 시계열이 PodMonitor scrape (15s) 안에 emit되는지 확인
2. `DURATION` (기본 5 분) 종료 시점에 `injector_active` 가 `=0` 으로 transition 되고 linger 30 초 동안 유지되다 사라지는지 확인
3. `correlation_blast_radius_score` 가 victim Pod 별로 emit 되며 라벨 셋이 `target_namespace, target_pod, target_node, victim_namespace, victim_pod, victim_pod_uid, kind` 7 개를 모두 포함하는지 확인
4. `correlation_noisy_neighbor_score` (#51 exporter) 와 `injector_active=1` 윈도우가 시간상 align 되는지 Grafana cross-reference panel 로 확인

## 문제 해결

- Job의 pod가 image를 찾지 못해 시작하지 못함 → 예제는 `imagePullPolicy: Never`라 registry에서 받지 않는다. Job이 배치된 노드에 yaml의 `image`와 같은 태그의 이미지가 있는지, `make image-build-workload-injector`를 그 노드의 docker daemon에서 실행했는지 확인
- safety gate 거부 → Node 라벨 `environment=dev`가 있는 노드가 1개 이상인지 확인
- spawn된 부하 pod가 종료되지 않음 → `InjectorStuck` alert 발화 대기 또는 `kubectl delete pod -n ebpf-stress -l app.kubernetes.io/name=workload-injector,app.kubernetes.io/component=stress`로 수동 cleanup
