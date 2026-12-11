# CUDA stream / event 동기화 latency 운영 가이드

`gpuobs_cuda_stream_synchronize_seconds`, `gpuobs_cuda_event_synchronize_seconds`, `gpuobs_cuda_stream_wait_event_total` 3 종과 `GPUObsCudaStreamWaitHigh` alert 로 CUDA 워크로드의 stream 단위 host wait time 을 진단하는 운영 워크플로다. 이 메트릭과 alert는 기존 kernel launch / memcpy 카운터를 보완해 stream 동기화로 인한 GPU 워크로드 병목을 가시화한다 (#67).

## 메트릭과 alert 카탈로그

- `gpuobs_cuda_stream_synchronize_seconds_*{node, src_namespace, src_pod, src_pod_uid, gpu_uuid}` histogram. `cuStreamSynchronize` 의 entry-exit 페어 host wait time 분포. bucket 은 `prometheus.ExponentialBuckets(1e-6, 2, 20)` 으로 1us 시작 2배 곱 20 bucket
- `gpuobs_cuda_event_synchronize_seconds_*` histogram. `cuEventSynchronize` 의 entry-exit 페어 host wait time. 동일 bucket
- `gpuobs_cuda_stream_wait_event_total{...}` counter. `cuStreamWaitEvent` 호출 누적. cuStreamWaitEvent 는 host blocking 없이 stream 에 wait 명령을 enqueue 만 하고 즉시 반환하는 non-blocking call 이라 latency histogram 의 진단 가치가 없어 호출 빈도 counter 로만 노출
- `gpuobs_cuda_symbol_available{symbol="cuStreamSynchronize"}` 등 3 종. attach 성공 시 1, 실패 시 0
- `GPUObsCudaStreamWaitHigh` alert. `cuStreamSynchronize` p99 가 100ms 를 5 분 지속 초과 시 발화

## stage / counter 분리 의도

receive path 의 4 stage 분류와 동일하게 동기화 3 종도 호출 의미가 다르다.

- `cuStreamSynchronize` host 가 stream 의 모든 선행 작업 완료를 기다리는 blocking call. wait time = GPU 작업 잔량 + 큐 대기 시간. histogram 으로 분포 노출
- `cuEventSynchronize` host 가 event 가 recorded 되는 시점을 기다리는 blocking call. wait time = event 직전 작업 완료 시간. histogram 으로 분포 노출
- `cuStreamWaitEvent` GPU 측 dependency 만 추가하는 non-blocking call. host wall time 은 거의 0. counter 로 호출 빈도만 노출

## 진단 워크플로

1. alert 발화 시 payload 의 `src_namespace`, `src_pod`, `node` 로 영향 Pod 식별
2. 동일 Pod 의 `gpuobs_cuda_kernel_launches_total` rate 와 `gpuobs_cuda_h2d_bytes_total` / `gpuobs_cuda_d2h_bytes_total` rate 비교

   ```sh
   PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')
   kubectl exec -n monitoring $PROM_POD -c prometheus -- \
     wget -qO- 'http://localhost:9090/api/v1/query?query=rate(gpuobs_cuda_stream_synchronize_seconds_sum{src_pod="POD"}[5m])' | jq
   ```

3. wait time 의 dominant 가 kernel 실행 vs memcpy 인지 추적
   - kernel launch rate 높음 + sync wait 높음. kernel 자체 GPU 점유 시간이 길다는 신호. 워크로드의 kernel batch 크기 조정 검토
   - memcpy rate 높음 + sync wait 높음. PCIe 또는 host I/O 가 GPU 작업을 따라가지 못함. `node:gpu_pcie_saturation_score:5m` 함께 점검
4. `gpuobs_cuda_stream_wait_event_total` rate 가 함께 상승하면 inter-stream dependency 가 많은 워크로드 (pipeline parallelism 등) 라 stream 재설계 가능성 검토
5. dominant cause weighting (#66) 의 `pod:host_compute_stall_score:5m` 와 cross-reference. GPU idle 이 동반되면 host 측 CUDA launch rate 부족 또는 GPU memory 포화가 추가 원인일 수 있다

## 검증

dev cluster 에서 cuStreamSynchronize, cuEventSynchronize, cuStreamWaitEvent 3 종 hook 이 sample 을 수집하는지 회귀 가드한다. ResNet50 bench 는 launch rate 최대화를 위해 의도적으로 synchronize 호출을 회피해 본 검증에 부적합하므로 명시적 stream / event 를 사용하는 별도 워크로드 `test/perf/pytorch-cuda-stream-sync-bench.yaml` 을 적용한다.

```sh
kubectl apply -f test/perf/pytorch-cuda-stream-sync-bench.yaml
kubectl wait --for=condition=ready --timeout=10m -n ebpf-project pod/pytorch-cuda-stream-sync-bench
```

2 분 후 다음 쿼리들이 모두 양수를 반환하면 회귀 통과로 본다.

```sh
PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')
for q in \
  'sum(rate(gpuobs_cuda_stream_synchronize_seconds_count[2m]))' \
  'sum(rate(gpuobs_cuda_event_synchronize_seconds_count[2m]))' \
  'sum(rate(gpuobs_cuda_stream_wait_event_total[2m]))'; do
  kubectl exec -n monitoring $PROM_POD -c prometheus -- \
    wget -qO- "http://localhost:9090/api/v1/query?query=${q}" | jq
done
```

`gpuobs_cuda_symbol_available{symbol="cuStreamSynchronize"} == 1` 도 함께 확인해 attach 성공 여부를 가드한다.

회귀 가드 통과 직후 다음 명령으로 bench Pod 를 정리한다. GPU 부하 워크로드를 dev 클러스터에 상주시키면 GPU idle dominant cause 검증 같은 다른 회귀에 영향을 주고 전력 / 열 부담도 누적된다.

```sh
kubectl delete -f test/perf/pytorch-cuda-stream-sync-bench.yaml
```

## 카디널리티 분석

scrape 시점 시리즈 수 상한.

- 2 histogram x (20 bucket + `+Inf` bucket + count + sum) = pod당 46 시리즈
- 1 counter = pod당 1 시리즈
- 총 pod당 47 시리즈

활성 GPU pod 50개 기준 약 2350 시리즈로 cluster 단위 cap 에 들어간다. stream / event handle 은 cardinality 폭발 방지로 메트릭 라벨에 포함되지 않으며, `gpu_uuid` 는 `cuda_tid_device` map 의 식별 결과를 따르고 미식별 시 `unknown` fallback 을 사용한다.

## 한계

- NCCL collective 통신 (`ncclAllReduce` 등) symbol의 latency는 이 문서의 메트릭에 포함되지 않는다. build tag `nccl` 이미지의 `gpuobs_nccl_collective_duration_seconds` histogram이 따로 측정하며 활성 절차는 [dcgm-nccl-integration.md](dcgm-nccl-integration.md)에 있다 (#134)
- CUDA Runtime API의 동기화 symbol (`cudaStreamSynchronize` 등)에는 hook이 없다. Driver API hook으로 PyTorch 같은 Runtime API 워크로드도 대부분 잡히며, libcudart 쪽 hook 대상은 `cudaLaunchKernel`, `cudaMemcpy`, `cudaMemcpyAsync`, `cudaSetDevice` 4종이다
- `cuStreamWaitEvent`는 non-blocking call이라 host wall time histogram의 진단 가치가 없어 counter로만 노출한다. 실제 GPU 측 wait 시간은 stream / event handle 단위로 추적해야 하는데, handle을 라벨로 두면 cardinality가 폭증하므로 측정하지 않는다
- entry-exit 페어 측정은 process 가 sync 호출 중에 종료되거나 longjmp 로 비정상 return 되면 uretprobe 가 miss 되어 해당 sample 이 누락된다. `sync_starts` map 은 LRU_HASH 라 stale entry 가 자동 evict 되며 metric 동작에는 영향이 없다
