# test/perf 검증 워크로드와 e2e 회귀 가드

이 디렉터리에는 두 종류의 파일이 있다. 최상위의 yaml 4개는 cuda uprobe overhead 측정과 GPU 메트릭 검증에 쓰는 CUDA 워크로드 매니페스트다. 하위 디렉터리는 기능별 e2e 회귀 가드이며, 대부분 `verify.sh`와 README로 구성되고 dev cluster에서만 실행한다.

## 하위 검증 디렉터리

| 디렉터리 | 검증 대상 | 관련 문서 |
|---|---|---|
| [alert-annotation/](alert-annotation/README.md) | dashboard alert annotation 표시 (#90) | [alert-annotation.md](../../docs/observability/alert-annotation.md) |
| [alert-routing/](alert-routing/README.md) | AlertmanagerConfig routing tree (#106) | [alert-routing.md](../../docs/observability/alert-routing.md) |
| [bpf-map-race/](bpf-map-race/README.md) | race 자극 부하에서의 BPF map 일관성 (#107) | [bpf-map-safety.md](../../docs/netobs/bpf-map-safety.md) |
| [bpf-self-health/](bpf-self-health/README.md) | BPF program attach self-health 메트릭 (#105) | [bpf-self-health.md](../../docs/netobs/bpf-self-health.md) |
| [capacity-trends/](capacity-trends/README.md) | capacity-trends 패널 군의 recording rule (#88) | [capacity-trends.md](../../docs/observability/capacity-trends.md) |
| [cross-node/](cross-node/README.md) | cross-node interference score와 API (#84, #119) | [cross-node-interference.md](../../docs/correlation/cross-node-interference.md) |
| `dcgm-integration/` | dcgm-exporter HTTP source 통합 (#133). README 없이 `verify.sh`만 있고, dcgm-exporter 메트릭이 없는 환경에서는 skip한다 | [dcgm-nccl-integration.md](../../docs/gpuobs/dcgm-nccl-integration.md) |
| [drill-down-navigation/](drill-down-navigation/README.md) | cluster-node-pod drill-down navigation (#87) | [drill-down-navigation.md](../../docs/observability/drill-down-navigation.md) |
| [drop-stack/](drop-stack/README.md) | drop event kernel stack trace capture (#83) | [drop-stack-capture.md](../../docs/netobs/drop-stack-capture.md) |
| `flow-reset/` | flow_bytes 맵 포화를 재현하는 부하 매니페스트 `flow-churn.yaml` (#416). 스크립트와 README는 없다 | [flow-tracking.md](../../docs/netobs/flow-tracking.md) |
| [flow-tracking/](flow-tracking/README.md) | pod 간 flow 5-tuple RX/TX 추적 (#85) | [flow-tracking.md](../../docs/netobs/flow-tracking.md) |
| [gpu-idle-cause/](gpu-idle-cause/README.md) | victim 단위 GPU idle cause weight (#101) | [gpu-idle-dominant-cause.md](../../docs/observability/gpu-idle-dominant-cause.md) |
| [gpu-network-correlation/](gpu-network-correlation/README.md) | GPU-network cross-correlation recording rule (#86) | [gpu-network-correlation.md](../../docs/observability/gpu-network-correlation.md) |
| [loadscenario/](loadscenario/README.md) | LoadScenario CRD와 controller (#102, #118) | [auto-scenarios.md](../../docs/injector/auto-scenarios.md) |
| `nccl-integration/` | libnccl.so uprobe NCCL profiler 통합 (#134). README 없이 `verify.sh`만 있고, collective duration 메트릭이 없는 환경에서는 skip한다 | [dcgm-nccl-integration.md](../../docs/gpuobs/dcgm-nccl-integration.md) |
| [pod-level-gpu/](pod-level-gpu/README.md) | Pod-level GPU utilization 메트릭 (#104) | [pod-level-gpu.md](../../docs/gpuobs/pod-level-gpu.md) |
| [protocol-coverage/](protocol-coverage/README.md) | IPv6와 UDP 추적 (#103) | [protocol-coverage.md](../../docs/netobs/protocol-coverage.md) |
| [rca-e2e/](rca-e2e/README.md) | cpu 부하 인가 시 RCA의 dominant dimension 식별 (#71) | [multi-source-mapping.md](../../docs/rca/multi-source-mapping.md) |
| [resource-anomaly-spike/](resource-anomaly-spike/README.md) | 5분 z-score 기반 spike 감지 (#89) | [resource-anomaly-spike.md](../../docs/observability/resource-anomaly-spike.md) |
| [rest-api/](rest-api/README.md) | REST API layer (#100) | [rest-api.md](../../docs/api/rest-api.md) |
| [retention-disk-alert/](retention-disk-alert/README.md) | Prometheus retention 디스크와 OOM 위험 alert (#108) | [retention-disk.md](../../docs/monitoring/retention-disk.md) |

## cuda uprobe 측정 워크로드

최상위 yaml 매니페스트는 `gpuobs-agent` 의 cuda uprobe 모듈이 dispatch hot path 에서 발생시키는 CPU
overhead 를 정량 측정하기 위한 표준 워크로드 매니페스트를 모은다. 본 매니페스트들은 측정
재현성을 보장하기 위해 dev / prod 양쪽에서 동일하게 사용 가능한 형태로 작성되어 있다.

측정 보고서 본문은 [docs/perf/cuda-uprobe-overhead.md](../../docs/perf/cuda-uprobe-overhead.md)
에 분리해 둔다.

### 매니페스트

| 파일 | 워크로드 | 자극 경로 |
|---|---|---|
| `vectoradd-loop.yaml` | cuda-sample vectorAdd 무한 반복 | cuLaunchKernel + cuMemcpyHtoD_v2 + cuMemcpyDtoH_v2 |
| `pytorch-resnet50-bench.yaml` | PyTorch ResNet50 inference 무한 루프 | 전 심볼군 (kernel launch 수천 Hz, h2d / d2h 다수) |
| `pytorch-conv2d-bench.yaml` | Conv2d 만 반복 호출 (cuDNN benchmark on) | cuMemcpy2D 경로의 BPF 4-6회 bpf_probe_read_user 자극 |
| `pytorch-cuda-stream-sync-bench.yaml` | 명시적 stream / event 로 매 iteration 마다 동기화 3종 호출 | cuStreamSynchronize 2회 + cuEventSynchronize 1회 + cuStreamWaitEvent 1회 (#67 검증용) |

### 실행 절차

1. `kubectl apply -f test/perf/<manifest>.yaml`
2. Pod 가 `Running` 상태로 들어간 뒤 최소 5분 대기 (warmup + NVML poll 안정화)
3. 측정 명령:
   - `kubectl top pod -n ebpf-project gpuobs-agent-<id>` 로 절대 mCPU 측정
   - `gpuobs_cuda_kernel_launches_total` 의 `rate(...[1m])` 으로 launch rate 산출
   - `gpuobs_cuda_events_lost_total` 의 delta 가 0 인지 확인 (0 이 아니면 측정 무효)
4. 매니페스트 정리: `kubectl delete -f test/perf/<manifest>.yaml`

### 주의사항

- pytorch 이미지는 약 6.5 GB 이며 처음 pull 시 dev 노드의 ephemeral storage 가 일시적으로
  20% 이상 점유된다. DiskPressure 임계 근처라면 pull 전에 `docker image prune -af` 로
  공간을 확보한다.
- 모든 워크로드는 단일 GPU 만 사용한다. multi-GPU NCCL allreduce 같은 D2D 경로 측정은 dev
  노드가 단일 GPU 라 본 디렉토리의 매니페스트로는 다루지 않는다.
- 측정 중에는 동일 노드에 다른 cuda 컨테이너를 동시 기동하지 않는다 (라벨 카디널리티가
  불필요하게 늘어나 PromQL 집계가 어려워진다).

## 워크로드 lifecycle

이 디렉터리의 워크로드는 전부 일회성 검증용이며 클러스터에 상주시키지 않는다 (#319). 과거 correlation-stress 와 observability-test 워크로드가 검증 후 정리되지 않고 수십 일 상주하다 ephemeral-storage 고갈 시점에 Evicted 잔재를 남긴 전례가 있다.

- 검증이 끝나면 즉시 `kubectl delete -f <매니페스트>` 로 정리한다. Job 은 완료돼도 pod 잔재가 kube-state-metrics 집계 (overview 의 terminated) 에 남으므로 Job 리소스째 삭제한다
- 별도 namespace에 워크로드를 임시 생성한 경우 (correlation-stress 류) 워크로드와 Service 까지 함께 삭제한다
- 매니페스트에는 ephemeral-storage requests/limits (공통 100Mi/1Gi) 를 명시한다. 새 매니페스트 추가 시 동일 규약을 따른다
