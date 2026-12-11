# internal/correlation

본 패키지는 Prometheus query_range API로 가져온 netobs와 gpuobs 시계열의 Pearson 상관계수를 산출하는 stateless 라이브러리다. 데이터 수집 파이프라인 (DaemonSet agent → Prometheus scrape → TSDB)과 분리된 후행 분석 layer로 동작한다. 두 가지 표면이 본 라이브러리를 호출한다. 운영자의 1회성 진단은 `cmd/correlation-debug` CLI가, 주기적 자동화와 Prometheus 메트릭 노출은 `cmd/correlation-exporter` Deployment가 담당한다.

## 책임

본 패키지가 다루는 책임은 다음 네 가지다.

- Prometheus `/api/v1/query_range`로 다중 메트릭의 시계열을 가져오기 (`fetcher.go`)
- 노드 내 Pod 페어를 enumerate해 cross-product 폭발을 통제 (`pair.go`)
- 각 페어의 Pearson 상관계수를 lag 0 / +1 / -1 세 시점에서 산출 후 최대 절대값 채택 (`pearson.go`)
- 결과를 `CorrelationResult` slice로 반환 (`correlator.go`)

모든 산출은 호출 단위 stateless다. 시계열 buffer는 함수 scope 내 임시 자료로만 존재하고 GC된다. 영구 저장소를 두지 않으며 cluster에 새 워크로드를 추가하지 않는다.

## 기본 입력 메트릭

`DefaultConfig`의 `DefaultMetrics`가 zero-config 호출에서 사용하는 pod 단위 query는 다음과 같다 (`config.go`). suspect (cause score)와 victim (간섭의 결과 신호) 두 부류이며, `EnumeratePairs`는 `(node, src_namespace, src_pod, src_pod_uid)` 라벨로 pod를 식별한다.

suspect query는 다음과 같다.

- pod 단위 cause score 5종: `pod:cpu_throttle_score:5m`, `pod:memory_pressure_score:5m`, `pod:network_throughput_score:5m`, `pod:network_retrans_score:5m`, `pod:host_compute_stall_score:5m`
- pod 단위 GPU 메모리 비율 (gpu_uuid / gpu_index 라벨을 pod 단위로 집계해 normalize): `avg by(node, src_namespace, src_pod, src_pod_uid) (pod:gpu_memory_utilization_ratio:5m)`

victim query는 신호 (`victim_signal`)별로 하나씩이다.

- `latency`: `histogram_quantile(0.99, sum by(node, src_namespace, src_pod, src_pod_uid, le) (rate(netobs_pod_stage_latency_labeled_seconds_bucket[5m])))`
- `throughput`: `sum by(node, src_namespace, src_pod, src_pod_uid) (rate(netobs_pod_bytes_total{direction="egress",layer="nic"}[5m]))` (#150)
- `error`: `sum by(node, src_namespace, src_pod) (rate(netobs_drop_events_flow_total[5m]))` (#150). `NETOBS_DROP_FLOW_ALLOW_NAMESPACES`에 등록된 namespace에서만 emit되므로 미설정 시 비어 있다
- `gpu`: `avg by(node, src_namespace, src_pod, src_pod_uid) (pod:gpu_util_p95:5m)` (#174)

`pod:cpu_throttle_score:5m`, `pod:memory_pressure_score:5m`, error victim query는 `src_pod_uid` 라벨이 없어 UID가 빈 값으로 처리된다.

node-level 메트릭 (`node:gpu_idle:5m` 등)은 namespace / pod 라벨이 없어 pod 페어 입력에서 제외된다. node 단위 분석은 cross-node, service-impact, cross-level layer가 별도 입력 (`CrossNodeMetrics`, `ServiceImpactMetrics`)으로 수행하며 세 layer 모두 기본 활성이다.

운영자는 `-extra-metric` flag로 query를 추가로 등록할 수 있다. 위 query가 참조하는 recording rule이 cluster의 PrometheusRule (`deploy/gpuobs/base/prometheus-rule-*.yaml`)로 deploy되어 있어야 fetcher가 데이터를 받는다.

## CLI 사용

### 빌드

```sh
make build-correlation-debug
```

산출물은 `./bin/correlation-debug`다.

### Prometheus 접근 준비

cluster 외부에서 실행하려면 Prometheus 서비스에 접근 경로가 필요하다. 두 가지 방법 중 하나를 사용한다.

- 포트 포워딩: `kubectl port-forward -n monitoring svc/kube-prometheus-stack-prometheus 9090:9090`
- ClusterIP 직접 접근 (운영자가 cluster 네트워크에서 실행 시): Prometheus svc IP를 `-prometheus-url`로 전달

### 실행 예시

```sh
# 직전 1시간 윈도우 산출
./bin/correlation-debug -prometheus-url http://localhost:9090 -window 1h

# 24시간 윈도우 + 추가 metric 등록
./bin/correlation-debug \
  -prometheus-url http://localhost:9090 \
  -window 24h \
  -min-samples 60 \
  -extra-metric 'rate(container_cpu_usage_seconds_total[5m])'

# Top-N 강한 상관 추출 (jq 후처리)
./bin/correlation-debug -window 1h | \
  jq '[.[] | select(.status == "ok")] | sort_by(-.max_abs_value) | .[:10]'
```

### 환경 변수

`PROMETHEUS_URL` env가 `-prometheus-url` flag보다 우선순위 낮은 default로 적용된다.

## 출력 schema

CLI는 `[]CorrelationResult`를 indented JSON으로 stdout에 emit한다. 각 element의 주요 필드는 다음과 같다. 예시는 pod 페어 결과이며 아래 필드 설명에 적은 나머지 필드는 생략했다.

```json
{
  "pair": {
    "src_namespace": "gpu-monitoring",
    "src_pod": "dcgm-dcgm-exporter-85bp8",
    "src_pod_uid": "",
    "src_metric": "pod:cpu_throttle_score:5m",
    "dst_namespace": "ebpf-project",
    "dst_pod": "netobs-agent-5trsf",
    "dst_pod_uid": "<pod UID>",
    "dst_metric": "histogram_quantile(0.99, sum by(node, src_namespace, src_pod, src_pod_uid, le) (rate(netobs_pod_stage_latency_labeled_seconds_bucket[5m])))"
  },
  "max_abs_signed_value": -0.1808,
  "max_abs_lag": 1,
  "max_abs_value": 0.1808,
  "sample_count": 121,
  "status": "ok"
}
```

필드 의미는 다음과 같다.

- `pair`: 페어 정체성 8필드 (`src_namespace`, `src_pod`, `src_pod_uid`, `src_metric`, `dst_namespace`, `dst_pod`, `dst_pod_uid`, `dst_metric`). `src_pod_uid` / `dst_pod_uid`는 입력 recording rule이 이 라벨을 보존할 때만 채워진다. `pod:cpu_throttle_score:5m`과 `pod:memory_pressure_score:5m`은 cAdvisor `pod` / `namespace` 라벨에서 alias만 만들어 UID가 없으므로 빈 문자열로 emit된다
- `max_abs_signed_value`: 채택 lag의 부호 있는 Pearson 산출값 (-1에서 1 사이). SelectTopN 방향 게이트 (#367)가 부호를 읽는 필드로, lag별 전체 map이던 종전 `correlation_by_lag`를 대체한다 (#406)
- `max_abs_lag`: 최대 절대값을 보인 lag step
- `max_abs_value`: 최대 절대값 그 자체 (운영자가 "강한 상관"으로 거를 때 쓰는 일차 지표)
- `sample_count`: NaN/Inf pairwise 제거 후 유효 표본 수
- `status`: 산출 분류 (`ok` / `partial` / `skipped_low_samples` / `skipped_constant`)
- `f_statistic`, `p_value`, `granger_ok`: Granger causality 산정 결과 (#69). `granger_ok`가 false면 두 값은 0이다
- `impact_seconds`, `impact_ok`: latency victim 전용 effect size (#146)
- `impact_magnitude`, `impact_magnitude_ok`, `impact_pvalue`, `impact_pvalue_ok`: victim 신호별 단위의 effect size와 그 유의성 (#175)
- `node_pair`와 `is_cross_node`, `service_impact_pair`와 `is_service_impact`, `cross_level_pair`와 `is_cross_level`: cross-node, service-impact, cross-level layer 결과를 구분하는 필드. 해당 layer 결과에서는 이 필드에 페어 정보가 들어가고, `pair`는 모든 필드가 빈 문자열인 객체로 남는다

`status`별 의미는 `types.go`의 const 주석을 참고한다.

## 산출 알고리즘

본 라이브러리의 상관계수 산출은 다음 6 단계로 구성된다. 1-4 단계가 라이브러리 본체 (`CorrelationResult` slice 반환)이고 5-6 단계는 exporter가 추가로 수행한다.

### 1단계 시계열 수집 (`fetcher.go`)

`DefaultMetrics`와 `ExtraMetrics`의 모든 query를 동일한 `[endTime - Window, endTime]` 범위에 대해 `Step` 간격으로 `/api/v1/query_range` 호출로 fetch한다. query마다 goroutine으로 병렬 fetch하며 query 순서는 결과 순서로 보존된다. 응답 body는 `maxFetchResponseBytes` (100 MiB) 상한으로 가드되어 한 query의 거대한 응답이 메모리를 폭주시키는 상황을 차단한다.

### 2단계 Pod 페어 enumeration (`pair.go`)

fetch된 모든 `LabeledSeries`를 `node` 라벨로 그룹화한 뒤 같은 노드 내에서 suspect (cause score)에서 victim (latency / throughput / error / gpu)으로 가는 방향의 페어만 생성한다 (#406). SelectTopN이 이 방향만 채택하므로 suspect↔suspect / victim↔victim / 역방향 페어는 enumerate 단계에서 사전 제외되어 헛계산이 없다. self-pair와 cross-node pair도 본 단계에서 제외된다. Pod 정체성은 `(node, src_namespace, src_pod, src_pod_uid)` 4 키로 결정되어 namespace나 pod 이름이 재사용되는 StatefulSet 환경에서도 재생성 전후의 시리즈를 정확히 구분한다.

### 3단계 lag별 Pearson 산출 (`pearson.go`)

각 페어에 대해 `LagSteps` (기본 `[-1, 0, 1]`)의 각 lag k마다 cross-correlation 관례에 따라 `corr(a[t], b[t+k])`를 산출한다. lag k가 양수면 a가 b를 k step 앞서는 propagation 관계 (예: CPU 부하 발생 후 GPU latency가 30s 뒤 올라가면 lag=+1에서 최대 상관)다. 산출 수식은 Pearson 정의를 그대로 사용한다.

```text
              Σ (xi - mean(x)) · (yi - mean(y))
corr(x, y) = ───────────────────────────────────────────
              √ ( Σ (xi - mean(x))² · Σ (yi - mean(y))² )
```

분자는 두 시계열의 공분산에 표본 수 N을 곱한 값이고 분모는 두 표본 표준편차의 곱에 N을 곱한 값이다. 두 N이 약분되어 corr는 표본 수 N과 무관한 정규화된 값 (`-1 ≤ corr ≤ 1`)이 된다.

### 4단계 최대 절대값 채택

세 lag 결과 중 `|corr|`가 최대인 값을 `max_abs_value`로, 그 lag을 `max_abs_lag`으로, 그 lag의 유효 표본 수를 `sample_count`로 채택한다. 이 단계는 절대값 채택이라 양의 상관과 음의 상관 (anti-correlation)을 동등하게 강한 신호로 본다. 부호는 5단계의 방향 게이트가 따로 본다. 모든 lag의 corr이 정확히 0이어도 첫 OK lag의 정보가 기록되어 `sample_count=0` / `max_abs_lag=0` 같은 schema 거짓말을 차단한다.

### 5단계 victim/suspect 정규화와 dimension 분류 (`topn.go`, exporter)

페어의 정확히 한쪽이 victim 메트릭 (`latency`, `throughput`, `error`, `gpu` 신호)인 경우만 noisy neighbor 모델 (suspect 자원 압박이 victim 품질 저하를 일으킴)에 부합한다고 보고 채택한다. `Src=suspect, Dst=victim` 방향 판정은 EnumeratePairs의 사전필터 (#406)와 동일 함수 (`classifyVictimSignal`)를 공유하며, SelectTopN 단계의 방향 가드는 방어적으로 유지된다. lag 부호도 자연스럽게 "suspect → victim" 인과 방향으로 정렬된다.

상관 부호도 본다 (#367). 채택 lag의 상관 부호가 victim 신호의 악화 방향과 맞는 페어만 남긴다. 값이 커질수록 나빠지는 `latency`와 `error`는 양의 상관만, 값이 작아질수록 나빠지는 `throughput`과 `gpu`는 음의 상관만 간섭 후보다.

dimension 분류는 suspect metric query 문자열의 substring 매칭으로 결정한다. 더 구체적인 키워드가 먼저 매칭되도록 다음 순서로 평가한다.

1. `gpu`가 포함되면 `gpu` (예: `pod:gpu_memory_utilization_ratio:5m`)
2. `network`가 포함되면 `network` (예: `pod:network_throughput_score:5m`)
3. `memory`가 포함되면 `memory` (예: `pod:memory_pressure_score:5m`)
4. `cpu` 또는 `compute`가 포함되면 `cpu` (예: `pod:cpu_throttle_score:5m`, `pod:host_compute_stall_score:5m`)
5. 그 외는 `unknown`으로 분류되어 결과에서 제외

이 우선순위 덕에 `gpu_memory_utilization_ratio` 같은 합성 키워드가 `memory`가 아닌 `gpu`로 정확히 분류된다.

### 6단계 Top-N 선택 (`topn.go`, exporter)

`(victim_namespace, victim_pod, victim_pod_uid, victim_signal, dimension)` 그룹별 `max_abs_value` 내림차순으로 정렬해 상위 `TOP_N` 개에 rank 1..N을 부여한다. 동률은 `(suspect_namespace, suspect_pod, suspect_pod_uid)` lexicographic 순서로 결정성을 보장하며 동일 입력에 대해 결과 순서가 항상 같다.

### 가드와 fallback

각 단계는 다음 규칙으로 비정상 입력을 처리해 NaN이나 1 초과 값이 결과로 새어 나가지 않도록 한다.

- **NaN / Inf pairwise 제거**: timestamp i의 두 시계열 값 중 하나라도 NaN 또는 Inf면 두 값 모두 산출에서 제외. Prometheus가 일부 timestamp에서 NaN을 emit하는 경우 대응.
- **length mismatch truncate**: 두 시계열 길이가 다르면 짧은 쪽 기준으로 자른다. `query_range`가 start / end 정렬되어도 응답이 부분적으로 비는 경우 대응.
- **표본 부족**: NaN / Inf 제거 후 유효 표본 수가 `MinSamples` (기본 60) 미만이면 산출을 skip하고 `status="skipped_low_samples"`, value=0으로 반환.
- **분산 0 (상수 시계열)**: 두 시계열 중 하나라도 모든 샘플 값이 동일하면 Pearson 분모가 0이 되어 NaN. 본 패키지는 NaN 대신 0과 `status="skipped_constant"`로 명시적 fallback.
- **partial 산출**: lag 일부에서만 산출 가능하면 (예: window 끝에 가까운 lag에서 표본 부족) `status="partial"`로 분류. exporter의 `SelectTopN`은 `ok`와 `partial` 두 status만 채택한다.

## 실 클러스터 24h 검증 결과

라이브러리 도입 당시 검증 시점 (dev cluster)의 24시간 윈도우 산출 결과는 다음과 같다.

- 총 산출 페어: 808
- `status=ok`: 672건
- `status=skipped_constant`: 136건 (트래픽 없는 dev 상태의 일부 score가 sustained 0)
- NaN 출현: **0건** (수용 조건 충족)
- `|max_abs_value| > 1`: **0건** (수용 조건 충족)
- `max_abs_value` 최대: 0.7584
- `max_abs_value` 중앙값: 0.0396

수용 조건 "실 클러스터의 24h 데이터로 호출되어 합리적 (NaN 없음, 절대값 1 이하) score를 반환" 충족.

## 합성 시나리오 cross-validation

[GPU 유휴 원인 진단 가이드](../../docs/correlation/diagnosis-gpu-idle.md)의 합성 시나리오 (CPU stress, iperf3 네트워크 부하)와 이 패키지 산출 결과의 일치성 검증은 다음 절차로 수행한다.

- dev cluster에 stress-ng / iperf3 workload Pod을 5분 이상 가동
- `kubectl port-forward`로 Prometheus 접근
- `./bin/correlation-debug -window 10m -min-samples 10` 실행
- 결과에서 부하 Pod의 `pod:cpu_throttle_score:5m` 또는 `pod:network_throughput_score:5m`과 인접 Pod의 latency 사이 `max_abs_value`가 0.5 이상으로 잡히는지 확인

위 절차는 수동이다. 같은 종류의 부하는 workload-injector Job (`test/injector-examples/`)으로도 인가할 수 있다 (#52).

## 한계

- **lag 범위**: 기본 ±1 step (30s)만 산출. 더 긴 propagation delay는 `-lag-steps` flag로 확장 (예: `-3,-2,-1,0,1,2,3`)
- **pod 페어는 same-node 한정**: pod 단위 페어는 같은 노드 안에서만 만든다. 노드 간 영향은 node 단위 cross-node interference layer가 따로 분석한다 ([cross-node-interference.md](../../docs/correlation/cross-node-interference.md))
- **N^2 cost**: 노드당 pod 수가 많을수록 페어 수가 2차로 증가한다. pod 페어 수가 `PodMaxPairs` (기본 32768)를 넘으면 |corr| 상위 `PodMaxPairs`개 페어만 결과에 남기고(Granger, effect size 포함) 나머지는 버린다. 버린 페어 수는 `correlation_pairs_truncated_total{layer="pod"}`로 노출한다 (#406)
- **Prometheus 인증**: kube-prometheus-stack default unauth in-cluster 가정. mTLS / OIDC 환경은 reverse proxy로 우회 필요
- **단순 max 결합**: `pod:host_compute_stall_score:5m`은 CUDA launch 부족과 GPU memory 포화 두 신호의 단순 max라 두 신호가 동시에 높을 때 어느 쪽인지 구분되지 않는다

## correlation-exporter

`cmd/correlation-exporter`는 본 라이브러리를 reuse하는 long-running Deployment다. `RECONCILE_INTERVAL` cadence로 `Correlate(ctx, time.Now())`를 호출하고 `SelectTopN`으로 Top-N noisy neighbor 페어를 추출해 Prometheus 메트릭과 REST API (`/api/v1/*`)로 노출한다. 전체 환경 변수와 flag, 기본값은 루트 [README.md](../../README.md#correlation-exporter)의 Configuration 표에 있다.

### 설치

dev 클러스터도 ghcr 이미지를 `IfNotPresent`로 받으므로 deploy 전에 push한다. 같은 태그를 재push하면 노드에 반영되지 않아, 코드가 바뀌면 `make bump`로 새 태그를 만든다.

```sh
make build-correlation-exporter
make image-push-correlation-exporter
make deploy-correlation-dev
```

prod 클러스터는 ghcr의 정식 이미지를 가져온다.

```sh
make image-push-correlation-exporter
make deploy-correlation-prod
```

배포 직후 `/readyz`는 첫 reconcile이 성공할 때까지 503을 반환한다. 그동안 ServiceMonitor가 endpoint를 not ready로 보고 scrape가 건너뛰어 stale 0 값이 emit되지 않는다. cluster Prometheus가 정상이면 첫 reconcile은 통상 수 초 내 완료되며 그 후 readyz가 200으로 전환된다. `kubectl logs`의 `reconcile ok: ...` 로그로 진행 상태를 확인 가능하다.

### 메트릭 카탈로그

`correlation-exporter`가 `/metrics`에서 emit하는 series는 다음과 같다. 먼저 pod 단위 noisy neighbor 계열이다.

- `correlation_noisy_neighbor_score{victim_namespace, victim_pod, victim_pod_uid, victim_signal, suspect_namespace, suspect_pod, suspect_pod_uid, resource_dimension, rank}`: Pearson 상관계수 최대 절대값. 0 ~ 1 사이
- `correlation_noisy_neighbor_lag_seconds{...동일 라벨...}`: 최대 절대값이 잡힌 lag의 초 단위 환산. 양수면 suspect가 victim 신호보다 앞서는 방향
- `correlation_noisy_neighbor_pvalue{...동일 라벨...}`: Granger causality p-value. Granger 검정이 성립한 페어에만 emit된다. 산정식은 [granger-causality.md](../../docs/correlation/granger-causality.md)에 있다
- `correlation_noisy_neighbor_impact_seconds{...동일 라벨...}`, `correlation_noisy_neighbor_impact_magnitude{...동일 라벨...}`, `correlation_noisy_neighbor_impact_pvalue{...동일 라벨...}`: effect size와 그 유의성. 산정에 성공한 페어에만 emit된다. 설명은 [effect-size.md](../../docs/correlation/effect-size.md)에 있다
- `correlation_noisy_neighbor_causal_strength{...동일 라벨...}`: Pearson 강도 (0.5), Granger 유의성 (0.3), effect size 유의성 (0.2)을 가중합한 0 ~ 1 통합 인과강도 (#176)
- `correlation_noisy_neighbor_gone_pod_last_seen_timestamp_seconds{...동일 라벨...}`: suspect나 victim pod가 분석 시점에 `kube_pod_info`에서 사라진 페어에만 emit되는 그 pod의 마지막 확인 시각(unix 초). 값은 사라진 쪽 중 가장 이른 시각이고(창 안에서 확인된 적이 없으면 창 시작) 정상 상태에서는 시리즈가 없다
- `correlation_dominant_dimension{victim_namespace, victim_pod, victim_pod_uid, dimension}`: victim 단위 dominant dimension (#69)

다른 layer와 영향 그래프의 메트릭이다.

- `correlation_cross_node_score{victim_node, suspect_node, dimension}`: cross-node interference layer의 score (#84)
- `correlation_service_impact_score{victim_namespace, victim_workload, suspect_node, dimension}`: service-impact layer의 score (#148)
- `correlation_cross_level_score{node, pod_namespace, pod, direction, dimension}`: cross-level layer의 score. `direction`은 `node_to_pod` 또는 `pod_to_node`다 (#149)
- `correlation_impact_graph_node_degree{namespace, pod, pod_uid, direction}`: 영향 전파 그래프 정점의 차수. `direction`은 `out` 또는 `in`이다 (#151)
- `correlation_impact_root_reach{namespace, pod, pod_uid}`: 근원 suspect에서 도달 가능한 victim 수 (#151)

exporter 자신의 self-health 메트릭이다.

- `correlation_snapshot_age_seconds`: 마지막 reconcile snapshot의 나이(초) (#405)
- `correlation_fetch_errors_total{query}`: query별 fetch 실패 누적 (#405)
- `correlation_pairs_truncated_total{layer}`: layer별 페어 상한으로 잘려 나간 페어 수의 누적 (#406)
- `correlation_reconcile_duration_seconds`: 마지막 reconcile cycle의 walltime
- `correlation_reconcile_pairs_total`: `Correlate` 산출 페어의 누적 합계
- `correlation_reconcile_neighbors_total`: `SelectTopN` 채택 후 emit된 noisy neighbor 엔트리의 누적 합계
- `correlation_reconcile_skipped_total{reason}`: skip된 페어의 누적 합계. reason은 `low_samples` 또는 `constant`
- `correlation_reconcile_partial_total`: 일부 query의 fetch가 실패한 cycle의 누적 (#405)
- `correlation_reconcile_metrics_expected`: 마지막 cycle이 fetch를 시도한 활성 query 수. 활성 layer의 입력을 중복 없이 합친 `PlannedQueries` 기준이다
- `correlation_reconcile_metrics_observed`: 마지막 cycle에서 fetch에 성공한 query 수. expected와 다르면 그 차이만큼 fetch 실패가 있었던 상태다 (결과가 정상적으로 빈 query는 성공으로 센다)
- `correlation_reconcile_last_success_timestamp_seconds`: fetch 실패가 0건인 마지막 reconcile의 epoch (#405)
- `correlation_reconcile_errors_total`: 누적 reconcile 에러 수

`resource_dimension` 라벨 값은 `cpu`, `memory`, `network`, `gpu` 네 가지다. disk 차원 cause score가 없어 `disk_io`는 값에 없다. `victim_signal` 라벨 값은 `latency`, `throughput`, `error`, `gpu` 네 가지이며 victim 신호의 종류를 나타낸다. `rank` 라벨은 1부터 `TOP_N` (기본 10)까지로 제한된다.

### 카디널리티 분석

noisy_neighbor 계열 gauge는 모두 같은 라벨 셋을 쓴다. gauge 하나의 시리즈 상한은 victim pod 수 × `victim_signal` 4 × dimension 4 × rank `TOP_N`이다. 예를 들어 victim 1000 pod, `TOP_N` 10이면 gauge 하나당 최대 160,000 series다. p-value와 effect size 계열 gauge는 산정에 성공한 페어에만 emit되므로 score보다 적거나 같다. `TOP_N`의 binary-side 상한은 100으로 가드되어 운영자가 의도치 않게 series 폭주를 일으킬 수 없다.

### 메트릭 확인 명령

배포 후 메트릭이 정상 emit되는지를 세 위치에서 확인 가능하다. cluster 외부 접근에 port-forward가 막힌 환경 (예: socat 미설치)에서는 cluster 내부 Pod의 `kubectl exec`로 우회한다.

#### 1. Prometheus 쿼리 (cluster 내)

가장 정확한 방법이다. dev cluster의 Prometheus Pod에서 직접 쿼리한다.

```sh
PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')

# 특정 victim 의 dimension 별 Top-N
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=topk(10,correlation_noisy_neighbor_score{victim_pod="victim"})' | jq

# 특정 (victim, suspect, dimension) 페어의 score
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=correlation_noisy_neighbor_score{victim_pod="victim",suspect_pod="suspect-sync",resource_dimension="cpu"}' | jq

# victim namespace 별 series 분포
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=count(correlation_noisy_neighbor_score)by(victim_namespace,resource_dimension)' | jq

# self-health 누적 카운터
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=correlation_reconcile_pairs_total' | jq
```

#### 2. Grafana dashboard

`correlation noisy neighbor` (uid `correlation-overview`) dashboard를 사용한다.

- `kubectl port-forward -n monitoring svc/kube-prometheus-stack-grafana 3000:80` 후 브라우저에서 `localhost:3000` 접속
- `correlation noisy neighbor` dashboard 열기
- variable `Victim namespace`, `Victim pod`, `Dimension`, `Victim signal`로 drill down
- 테이블의 `score` 컬럼이 0.85 이상 빨강, 0.7 이상 주황, 0.5 이상 노랑 임계로 표시되어 강한 페어를 한 눈에 식별 가능

#### 3. exporter `/metrics` 직접 호출

가장 raw 한 출력으로 라벨 셋 전체와 정확한 값을 확인한다. cluster 내 임의 Pod에서 wget으로 호출한다.

```sh
PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')

# noisy neighbor 전체
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- http://correlation-exporter.ebpf-project.svc.cluster.local:9830/metrics | \
  grep '^correlation_noisy_neighbor_score'

# self-health 메트릭
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- http://correlation-exporter.ebpf-project.svc.cluster.local:9830/metrics | \
  grep '^correlation_reconcile'
```

#### 결과가 비어 있을 때

`MIN_SAMPLES=60` (step 30s) 가드 때문에 base 설정 (`WINDOW=1h`)과 dev overlay (`WINDOW=30m`) 모두에서 페어가 30분 미만 운영되면 `correlation_reconcile_skipped_total{reason="low_samples"}`로 분류되어 score 메트릭이 emit되지 않는다. dev 검증에서 빠른 결과 확인이 필요하면 다음과 같이 임시로 `MIN_SAMPLES`를 낮춘다 (검증 후 원복).

```sh
kubectl patch configmap -n ebpf-project correlation-exporter \
  --patch '{"data":{"MIN_SAMPLES":"10"}}'
kubectl rollout restart deployment -n ebpf-project correlation-exporter
```

### alert runbook

#### CorrelationStrongNoisyNeighbor

특정 victim pod의 victim 신호(latency, throughput, error, gpu 중 하나)가 한 suspect pod의 자원 변동과 max |corr| 0.85 초과로 10분 지속 동조하고, 같은 (victim namespace·pod, suspect namespace·pod, resource_dimension) 조합에 인과 증거 (`correlation_noisy_neighbor_causal_strength > 0.6` 또는 `correlation_noisy_neighbor_pvalue < 0.05`)가 있는 상태다 (#366). alert는 `victim_signal`을 집계에서 빼므로 score와 인과 증거가 서로 다른 victim 신호에서 나왔을 수 있다. 다음 순서로 대응한다.

- alert label의 `victim_namespace/victim_pod`와 `suspect_namespace/suspect_pod`, `resource_dimension`을 확인
- Grafana `correlation-overview` dashboard에서 두 라벨로 drill down 해 lag_seconds 방향 (양수면 suspect가 victim보다 앞섬)을 점검
- 원본 시계열은 `kubectl port-forward`로 Prometheus에 접근해 해당 cause score(예: `pod:cpu_throttle_score:5m{src_pod="<suspect>"}`)와, dashboard의 `Victim signal` variable로 score가 높은 victim 신호를 확인한 뒤 그 신호의 query를 같은 1시간 윈도우로 비교
- 본 패키지의 1회성 재현은 `./bin/correlation-debug -window 1h -extra-metric 'pod:cpu_throttle_score:5m{src_pod="<suspect>"}'` 형태로 수행

사라진 pod가 낀 페어는 이 alert에서 제외된다. 삭제된 pod는 분석 창에 남은 표본으로 30분 안팎 계속 순위에 오르므로, `correlation_noisy_neighbor_gone_pod_last_seen_timestamp_seconds`가 있는 페어는 경보 대상이 아니다. 판정은 `kube_pod_info`의 (namespace, pod)별 마지막 표본이 전체 최신 표본보다 2분 이상 앞서거나 분석 창 안에 아예 없는지로 하므로, kube-state-metrics가 관측 대상 namespace를 모두 수집해야 한다. 같은 판정을 `/api/v1/noisy-neighbor` 항목의 `suspect_gone`과 `victim_gone`으로 확인하고 `exclude_gone=true`로 그런 항목을 뺀 목록을 받는다. kube-state-metrics 조회가 실패하거나 결과가 비거나 2분 넘게 지연되면 판정을 건너뛰어 모든 페어가 경보 대상으로 남는다. 판정은 pod 이름 단위라 같은 이름으로 재생성된 pod(StatefulSet)의 이전 인스턴스는 표시하지 않으며, `/api/v1/gpu-rca`와 `/api/v1/events`는 이 판정을 반영하지 않는다.

#### CorrelationExporterStalled

마지막 완전 성공 reconcile이 10분 이상 지났다. #405부터 `correlation_reconcile_last_success_timestamp_seconds`는 fetch 실패 0건 cycle만 갱신하므로, 전면 정체뿐 아니라 일부 query의 지속 fetch 실패로도 발화한다. 다음을 점검한다.

- `kubectl -n ebpf-project get pods -l app.kubernetes.io/name=correlation-exporter`로 Pod 상태와 restart count 확인
- `correlation_reconcile_partial_total`이 함께 증가 중이면 부분 실패 경로다. `correlation_fetch_errors_total`의 `query` 라벨로 실패 query를 특정하고 해당 recording rule 가용성 점검
- 부분 실패 경로에서는 snapshot이 계속 교체되어 API의 `snapshot_stale`이 false로 남는다. 이때 응답이 부분 입력 산출물인지는 `snapshot_partial`로 확인
- Pod가 정상이고 partial 증가가 없으면 `kubectl logs`로 reconcile error 메시지 확인 (Prometheus 응답 코드, query 문법, timeout)
- Prometheus 서비스 도달성 확인. ConfigMap의 `PROMETHEUS_URL`이 cluster 내 도달 가능한 svc를 가리키는지 점검

#### CorrelationExporterReconcileErrors

reconcile cycle이 10분 윈도우에서 3회 이상 에러로 종료됐다.

- `kubectl logs`로 에러 메시지 확인
- Prometheus 응답이 5xx면 cluster Prometheus의 load와 query 성능 점검
- query 문법 에러면 `DefaultMetrics`의 recording rule이 변경됐는지 확인

#### CorrelationExporterPartialFetch

reconcile cycle이 30분 윈도우에서 3회 이상 부분 fetch 실패로 진행됐다 (#405). 산출은 부분 입력으로 계속되지만 실패가 이어지면 last_success 동결로 `CorrelationExporterStalled`가 뒤따르므로, 본 warning 단계에서 원인을 제거한다.

- `correlation_fetch_errors_total`의 `query` 라벨로 실패 query 특정
- 실패 query가 recording rule이면 해당 rule의 존재와 산출 여부를 Prometheus에서 확인
- `kubectl logs`의 `correlate: fetch failed for query` 라인으로 실패 원인 (응답 코드, timeout) 확인
- 부분 실패 cycle이 만든 snapshot을 읽는 동안 snapshot 기반 API 6종(`noisy-neighbor`, `cross-node-interference`, `service-impact`, `cross-level`, `impact-graph`, `impact-paths`)은 `snapshot_partial=true`로 응답한다. cycle 단위 판정이라 해당 응답의 layer와 무관한 query가 실패해도 true이며, pod 소멸 판정용 보조 조회 실패와 페어 수 상한 절단은 포함하지 않는다

#### node API의 status가 ok인데 alert가 firing 중일 때

`/api/v1/node/{node}`는 firing alert가 pending 진입 후 `ALERT_STATUS_MIN_HOLD`(기본 10m) 이상 지속돼야 status에 반영한다 (#379). 그보다 어린 alert는 `status`, `status_basis`, `status_alerts`에 나타나지 않고 `suppressed_alerts`에 alertname으로만 실린다.

- `suppressed_alerts`에 이름이 있으면 지속성 미달로 보류된 상태다. hold를 넘기면 같은 이름이 `status_alerts`로 옮겨 가며 status에 반영된다
- 같은 alertname의 다른 인스턴스가 이미 hold를 넘겼으면 그 이름은 `status_alerts`에만 실린다
- `node-map`과 `overview`는 이 게이트 없이 firing 여부만 보므로, 같은 시점에 node-map은 `warning`인데 node API는 `ok`일 수 있다. 이때 `suppressed_alerts`가 그 차이의 근거다
- alert의 severity와 시작 시각은 incidents API에서 확인

#### CorrelationExporterMetricsAbsent

`correlation_reconcile_last_success_timestamp_seconds` 시리즈가 5분 이상 부재하다 (#405). exporter 미기동, 첫 reconcile 실패로 인한 NotReady (Endpoints 이탈), scrape 설정 문제 중 하나로 self-health 관측 자체가 끊긴 상태다. Stalled 계열은 시리즈가 존재해야 발화하므로 본 alert만이 이 구간을 감지한다.

- `kubectl -n ebpf-project get pods -l app.kubernetes.io/name=correlation-exporter`로 Pod 존재와 상태 확인
- Pod가 Running인데 NotReady면 `kubectl logs`로 첫 reconcile 실패 원인 확인 (readyz는 첫 성공 전까지 503)
- Pod가 Ready면 ServiceMonitor의 scrape 대상 등록 여부를 Prometheus targets에서 확인

### 운영자 drill-down 절차

`CorrelationStrongNoisyNeighbor` alert을 받았을 때 정확히 같은 결과를 CLI에서 재현하는 방법은 다음과 같다.

```sh
kubectl port-forward -n monitoring svc/kube-prometheus-stack-prometheus 9090:9090 &
./bin/correlation-debug -prometheus-url http://localhost:9090 -window 1h | \
  jq '[.[] | select((.status == "ok" or .status == "partial") and (.pair.dst_metric | test("latency"))) ] |
      sort_by(-.max_abs_value) | .[:10]'
```

본 결과의 상위 페어가 alert label의 (victim, suspect)와 일치해야 한다. 일치하지 않으면 exporter의 `RECONCILE_INTERVAL`보다 짧은 시간에 상관 관계가 사라졌거나 (Pod 재시작 등) `WINDOW` 차이로 인한 noise가 의심된다.

## 외부 의존

### gonum (mat / stat/distuv)

#69의 Granger causality 산정에 OLS 회귀와 F-distribution의 p-value 계산이 필요하다. Go 표준 라이브러리에 두 기능이 없어 `gonum.org/v1/gonum/mat` (행렬 연산)와 `gonum.org/v1/gonum/stat/distuv` (F 분포)를 `internal/correlation/granger/` 패키지의 의존으로 신규 추가했다. correlation-exporter binary 크기가 약 1 MB 증가하며 build time 영향은 미미하다.
