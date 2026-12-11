# internal/injector

workload-injector가 사용하는 라이브러리 모음이다. injector binary 자체는 `cmd/workload-injector`에 있으며 본 디렉토리는 부하 모듈(loadgen), blast radius 산출(blastradius), 안전 가드(safety), Prometheus exporter(exporter), LoadScenario reconciler(controller) 다섯 패키지를 둔다.

## 책임 분리

- `loadgen/` — kind 별 부하 모듈 (`cpu`, `memory`, `network`, `gpu`) 의 공통 인터페이스와 K8s API 로 stress Pod 를 spawn / cleanup 하는 helper. `gpu` 는 CUDA devel 이미지에서 nvcc 로 즉석 컴파일한 busy kernel 을 duty cycle 로 돌려 실제 GPU 점유 를 발생시킨다
- `blastradius/` — baseline 과 impact 두 시계열의 평균 latency 차이를 0 ~ 1 정규화한 score 산출과 victim 후보 식별
- `safety/` — duration / intensity 상한, cluster Node 라벨 gate, target 별 ConfigMap annotation lease 로 동시 injection 차단
- `exporter/` — `injector_active`, `correlation_blast_radius_score`, baseline / impact, self-health 메트릭의 `prometheus.Collector` 구현체
- `controller/` — LoadScenario CR을 schedule 또는 score 조건에 따라 reconcile하는 controller mode 구현. 운영 방법은 [docs/injector/auto-scenarios.md](../../docs/injector/auto-scenarios.md)를 따른다

## 동작 lifecycle

`cmd/workload-injector`의 one-shot 실행(Job)은 다음 7단계로 한 cycle의 injection을 수행한다.

1. 입력 검증과 안전 가드 (`safety.CheckDuration`, `safety.CheckIntensity`, `safety.CheckClusterLabel`, target Pod 존재 검증, `safety.AcquireLock`)
2. baseline fetch (`correlation.NewPrometheusFetcher` 로 `BASELINE_WINDOW` 동안의 victim latency p99 수집)
3. `injector_active.Set(1)`, namespace 허용 목록 게이트(`safety.CheckSpawnNamespaceAllowed`, `safety.CheckNamespaceAllowed`), 부하 시작(`loadgen.Start`)
4. `DURATION` 만큼 대기 (ctx cancel 시 즉시 cleanup 흐름)
5. `injector_active.Set(0)` 으로 transition 후 `loadgen.Stop` 으로 spawn 한 Pod cleanup
6. impact fetch(부하 시작부터 종료까지의 구간만 latency 수집)와 `blastradius.Compute`로 victim별 score 산출
7. `Collector.ReplaceBlast` 후 `linger` 30 초 동안 active=0 메트릭을 유지하다 `ClearActive` 로 시계열 emit 중단

## 메트릭 카탈로그

- `injector_active{target_namespace, target_pod, target_node, kind}` gauge: 1 (활성) / 0 (비활성). 부하 종료 직후 30 초 linger 동안 0 으로 유지되어 PodMonitor 의 마지막 scrape 가 transition 을 정확히 잡는다.
- `correlation_blast_radius_score{target_namespace, target_pod, target_node, victim_namespace, victim_pod, victim_pod_uid, kind}` gauge: 0 ~ 1 정규화 score. `(impact - baseline) / baseline` 을 clamp.
- `injector_baseline_latency_seconds{...동일 라벨...}` gauge: 산출 입력 디버깅용
- `injector_impact_latency_seconds{...동일 라벨...}` gauge: 산출 입력 디버깅용
- `injector_duration_seconds{kind}` gauge: 마지막 cycle 의 부하 walltime
- `injector_runs_total{kind, status}` counter: status ∈ {`ok`, `error`, `skipped_gate`}
- `injector_errors_total{kind, stage}` counter: stage ∈ {`baseline_fetch`, `namespace_gate`, `loadgen_start`, `loadgen_stop`, `impact_fetch`}

## 안전 가드

본 이슈의 비목표 "prod 자동 실행 금지" 를 binary 단에서 명시 검증한다.

- `DURATION` 절대 상한 30 분. 초과 시 fail-fast
- `INTENSITY` kind 별 상한: cpu 4000m, memory 2Gi, network 1000M, gpu 100 (목표 점유율 percent)
- `INJECTOR_ALLOW_CLUSTER_LABEL` (기본 `environment=dev`) 매칭 Node 가 cluster 에 0 개이면 fail-fast. prod cluster 는 `environment=prod` 만 가지도록 라벨링되어 있어야 효과가 있다 (운영자 컨벤션)
- 동일 target 동시 injection 차단: ConfigMap annotation lease 패턴으로 lock 획득 실패 시 fail-fast. lease TTL 은 duration 의 2 배

위 네 가드나 target pod 존재 검증이 실패하면 `injector_runs_total{status="skipped_gate"}`를 올리고 종료 코드 1로 끝난다. namespace 허용 목록 게이트(`INJECTOR_ALLOWED_SPAWN_NAMESPACES`, `INJECTOR_ALLOWED_TARGET_NAMESPACES`)가 실패하면 `injector_errors_total{stage="namespace_gate"}`와 `injector_runs_total{status="error"}`를 올리고 종료 코드 1로 끝난다.

## score 기반 자동 트리거

LoadScenario 의 `spec.scoreTrigger` 가 설정 되면 controller 가 correlation 의 간섭 score 를 평가 해 자동 으로 부하 를 트리거 한다. 운영자가 dashboard 로 score 를 확인 한 뒤 수동 으로 LoadScenario 를 만드는 과정 을 자동화 한다.

- 평가 데이터: controller 가 `CORRELATION_URL` (기본 `correlation-exporter` Service) 의 `/api/v1/noisy-neighbor` 를 server-side 필터 (`victim_*`, `suspect_*`, `dimension`) 로 단일 query 해 매칭 페어 의 최대 score 를 산정
- 트리거 조건: `victimRef` 와 suspect (`suspectRef` 생략 시 `targetRef`) 의 최대 score 가 `scoreThreshold` 이상 이면 부하 run 을 트리거. `dimension` 생략 시 전체 차원 중 최대
- poll 주기: `scoreTrigger` 가 있으면 `schedule` 은 직접 트리거 가 아닌 score 평가 poll 주기 로 해석 되고, 실제 run 은 조건 충족 시에만 발생
- debounce: score 가 계속 임계 를 넘더라도 `minInterval` (기본 10m) 이내 에는 재트리거 하지 않음
- 안전장치: 자동 트리거 도 cron 트리거 와 동일 한 경로 (`startRun`) 로 진행 해 동시성 락 / `maxFailures` suspend / prod 차단 gate 를 그대로 적용. 평가 결과 는 `ScoreTriggered` condition (`ThresholdMet` / `BelowThreshold` / `Debounced` / `InvalidThreshold` / `NoScoreProvider` / `ScoreEvalError`) 으로 노출

예제: `deploy/injector/examples/score-trigger-scenario.yaml`.

## alert runbook

### InjectorActive

severity `info`. workload-injector 가 부하 발사 중이라는 사실 자체를 운영자에게 알린다. 부하 종료 후 active=0 reset 으로 자동 해소된다.

- alert label 의 `target_namespace/target_pod`, `kind` 를 확인
- Grafana `workload injector` dashboard의 timeline panel에서 부하 시작 시점 확인
- 부하가 의도된 합성 검증인지 확인. 의도하지 않은 injection 이면 cluster Node 라벨 또는 RBAC 가 잘못된 상태

### BlastRadiusHigh

severity `warning`. 합성 부하가 victim Pod 의 latency 를 baseline 대비 50 % 이상 증가시킨 경우다.

- alert label 의 `victim_namespace/victim_pod` 를 확인
- dashboard의 Blast radius 테이블에서 score가 0.85 이상이면 부하가 운영 워크로드에 명백한 영향을 주는 상태다. 즉시 부하 중단(Job 삭제)을 검토한다
- score 가 0.5 ~ 0.7 이면 의도된 검증 범위 내. 운영 워크로드에 미치는 영향이 합리적인지 운영자가 판단

### InjectorStuck

severity `critical`. binary 의 `DurationLimit` (30 분) 을 넘어 active=1 시계열이 35 분 지속된 상태. 정상 lifecycle 에서는 절대 발생하지 않는다.

- `kubectl -n ebpf-project get pods -l app.kubernetes.io/name=workload-injector` 로 Job Pod 상태 확인. 정상 종료 못한 Pod 가 있으면 강제 삭제
- spawn 된 stress Pod 의 잔존 여부 확인: `kubectl get pods -A -l app.kubernetes.io/name=workload-injector,app.kubernetes.io/component=stress`. 잔존 시 수동 cleanup
- ConfigMap lease 잔존: `kubectl -n ebpf-stress get configmap -l app.kubernetes.io/component=lease` (lock은 부하 pod 생성 namespace에 둔다). 만료된 lease는 운영자가 직접 삭제 (binary가 만료된 lease를 다음 cycle에 자동 갱신하지만 수동 정리로 즉시 해소)

## 운영자 사용 절차

```sh
# 1) build / image
make build-workload-injector
make image-build-workload-injector

# 2) base 매니페스트 적용 (1 회)
make deploy-injector-dev

# 3) 단일 injection 실행. test/injector-examples/의 cpu, memory, network, gpu 예제 Job manifest를
#    직접 edit (image / TARGET_POD / INTENSITY / DURATION) 후 apply한다. 예제의 image 태그는
#    test/injector-examples/README.md의 "사전 조건"대로 빌드한 태그에 맞춘다.
vim test/injector-examples/cpu.yaml
kubectl apply -f test/injector-examples/cpu.yaml

# 4) 메트릭 관찰
PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=injector_active' | jq

# 5) Job 정리 (ttlSecondsAfterFinished 120s 후 자동 삭제되지만 수동 정리 가능)
kubectl delete -f test/injector-examples/cpu.yaml
```

## 카디널리티 분석

`injector_active`는 target별 단일 시계열이다. victim 단위 메트릭 3종(score, baseline, impact)은 `MAX_VICTIMS`(기본 20)로 cap되어 한 cycle의 series 총수는 최대 `1 + 20 * 3` = 61이다. Job이 끝나면 시계열 자체가 사라져 누적되지 않는다.

## 비목표

- prod cluster 자동 실행은 비목표이며 binary 단의 cluster label gate로 차단된다. dev cluster의 schedule 기반 자동 실행은 LoadScenario controller가 맡는다([docs/injector/auto-scenarios.md](../../docs/injector/auto-scenarios.md))
- 합성 부하는 실제 운영 워크로드의 latency 영향(트래픽 패턴, gRPC, HTTP2 등)을 정확히 모사하지 않는다. 부하는 `stress`의 cpu와 memory, iperf3, CUDA busy loop의 단순 신호다
