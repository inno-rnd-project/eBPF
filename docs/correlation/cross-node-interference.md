# cross-node interference layer

## 배경

`correlation-exporter`의 noisy neighbor 모델은 동일 노드의 pod 쌍만 (`victim_pod`, `suspect_pod`) 페어로 분석한다 (#51). multi-node cluster에서 한 노드의 자원 압박이 다른 노드의 pod latency에 영향을 주는 케이스 (cluster 공유 storage, shared NIC, cross-node network 등)는 이 모델의 분석 범위 밖이다. cross-node interference layer는 node 단위 자원 압박과 다른 노드 latency 사이의 상관을 별도 메트릭으로 노출한다 (#84).

## 입도 정책

이 layer는 **node 단위로만 분석한다**. pod-level noisy neighbor 메트릭, `PodIdentity`, `NoisyNeighbor`, `neighborLabels` 셋과는 독립이다. 동일 cycle에서 두 입도가 같은 데이터를 두 번 산출하지 않도록 pair enumeration과 selection도 독립 함수 (`EnumerateNodePairs`, `SelectTopNCrossNode`) 로 둔다.

## dimension 의미

기존 pod-level 4 dimension (`cpu`, `memory`, `network`, `gpu`) 에 대응하는 노드 단위 score 4종을 입력으로 쓴다. `correlation_cross_node_score`의 `dimension` 라벨은 이 4종 값으로 emit되며 `classifyDimension` 휴리스틱이 그대로 재사용된다. cross-node correlator는 이 4종 dimension score를 직접 입력으로 쓴다 (`Config.CrossNodeMetrics` 필드 참고). 통합 score (`node:pressure_score:5m`)는 운영자가 노드 단위 압박을 dashboard나 수동 query에서 단일 시계열로 바로 보기 위한 보조 시리즈로만 노출한다.

## recording rule 정의

다음 6종은 `deploy/gpuobs/base/prometheus-rule-idle-cause.yaml` (PrometheusRule `netobs-gpuobs-idle-cause`)의 `netobs-gpuobs.gpu-idle.recording` 그룹에 있다.

| record name | expr 요약 | 의미 |
|---|---|---|
| `node:cpu_pressure_score:5m` | `max by(node) (pod:cpu_throttle_score:5m)` | 노드의 가장 큰 cpu throttle 압박 |
| `node:memory_pressure_score:5m` | node_exporter 실측 `1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes`의 `max by(node)` | 노드의 실제 메모리 사용 비율 (#274) |
| `node:network_pressure_score:5m` | `max by(node) (pod:network_pressure_score:5m)` | 노드의 가장 큰 network 압박 (throughput과 재전송 중 큰 값, #154) |
| `node:gpu_pressure_score:5m` | `max by(node) (pod:host_compute_stall_score:5m)` | 노드의 가장 큰 host-GPU compute stall 압박 |
| `node:pressure_score:5m` | 4 dimension 평균 정규화 | 노드 단위 통합 압박 (보조 시리즈, correlator 입력 아님) |
| `node:netobs_pod_stage_latency_p99:5m` | `histogram_quantile(0.99, sum by(node, le) (pod:netobs_stage_latency_rate_le:5m))` | 노드 단위 p99 latency (cross-node victim 식별용) |

`pod:netobs_stage_latency_rate_le:5m`은 `netobs_pod_stage_latency_labeled_seconds_bucket`의 5분 rate를 `(node, src_namespace, src_pod, src_pod_uid, le)`로 합산한 중간 집계 rule이다 (#412).

## 분석 layer 구성

- `EnumerateNodePairs(items []LabeledSeries) []NodePair`: `node` 라벨 한정 시계열을 입력받아 `victim_node != suspect_node`인 페어만 생성한다. 방향은 suspect (압박 score)에서 victim (latency)으로 가는 한 방향만 만든다. 노드 쌍은 dev cluster 4노드 기준 12개이고 여기에 압박 score 4종이 곱해져 48 페어가 되며, 노드 수가 제한적이라 cardinality 부담이 거의 없다.
- `SelectTopNCrossNode(results []CorrelationResult, topN int) []NodeInterference`: `(victim_node, dimension)` 그룹화 후 `(victim_node, suspect_node, dimension)` 단일 키 로 max score dedup해 rank 부여한다. `victim_node == suspect_node`는 enumerate 단에서 이미 제외되어 selection에서는 별도 가드가 불요하다.
- `CorrelationResult.IsCrossNode`: caller 가 same-node와 cross-node 결과를 동일 슬라이스에서 분기 식별 가능하도록 한다. exporter 가 본 플래그 로 emit 메트릭을 분기한다.

## 메트릭 카탈로그

```text
correlation_cross_node_score{victim_node, suspect_node, dimension}
```

dimension 라벨 4종 × 노드 페어 수 (n × (n-1)) 로 cardinality 가 cap된다. dev cluster 4 노드 기준 48 series, prod 16 노드 가정 시 960 series 로 series 폭주 위험 이 없다. 기존 `correlation_noisy_neighbor_*` 메트릭 셋 은 변경 없이 그대로 emit 된다.

## 활성 정책

`internal/correlation/config.go`의 `CrossNodeEnabled bool`은 기본값이 true라 별도 설정 없이 이 layer가 동작한다 (#147). 노드 수가 매우 많아 부담이 되는 환경에서는 `CROSS_NODE=false` env 또는 `cmd/correlation-exporter/main.go`의 `-cross-node=false` flag로 끈다. `CrossNodeMaxPairs int` (기본 1024)는 cross-node 페어 수의 상한이다.

## 비목표

- cluster 외부 (서로 다른 cluster 간) 영향 분석
- node 자체의 hardware 고장 진단 (kube_node_status_condition 등 기존 신호를 활용한다)

dashboard drill-down navigation (#87), 시간대별 추이 분석 (#88), z-score highlight (#89), alert annotation (#90)은 이 layer와 별도로 구현되어 있으며 각각 [drill-down-navigation.md](../observability/drill-down-navigation.md), [capacity-trends.md](../observability/capacity-trends.md), [resource-anomaly-spike.md](../observability/resource-anomaly-spike.md), [alert-annotation.md](../observability/alert-annotation.md)에서 다룬다.

## API 활용

`correlation-exporter`가 `/api/v1/cross-node-interference` endpoint로 cross-node interference snapshot을 JSON으로 노출한다 (#119). 외부 시스템 (운영 자동화 등)이 이 endpoint를 polling하면 Prometheus query를 다시 계산하지 않고 in-memory snapshot을 쓸 수 있다. dashboard 의 `Top cross-node interference` panel 도 동일 데이터 셋 을 표 형식 으로 표시 한다.

### query 파라미터

| 파라미터 | 타입 | 기본 | 설명 |
|---|---|---|---|
| `victim_node` | string | 무필터 | victim node 이름 정확 일치 필터 |
| `suspect_node` | string | 무필터 | suspect node 이름 정확 일치 필터 |
| `dimension` | enum | 무필터 | `cpu`, `memory`, `network`, `gpu` 중 택일 |
| `rank_max` | int | 무제한 | (victim_node, dimension) 그룹 내 max rank cap |
| `limit` | int | `100` | 응답 item 최대 개수 (최대 1000) |
| `offset` | int | `0` | 응답 시작 offset |

### 응답 schema

```json
{
  "items": [
    {
      "victim_node": "gpu",
      "victim_metric": "node:netobs_pod_stage_latency_p99:5m",
      "suspect_node": "ebpf-worker1",
      "suspect_metric": "node:cpu_pressure_score:5m",
      "dimension": "cpu",
      "rank": 1,
      "score": 0.82,
      "lag_steps": 1,
      "sample_count": 60,
      "p_value": 0.012,
      "granger_ok": true
    }
  ],
  "page": {
    "limit": 100,
    "offset": 0,
    "total": 4
  }
}
```

응답 최상위에는 snapshot 상태를 알리는 `snapshot_generated_at`, `snapshot_stale`, `snapshot_partial` 필드가 함께 실릴 수 있으며 값이 없으면 생략된다.

### curl 예시

특정 victim node 의 모든 suspect 조회:

```sh
curl -sf "http://correlation-exporter.ebpf-project:9830/api/v1/cross-node-interference?victim_node=gpu" | jq
```

특정 dimension 의 TopN (rank 5 이내) 만 조회:

```sh
curl -sf "http://correlation-exporter.ebpf-project:9830/api/v1/cross-node-interference?dimension=cpu&rank_max=5" | jq
```

특정 victim과 suspect 페어의 현재 score 확인 (단일 페어):

```sh
curl -sf "http://correlation-exporter.ebpf-project:9830/api/v1/cross-node-interference?victim_node=gpu&suspect_node=ebpf-worker1" | jq
```

### RCA summarizer와의 관계

`rca-summarizer`는 이 endpoint를 조회하지 않는다. `rca-summarizer`는 correlation-exporter의 `/snapshot` endpoint에서 pod 단위 noisy neighbor 목록을 가져와 쓰며 (`internal/rca/sources/snapshot.go`), cross-node interference 결과는 RCA 요약에 들어가지 않는다.

## 검증

dev cluster의 한 노드 (`ebpf-worker1`) 에 workload-injector cpu Kind 부하를 인가하고 다른 노드 (`gpu` 또는 `ebpf-worker2`) 에 latency-sensitive workload를 두어 `correlation_cross_node_score{victim_node="gpu",suspect_node="ebpf-worker1",dimension="cpu"}` 가 임계 (`test/perf/cross-node/verify.sh` 의 `CROSS_NODE_THRESHOLD` 기본값 0.3) 이상으로 산정되는지 회귀 가드한다. `victim_node == suspect_node`인 시리즈가 0 개임을 함께 확인한다. `verify.sh`의 3차 가드는 `/api/v1/cross-node-interference` endpoint의 정상 응답과 JSON schema 정합도 fail-on-miss로 검증한다 (#119). 가드 통과 직후 두 워크로드는 `kubectl delete`로 정리해 dev cluster 상주를 회피한다.
