# NVIDIA DCGM과 NCCL profiling 인터페이스 통합

## 배경

GPU 유휴 dominant cause 판정은 `pcie_saturation`, `network_pressure`, `cpu_throttle`, `memory_pressure`, `host_compute_stall` 같은 heuristic score 조합으로 원인을 노출하지만, hardware 수준의 직접 측정보다 신뢰도가 떨어지는 부분이 있다 (#79). NVIDIA DCGM의 PCIe replay count와 NVLink throughput 같은 hardware counter, NCCL profiler의 collective wait 신호가 이 부분을 보완한다. 두 통합의 인터페이스는 `dcgm.Source`와 `nccl.Profiler`이며 (#123), DCGM은 dcgm-exporter HTTP 방식 (#133), NCCL profiler는 libnccl.so uprobe 방식 (#134)으로 구현되어 있다. dev cluster는 RTX 3090 단일 GPU 환경이라 NCCL collective와 DCGM 일부 메트릭을 실증할 수 없으므로, 두 cause의 실증에는 데이터센터 GPU (A100, H100 등) 환경이 필요하다. cause 전체 목록은 [GPU 유휴 dominant cause 운영 가이드](../observability/gpu-idle-dominant-cause.md)를 기준으로 한다.

## 패키지 구조

DCGM과 NCCL 통합은 NVML과 동등 레벨의 leaf 패키지 2종으로 구성된다.

### `internal/gpuobs/dcgm/`

`Source` 인터페이스가 DCGM 통합의 추상 진입점이다. 메서드 셋은 dcgm-exporter 가용성 health check `Available`과 리소스 정리 `Close` 2종이다. gpuobs는 DCGM hardware counter를 자체 re-export하지 않고 Prometheus가 dcgm-exporter를 직접 스크랩하므로, 메트릭 forward 경로 (`MetricForward`)는 중복 double-hop이라 제거했다 (#156). production 구현 `httpSource` (`http_source.go`)는 순수 Go HTTP client로 CGO와 libdcgm.so 의존이 없다. 기본 구현 `noopSource`는 `NewNoop()` factory로 생성되며 모든 메서드가 graceful empty 결과를 돌려준다.

### `internal/gpuobs/nccl/`

`Profiler` 인터페이스가 NCCL collective event 비동기 수집의 추상 진입점이다. 메서드 셋은 `Available`, `Attach`, `Events() <-chan Event`, `Close` 4종이다. production 구현 `productionProfiler` (`nccl_real.go`, build tag `//go:build nccl`)는 `libnccl.so.2`의 collective 심볼 (`ncclAllReduce`, `ncclBroadcast`, `ncclReduceScatter`, `ncclAllGather`)에 uprobe와 uretprobe를 attach해 collective의 entry-exit wall-clock을 ringbuf로 수집하고 `Events()` 채널로 emit한다. attach mechanism은 `internal/gpuobs/cuda`와 동일하게 uprobe_multi link를 써 `perf_event_paranoid` 정책을 우회한다. build tag `nccl`이 비활성인 기본 빌드에서는 `nccl_stub.go`의 `NewProduction`이 noop을 돌려주고 `noopProfiler`의 `Events()`가 미리 close된 channel을 돌려주어 호출자의 range 루프가 정상 종료한다.

`Event` struct는 collective operation 단일 sample의 4개 필드 (`Operation`, `DurationNs`, `RankCount`, `Timestamp`)를 묶는다. NCCL의 `ncclComm` 핸들은 opaque internal struct라 rank count를 BTF로 추출 불가하므로 `RankCount`는 best-effort로 0을 두고 collective의 wall-clock (`DurationNs`)만 측정한다.

## DCGM·NCCL 비활성 시 graceful degradation 동작

`GPUOBS_DCGM_ENABLED`와 `GPUOBS_NCCL_ENABLED`의 기본값은 둘 다 false다. dcgm-exporter가 없고 NCCL profiler를 켜지 않은 환경(예: `GPUOBS_DCGM_ENABLED`를 설정하지 않은 base 구성)에서는 다음과 같이 동작한다.

- `cmd/gpuobs-agent/main.go`가 `dcgm.NewNoop()`과 `nccl.NewNoop()` 인스턴스를 사용한다
- 두 인스턴스의 `Available()` 결과가 false라 `gpuobs_dcgm_available=0`과 `gpuobs_nccl_profiler_available=0`을 emit한다
- dcgm-exporter가 없어 `DCGM_FI_DEV_PCIE_REPLAY_COUNTER`가 수집되지 않고 NCCL profiler가 꺼져 있으므로 `node:dcgm_pcie_replay_score:5m`과 `node:nccl_collective_stall_score:5m`이 fallback 값 0이 되고, `gpu_idle_cause_weight:5m{cause="dcgm_pcie_replay"}`와 `gpu_idle_cause_weight:5m{cause="nccl_collective_stall"}`은 idle 게이팅 활성 시간대에 weight 0을 emit한다
- weight가 0인 두 cause는 `cluster:gpu_idle_dominant_cause:5m`의 topk 선택에서 다른 cause를 이기지 못하므로 dominant cause 분류 결과가 달라지지 않는다

dev overlay (`deploy/gpuobs/overlays/dev/patch-daemonset.yaml`)는 `GPUOBS_DCGM_ENABLED=true`와 dev cluster의 dcgm-exporter 경로 (`GPUOBS_DCGM_EXPORTER_URL`)를 설정한다. 따라서 dev cluster에서는 DCGM HTTP source가 켜지고, dcgm-exporter가 응답하면 `gpuobs_dcgm_available`이 1이 된다. NCCL profiler는 dev overlay에서도 꺼져 있다.

기본 이미지는 build tag `nccl`이 비활성이라 `GPUOBS_NCCL_ENABLED=true`를 명시해도 `nccl.NewProduction`이 stub noop을 돌려주고 `Available()`가 false라 graceful degradation을 유지한다. NCCL production attach는 build tag `nccl`로 빌드한 이미지에서만 활성화된다.

## DCGM 활성 절차

A100 또는 H100 같은 데이터센터 GPU 환경에서 DCGM 통합은 dcgm-exporter HTTP endpoint 방식으로 활성화한다 (#133). 데이터 경로는 다음과 같다. DCGM hardware counter는 dcgm-exporter가 `/metrics`로 노출하고 Prometheus가 dcgm-exporter를 직접 스크랩한다. gpuobs는 본 메트릭을 re-export하지 않으며, `http_source.go`의 production `Source`는 dcgm-exporter `/metrics`에 HTTP GET 해 200 응답 여부 (가용성)만 확인해 `gpuobs_dcgm_available` self-health gauge를 채운다. 순수 Go HTTP client라 CGO, libdcgm.so 의존, build tag 분리가 모두 필요 없다.

- NVIDIA GPU Operator 또는 standalone manifest로 dcgm-exporter를 배포해 `DCGM_FI_DEV_PCIE_REPLAY_COUNTER`와 `DCGM_FI_DEV_NVLINK_BANDWIDTH_*` 같은 hardware counter를 Prometheus에 emit한다
- gpuobs-agent에 `GPUOBS_DCGM_ENABLED=true` env (또는 `-dcgm` flag)를 설정해 `dcgm.NewHTTPSource` wire-up을 켠다. dcgm-exporter Service 경로가 기본값 (`http://dcgm-exporter.gpu-operator.svc:9400/metrics`)과 다르면 `GPUOBS_DCGM_EXPORTER_URL` env로 override한다
- dcgm-exporter가 reachable하면 `gpuobs_dcgm_available` self-health gauge가 1로 전환된다
- recording rule `node:dcgm_pcie_replay_score:5m`이 `DCGM_FI_DEV_PCIE_REPLAY_COUNTER`의 rate를 node 단위로 정규화해 base score를 산출하고 (`cluster:dcgm_pcie_replay_score:5m`은 그 cluster max), GPU 유휴 노드로 좁힌 `cluster:gpu_idle_dcgm_pcie_replay_score:5m`을 입력으로 `gpu_idle_cause_weight:5m{cause="dcgm_pcie_replay"}` weight와 `GPUIdleWithDCGMPCIeReplay` alert가 활성화된다

## NCCL 활성 절차

A100 또는 H100 같은 데이터센터 GPU의 multi-rank distributed training (PyTorch DDP와 Megatron 등) 환경에서 NCCL 통합은 libnccl.so uprobe 방식으로 활성화한다 (#134). `internal/gpuobs/nccl/nccl_real.go`의 production `Profiler`가 cilium/ebpf의 uprobe_multi link와 ringbuf reader에 의존하므로 build tag `nccl`로 빌드한 이미지에서만 컴파일된다.

- `make image-push-all`이 아니라 build tag `nccl`을 넣은 별도 이미지 빌드가 필요하다. `go build -tags nccl`과 bpf2go 산출물의 `//go:build ... && nccl` 태그가 정합해 collective uprobe BPF object가 이미지에 포함된다
- DaemonSet의 `/host/usr/lib`, `/host/usr/lib64`, `/host/run/nvidia` 마운트로 host의 `libnccl.so.2`에 접근한다. 경로 미지정 시 배포판별 후보 (Debian multiarch, RHEL lib64, GPU Operator driver 컨테이너)를 순회해 첫 실존 경로에 attach하며 (#296), 특수 경로는 `GPUOBS_NCCL_LIB_PATH` env (또는 `-nccl-lib-path` flag)로 고정한다
- gpuobs-agent에 `GPUOBS_NCCL_ENABLED=true` env (또는 `-nccl-profiler` flag)를 설정해 `nccl.NewProduction` wire-up을 켠다. attach에는 `CAP_BPF`, `CAP_PERFMON`, `CAP_SYS_PTRACE`, kernel 6.6+ (uprobe_multi link)가 필요하다
- collective 심볼 중 하나라도 attach되면 `gpuobs_nccl_profiler_available` self-health gauge가 1로 전환하고 event 소비 goroutine이 `gpuobs_nccl_collective_duration_seconds{operation}` histogram에 collective wall-clock을 기록한다
- recording rule `node:nccl_collective_stall_score:5m`이 histogram `_sum`의 rate를 node 단위로 합산하고 상한 1.0으로 clamp해 base score를 산출하고 (`cluster:nccl_collective_stall_score:5m`은 그 cluster max), GPU 유휴 노드로 좁힌 `cluster:gpu_idle_nccl_collective_stall_score:5m`을 입력으로 `gpu_idle_cause_weight:5m{cause="nccl_collective_stall"}` weight가 0보다 큰 값으로 활성화된다

`RankCount`는 `ncclComm` opaque 제약으로 0으로 두며 collective wall-clock이 base score의 유일한 입력이다. 정규화 임계 (collective-seconds/sec 1.0)는 노드 GPU 수가 많아 동시 collective 대기 합이 큰 환경에서 운영자가 recording rule의 분모를 GPU 수로 나눠 override 가능하다.

## 기존 cause와 DCGM, NCCL cause의 의미 분리

DCGM, NCCL 기반 cause가 기존 cause와 의미가 겹치지 않도록 다음 표로 책임 영역을 분리한다. 표는 의미가 겹칠 수 있는 cause만 싣는다.

| Cause | 측정 신호 | base score |
|---|---|---|
| `pcie_saturation` | heuristic PCIe 대역폭 점유율 | `node:gpu_pcie_saturation_score:5m` |
| `network_pressure` | pod의 NIC capacity 점유율과 TCP 재전송 비율 중 큰 값 | `pod:network_pressure_score:5m` (`pod:network_throughput_score:5m`과 `pod:network_retrans_score:5m`의 max) |
| `cpu_throttle` | CFS throttle 비율 | `pod:cpu_throttle_score:5m` |
| `memory_pressure` | working_set과 limit 비율 | `pod:memory_pressure_score:5m` |
| `host_compute_stall` | CUDA kernel launch rate 저하 또는 GPU memory 포화 | `pod:host_compute_stall_score:5m` |
| `nccl_collective_stall` (#134) | NCCL collective (allreduce, broadcast 등)의 rank 간 sync wait 신호 | `node:nccl_collective_stall_score:5m` (libnccl.so uprobe의 `gpuobs_nccl_collective_duration_seconds` 기반) |
| `dcgm_pcie_replay` (#133) | DCGM PCIe replay count hardware counter | `node:dcgm_pcie_replay_score:5m` (dcgm-exporter의 `DCGM_FI_DEV_PCIE_REPLAY_COUNTER` 기반) |

weight 산정에는 위 base score를 GPU 유휴 노드로 좁힌 시리즈가 들어간다. pod 단위 score는 baseline 대비 상승분의 유휴 노드 최댓값 `cluster:gpu_idle_*_rise:5m` (#244), node 단위 score는 유휴 노드 최댓값 `cluster:gpu_idle_*_score:5m` (#364)이 입력이다.

`host_compute_stall`은 host 측 launch 부족 신호이고 `nccl_collective_stall`은 rank 간 sync wait 신호라 별개 원인이다. `pcie_saturation`은 heuristic 대역폭 점유 신호이고 `dcgm_pcie_replay`는 hardware-level PCIe 링크 에러 신호라 별개 원인이다.

## 비목표

- RTX 3090 외 GPU 모델 (A100, H100 등)의 실증 검증 (데이터센터 GPU 환경이 있어야 한다)
- DCGM exporter의 helm 설치 자동화
- NCCL collective 자체의 부하 시뮬레이션과 multi-rank training 워크로드 기동
- build tag `nccl` 이미지의 CI 빌드 파이프라인과 배포 overlay 활성 (데이터센터 GPU 환경이 있어야 한다)
- AI 기반 dominant cause classification 자동 학습
- `internal/gpuobs/nvml/`의 `Device` 인터페이스 변경
- DCGM, NCCL 전용 dashboard panel 추가
