# resource-anomaly-spike 운영 가이드

이슈 #89의 5분 z-score 기반 자원 이상 징후 자동 highlight에 대한 운영 가이드다. `observability-overview` dashboard의 신규 row `Resource anomaly spike`에 4개 도메인(GPU utilization, network drop rate, CPU throttle, memory pressure)의 5분 z-score를 timeseries 패널 4개로 시각화해, 직전 7일 baseline에서 벗어난 outlier를 자동으로 highlight한다. #88의 1시간 z-score(`Capacity trends` row)가 장기 capacity planning용이라면 본 row는 RCA를 위한 즉각적인 spike 감지용이다.

## 사용 시나리오

본 가이드는 즉시 대응의 3단계 흐름을 따른다.

- 1단계 spike 감지: `Resource anomaly spike` row의 4 z-score 패널에서 `|z| > 3`(red) 또는 `|z| > 2`(orange) 색상으로 highlight된 시점 식별
- 2단계 alert 식별: alert annotation(`*-anomaly` component 라벨)의 vertical line과 시점이 일치하는지 #90의 annotation hover로 확인
- 3단계 RCA 진입: 패널의 drill-down link로 `netobs-overview` 또는 `gpuobs-overview` 또는 `correlation-overview` 또는 `rca-summarizer` 진입해 root cause 추적 후 워크로드 재배치 또는 limit 상향 검토

## 패널 구성

| 도메인 | base record | z-score record | alert |
|---|---|---|---|
| GPU utilization | `cluster:gpu_util_5m_avg` | `cluster:gpu_util_zscore:5m` | `GPUUtilSpikeDetected` |
| Network drop rate | `cluster:network_drop_5m_rate` | `cluster:network_drop_zscore:5m` | `NetworkDropSpikeDetected` |
| CPU throttle ratio | `cluster:cpu_throttle_5m_avg` | `cluster:cpu_throttle_zscore:5m` | `CPUThrottleSpikeDetected` |
| Memory pressure ratio | `cluster:memory_pressure_5m_avg` | `cluster:memory_pressure_zscore:5m` | `MemoryPressureSpikeDetected` |

4 패널이 2x2 grid로 배치된다.

## z-score 임계의 운영적 의미

z-score는 `(current 5분 평균 - 직전 7일 baseline 평균) / clamp_min(직전 7일 baseline stddev, floor)`로 산출되며 baseline 대비 현재 값의 표준편차 거리를 의미한다. 평탄한 baseline 케이스(stddev=0) 의 spike 감지 불가 risk 차단 위해 도메인별 floor(GPU util=1, network drop=0.1, CPU throttle=0.01, memory pressure=0.01) 로 stddev 최소값을 보장한다.

- `|z| <= 1`: 정상 범위(68% 신뢰구간 inside)
- `1 < |z| <= 2`: 약한 변동(green 표시 유지)
- `2 < |z| <= 3`: 약한 spike(orange highlight, 95% 신뢰구간과 99.7% 신뢰구간 사이)
- `|z| > 3`: 강한 spike(red highlight, 99.7% 신뢰구간 outside, 3-sigma rule)
- `|z| > 5`: 극단적 이상(즉시 root cause 추적 권장)

z-score는 `clamp(-5, 5)`로 시각화 안정성을 위해 산출 범위가 제한된다.

패널 색상은 양방향(`|z|`) 기준이지만 alert는 유해한 방향에서만 발화한다 (#365). 방향별 조건은 아래 "alert 4종의 발화 조건과 action 가이드" 표에 있다.

## #88 capacity-trends 와의 시간 척도 분리

| 측면 | `Capacity trends` row (#88) | `Resource anomaly spike` row (#89) |
|---|---|---|
| 윈도우 | 1시간 평균 | 5분 평균 |
| baseline | 30일(`[30d] offset 1h`) | 7일(`[7d] offset 5m`) |
| 의도 | 장기 capacity planning | 즉시 RCA spike 감지 |
| alert 방향 | 양방향(`abs(z) > 3`) | 유해 방향만(GPU는 `z < -3`, 나머지는 `z > 3`) |
| alert sustained | 30분 | 5분 |
| alert severity | warning | warning |
| alert component | `*-capacity` | `*-anomaly` |

두 row가 같은 dashboard에 공존하지만 시간 척도와 component 라벨로 명확 분리되어 운영자 혼선이 차단된다.

## component 라벨 `*-anomaly` 의 의미

| component | 도메인 | dashboard annotation 노출 |
|---|---|---|
| `gpuobs-anomaly` | GPU utilization spike | `observability-overview`, `gpuobs-overview`, `gpu-network-correlation`, `rca-summarizer` |
| `netobs-anomaly` | Network drop rate spike | `observability-overview`, `netobs-overview`, `gpu-network-correlation`, `rca-summarizer` |
| `cpu-anomaly` | CPU throttle ratio spike | `observability-overview`, `rca-summarizer`(전체 노출) |
| `memory-anomaly` | Memory pressure ratio spike | `observability-overview`, `rca-summarizer`(전체 노출) |

## alert 4종의 발화 조건과 action 가이드

조건은 방향성 임계다 (#365). drop, CPU throttle, memory pressure는 상승만 이상으로 보고, GPU utilization은 급락만 이상으로 본다. GPU 사용률 급등은 정상 활용이라 발화하지 않는다.

| alert | 조건 | action |
|---|---|---|
| `GPUUtilSpikeDetected` | `cluster:gpu_util_zscore:5m < -3` for 5m | 잘 돌던 GPU 워크로드의 스톨 또는 중단 원인 추적 |
| `NetworkDropSpikeDetected` | `cluster:network_drop_zscore:5m > 3` for 5m | netobs-overview의 drop_category 별 분포 확인 후 link quality 또는 NIC saturation 추적 |
| `CPUThrottleSpikeDetected` | `cluster:cpu_throttle_zscore:5m > 3` for 5m | CPU limit 상향 또는 워크로드 재배치 검토 |
| `MemoryPressureSpikeDetected` | `cluster:memory_pressure_zscore:5m > 3` for 5m | memory limit 상향 또는 워크로드 재배치 검토(OOM 임박 위험) |

## 검증

dev cluster에서는 `loadscenarios.injector.netobs.io` CRD(kind `LoadScenario`)의 `spec.kind`로 합성 부하를 걸어 검증한다. `spec.kind` 값은 `internal/injector/loadgen/loadgen.go`의 `Kind*` 상수(`cpu`, `memory`, `network`, `gpu`)다.

- `KindCPU` 워크로드 적용 시 `CPUThrottleSpikeDetected` 발화 확인
- `KindNetwork` 워크로드 적용 시 `NetworkDropSpikeDetected` 발화 확인(드롭 패턴이 명확한 케이스 한정)
- `KindGPU` 워크로드는 GPU 사용률을 올리는 부하라 `GPUUtilSpikeDetected`를 발화시키지 않는다. 이 alert는 사용률 급락(`z < -3`)에서만 발화한다
- `KindMemory` 는 OOM 위험이 있어 자동 verify.sh 대신 manual 검증으로 분리. 합성 부하 시 `MemoryPressureSpikeDetected` 발화 가능

본 검증은 직전 7일 baseline 누적 이후에 가장 안정적이다. baseline 데이터가 일부만 누적된 케이스 에서도 clamp_min floor 적용으로 z-score 산정 자체는 가능하지만 baseline의 신뢰도가 낮아 false positive 위험이 있다.

## 4주 미만 운영 cluster의 graceful degradation

신규 구축 직후처럼 보존 이력이 7일에 못 미치는 동안에는 직전 7일 baseline 산정에 필요한 데이터가 부족해 z-score 결과의 신뢰도가 낮다. Prometheus retention은 40일이라(`deploy/monitoring/prometheus-retention-patch.yaml`) 이력이 쌓인 뒤에는 7일 baseline이 항상 채워진다.

- baseline 데이터가 전혀 없는 신규 배포 직후 케이스: `avg_over_time` 자체가 vector 미 emit 이라 z-score 도 자연 미 emit
- baseline 일부 누적 (1일치 등) 케이스: clamp_min floor 가 stddev 평탄 risk 차단 으로 z-score 산정 가능. 단 baseline 표준 분포 가 충분히 형성 되지 않아 false positive 위험 있음
- 이력이 7일 쌓인 뒤부터 z-score 신뢰도가 안정된다. 그 전까지 dashboard의 alert annotation 결과는 참고용이다

## 후속 도메인 추가 시 체크리스트

본 row의 패턴은 다음 절차로 확장 가능하다.

- `deploy/gpuobs/base/prometheus-rule-capacity-anomaly.yaml`의 `netobs-gpuobs.resource-anomaly-spike.recording` group에 신규 record 2종 추가(`cluster:<domain>_<metric>_5m_avg/rate`와 `cluster:<domain>_<metric>_zscore:5m`)
- `deploy/gpuobs/base/prometheus-rule-alerts.yaml`에서 기존 `*SpikeDetected` 4종이 있는 `netobs-gpuobs.self-health.alerts` group에 신규 alert 1종 추가(`<Domain>SpikeDetected`, severity warning, component `<domain>-anomaly`, 조건은 유해 방향만)
- `deploy/dashboards/overview.json`의 `Resource anomaly spike` row(id 700)에 신규 panel 1종 추가
- `deploy/dashboards/<관련>.json`의 annotation expr에 `<domain>-anomaly` component 추가
- `test/perf/alert-annotation/verify.sh`의 `EXPECTED_COMPONENT_FILTER`와 `test/perf/resource-anomaly-spike/verify.sh`의 기대 record / alert 매핑 갱신
- 본 가이드의 패널 구성 표와 component 라벨 표 갱신

## 비목표

- 머신러닝 기반 anomaly detection은 본 이슈 범위 밖(이슈 원안 명시). z-score statistical baseline 한정
- 다중 변수 anomaly correlation은 #84의 cross-node interference 확장으로 별도 follow-up 이슈로 위임
- self-health 메트릭(BPF map utilization과 ringbuf drops) 의 5분 z-score는 본 row의 4 도메인과 신호 도메인이 다르므로 별도 follow-up
- 1시간 z-score(#88)와 5분 z-score(본 이슈)의 record 통합은 시간 척도 분리 의도와 충돌해 본 이슈 변경 사항 없음
- `*-capacity`와 `*-anomaly` component 라벨의 통합은 #88과 #90의 기존 매핑 표와 충돌해 분리 유지
