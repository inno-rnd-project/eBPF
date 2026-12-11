# LoadScenario 자동 부하 시나리오 운영 가이드

LoadScenario CRD와 reconciler 기반 자동 부하 시나리오의 운영 가이드다(#102). dev cluster에서 schedule에 따라 cpu, memory, network, gpu 부하를 자동으로 인가하고, `spec.spikeAlertAssertion`을 켜면 z-score spike alert의 발화 여부를 관측해 기록한다. prod cluster 자동 부하 인가는 비목표이며 cluster label gate와 overlay 구조 양쪽에서 차단한다.

## 적용 대상과 비목표

- 적용 대상은 dev cluster의 `environment=dev` 라벨 노드. 운영자가 매일 자정 또는 임의 schedule로 합성 부하를 트리거 해 #89의 z-score spike alert와 #66의 dominant cause 분석 회귀 가드를 자동화하는 흐름.
- 비목표는 prod cluster 자동 부하 (controller 자체가 dev overlay 한정 배포), 실시간 부하 조정 (dynamic intensity tuning은 별도 follow-up), multi controller HA replicas (leader election으로 단일 active만 허용), LoadScenario dependency graph (다른 LoadScenario 완료 후 trigger), admission webhook 기반 차단 (cluster label gate만으로 충분하다는 판단).

## CRD spec 필드

| 필드 | 타입 | 기본 | 설명 |
|---|---|---|---|
| `spec.schedule` | string | 필수 | cron 5필드(`0 0 * * *`는 매일 자정) 또는 descriptor(`@every 1m`, `@daily`). `spec.scoreTrigger`를 설정하면 score 평가 주기로 쓰인다 |
| `spec.kind` | enum | 필수 | `cpu`, `memory`, `network`, `gpu` 중 하나 |
| `spec.duration` | metav1.Duration | 필수 | 1회 부하 인가 시간 (`30s`, `5m`, max `30m`) |
| `spec.intensity` | string | 필수 | kind별 단위(cpu: `500m`, memory: `512Mi`, network: `100M`, gpu: 목표 점유율 percent `80`) |
| `spec.targetRef.namespace` | string | 필수 | 부하 대상 Pod namespace |
| `spec.targetRef.name` | string | 필수 | 부하 대상 Pod 이름 |
| `spec.concurrencyPolicy` | enum | `Forbid` | `Allow`, `Forbid`, `Replace` 중 하나 |
| `spec.spikeAlertAssertion` | bool | `false` | 부하 종료 후 spike alert 발화 관측 기록 활성화 (기록 전용, run 판정에 무관) |
| `spec.scoreTrigger` | object | 없음 | 설정하면 correlation 간섭 score가 임계 이상일 때만 run을 트리거한다. 동작은 [internal/injector/README.md](../../internal/injector/README.md)의 "score 기반 자동 트리거" 절을 따른다 |
| `spec.scoreTrigger.victimRef` | object | 필수 | 간섭을 받는 victim pod의 `namespace`와 `name` |
| `spec.scoreTrigger.suspectRef` | object | `spec.targetRef` | 간섭을 일으키는 suspect pod의 `namespace`와 `name` |
| `spec.scoreTrigger.dimension` | enum | 전체 차원 | `cpu`, `memory`, `network`, `gpu` 중 하나. 생략하면 전체 차원 중 최대 score를 본다 |
| `spec.scoreTrigger.scoreThreshold` | string | 필수 | 트리거 임계 score. 0~1 사이 실수를 문자열로 적는다(예: `"0.7"`) |
| `spec.scoreTrigger.minInterval` | metav1.Duration | `10m` | score 트리거 run 사이의 최소 간격 |
| `spec.maxFailures` | int | `3` | 연속 실패 임계(최소 1). `status.consecutiveFailures`가 이 값에 도달하면 다음 run을 트리거하지 않는다 |
| `spec.suspend` | bool | `false` | 운영자가 `true`로 두면 다음 run을 트리거하지 않는다. controller는 이 필드를 바꾸지 않고, 연속 실패로 인한 정지는 `Suspended` condition으로만 표현한다 |

## status 필드

| 필드 | 의미 |
|---|---|
| `status.runState` | reconciler 상태. `Idle`, `Running`, `AwaitingSpikeAlert` 중 하나이며 비어 있으면 `Idle`로 본다 |
| `status.runStartTime` | 진행 중인 run의 시작 시각. `AwaitingSpikeAlert` 상태에서는 polling 시작 시각 |
| `status.lastScheduleTime` | controller가 마지막으로 run을 트리거한 시각. 시작에 실패했거나 `Forbid` lock 충돌로 건너뛴 시도의 시각도 기록한다 |
| `status.lastSuccessfulRunTime` | 마지막 정상 종료 run의 시각 |
| `status.lastScoreTriggerTime` | `spec.scoreTrigger`로 run이 마지막으로 시작된 시각. `minInterval` 판정의 기준이다 |
| `status.lastObservedSpikeAlerts` | 마지막 run 종료 뒤 firing으로 관측된 spike alert의 alertname 목록 |
| `status.consecutiveFailures` | 마지막 successful run 이후 연속 실패 횟수 |
| `status.conditions` | `Ready`, `Scheduled`, `SpikeAlertObserved`, `Suspended`, `ScoreTriggered` 5종 condition |

## concurrencyPolicy 운영적 의미

- `Forbid`는 진행 중 injection의 lock이 해제될 때까지 다음 run을 skip한다. 가장 안전한 기본값. lock 충돌은 `Scheduled` condition의 `ForbidLockHeld` reason으로 status에 기록된다.
- `Replace`는 진행 중 injection의 lock을 강제 해제한 뒤 새 run을 트리거한다. 같은 target의 이전 부하가 진행 중이라도 즉시 새 부하로 전환. 운영 의도가 명확할 때만 사용.
- `Allow`는 다른 target의 진행 중 injection과 병행 가능하지만 동일 target의 동시 Allow는 AcquireLock 자체가 차단한다. 다수 LoadScenario가 서로 다른 target에 동시에 부하를 걸 때 유용.

## spikeAlertAssertion 발화 관측 기록 흐름

`spec.spikeAlertAssertion = true`이면 controller가 부하 종료 후 5분 polling window 동안 prometheus의 ALERTS 시리즈를 30초 간격으로 query한다. 다음 4종 alert 중 1종이라도 `firing` 상태면 hit로 기록된다.

- `GPUUtilSpikeDetected`
- `NetworkDropSpikeDetected`
- `CPUThrottleSpikeDetected`
- `MemoryPressureSpikeDetected`

hit한 alertname 목록은 `status.lastObservedSpikeAlerts`에 기록되고 `condition.SpikeAlertObserved`가 `True`로 전환된다. window 만료까지 hit가 없으면 `condition.SpikeAlertObserved = False`로 기록된다.

이 흐름은 발화 관측을 기록할 뿐 검증 게이트가 아니다(#462). alert가 발화하지 않아도 run은 성공으로 집계되고(`LastSuccessfulRunTime` 갱신, `consecutiveFailures` 초기화), 결과는 condition과 `lastObservedSpikeAlerts`로만 확인한다. 관측은 target 필터 없이 클러스터 전역 `ALERTS`를 매칭하고 lease가 polling 전에 해제되므로, 기록된 hit가 이번 run의 부하 때문이라는 인과는 보장하지 않는다. polling 시작 시 `lastObservedSpikeAlerts`는 비워져 직전 run의 hit가 남지 않는다.

## prod cluster 차단 메커니즘

prod cluster 자동 부하 인가를 차단하기 위해 2 layer 가드가 적용된다.

- Layer 1 (코드): controller가 reconcile을 호출할 때마다 `safety.CheckClusterLabel`로 `INJECTOR_ALLOW_CLUSTER_LABEL`(기본 `environment=dev`) 라벨이 붙은 Node가 있는지 확인한다. 없으면 `Ready` condition을 `False`(reason `ClusterLabelGate`)로 기록하고 run을 시작하지 않으며 5분 뒤 다시 확인한다
- Layer 2 (배포): injector overlay 자체가 dev only (`deploy/injector/overlays/dev/`만 존재, prod 부재). prod cluster에 운영자가 의도적으로 적용할 수 없는 구조.

## 허용 namespace 추가와 RBAC 검사

controller가 손대는 namespace는 역할이 둘로 나뉘고 허용 목록도 따로 둔다.

| 역할 | env | 기본값 | 필요한 pods 권한 |
|---|---|---|---|
| 생성 namespace (LoadScenario CR을 두는 곳. 부하 pod와 lock ConfigMap이 생긴다) | `INJECTOR_ALLOWED_SPAWN_NAMESPACES` | `ebpf-stress` | create, delete, get, list, watch |
| 대상 namespace (`spec.targetRef.namespace`. 부하를 받을 pod가 있는 곳) | `INJECTOR_ALLOWED_TARGET_NAMESPACES` | `ebpf-project` (dev overlay는 `ebpf-project,correlation-stress,default`) | get |

목록 밖의 namespace는 게이트가 거부하고 `loadscenario_namespace_denied_total{scope}`(`spawn` 또는 `target`)와 CR의 `Ready` condition(`False`, reason `NamespaceDenied`)으로 알린다. `INJECTOR_ALLOWED_SPAWN_NAMESPACES`를 비우면 대상 목록이 생성 목록으로도 쓰여 두 목록을 나누기 전과 같이 동작하지만, 그러려면 대상 namespace마다 pods create와 delete를 줘야 하므로 배포 매니페스트는 항상 둘을 나눠 둔다.

### 왜 나누는가

pod 생성 권한의 범위는 그 namespace에 적용된 정책과 그 안에 있는 리소스가 결정한다. `ebpf-project`는 agent 2종이 호스트 수준 접근을 쓰므로 Pod Security Admission의 enforce가 privileged이고, image pull secret과 다른 컴포넌트의 설정 ConfigMap이 함께 있다. 여기에 pod 생성 권한을 두면 controller ServiceAccount의 권한 범위가 부하 인가에 필요한 것보다 넓어진다. 그래서 생성 권한은 다음 조건을 갖춘 전용 namespace `ebpf-stress`에만 준다.

- PSA enforce baseline (privileged, hostPath, host namespace 거부)
- secret 없음. pull secret을 이 namespace에 복제하지 않는다. 부하 pod는 공개 이미지만 쓴다
- ResourceQuota로 pod 수와 cpu, memory, gpu 총량 제한
- NetworkPolicy로 namespace 내부와 DNS만 통신

`ebpf-project`에 남는 controller 권한은 pods get, leader election lease, event뿐이다. 이 격리는 `test/security/injector-isolation/verify.sh`로 확인한다.

### LoadScenario를 두는 위치

LoadScenario CR은 생성 namespace(`ebpf-stress`)에 만든다. 부하 pod가 CR의 namespace에 생기기 때문이다. 대상 pod는 다른 namespace에 있어도 된다.

```yaml
metadata:
  name: example
  namespace: ebpf-stress        # 생성 namespace
spec:
  targetRef:
    namespace: correlation-stress   # 대상 namespace
    name: victim
```

`ebpf-project`에 만든 CR은 `NamespaceDenied`(message가 `spawn:`으로 시작)로 멈춘다. 옮기려면 `metadata.namespace`만 `ebpf-stress`로 바꿔 다시 적용하고 옛 CR을 지운다.

부하 pod는 controller와 namespace가 달라 ownerReference로 묶이지 않는다. controller가 사라졌을 때의 회수는 pod의 `activeDeadlineSeconds`(duration + 120초)와 controller 기동 시의 orphan sweep이 맡는다.

### 대상 namespace 추가

- 그 namespace에 pods get 전용 Role과 RoleBinding 추가. dev의 `default`는 `deploy/injector/overlays/dev/role-default.yaml`, `correlation-stress`는 `test/correlation-stress/injector-target-role.yaml`이 예시다
- `INJECTOR_ALLOWED_TARGET_NAMESPACES`에 namespace 추가 후 controller 재배포. one-shot Job도 쓰면 ConfigMap `workload-injector`의 같은 키도 맞춘다

### 생성 namespace 추가

기본 `ebpf-stress` 하나로 충분하고 늘릴 일은 드물다. 늘린다면 위 네 조건(PSA baseline 이상, secret 없음, quota, NetworkPolicy)을 갖춘 namespace를 새로 만들고 `deploy/injector/base/stress-*.yaml` 묶음을 그 이름으로 복제한 뒤 `INJECTOR_ALLOWED_SPAWN_NAMESPACES`에 추가한다. network 부하를 쓰려면 headless Service `workload-injector`(`deploy/injector/base/service.yaml`)도 같은 namespace에 있어야 한다. secret이나 특권 워크로드가 있는 기존 namespace를 생성 namespace로 지정하지 않는다.

### RBAC 검사

env만 고치고 Role을 빠뜨리면 게이트는 통과하고 pod 생성이나 대상 조회 시점에야 forbidden으로 실패한다. controller는 이 불일치를 run 전에 드러내려고, 자기 ServiceAccount의 `pods` 권한을 SelfSubjectAccessReview로 기동 시와 10분마다 확인한다. 생성 namespace는 create, delete, get, list를, 대상 전용 namespace는 get만 검사한다. 대상 전용 namespace에 create와 delete가 없는 것은 의도한 상태라 검사하지 않는다.

| 신호 | 의미 |
|---|---|
| `loadscenario_namespace_rbac_allowed{allowed_namespace, verb}` | 최근 검사 결과. 1은 허용, 0은 거부. review 호출이 실패하면 직전 값을 유지 |
| `loadscenario_namespace_rbac_check_total{result}` | review 결과 누계. `result`는 `allowed`, `denied`, `error` |
| 로그 `controller: rbac check ...` | 기동 시 요약 한 줄과, namespace 상태가 바뀔 때마다 한 줄 |

검사는 진단용이다. 거부나 review 실패가 기동, reconcile, readiness를 막지 않으며 LoadScenario status도 바꾸지 않는다. 존재하지 않는 namespace는 Role 누락과 똑같이 거부로 나온다. leader 선출과 무관하게 모든 replica가 검사한다.

## CRD 첫 배포 절차

```sh
# 1. CRD 적용 (controller 가 아직 없어도 CRD 자체는 등록 가능)
kubectl apply -f deploy/injector/base/injector.netobs.io_loadscenarios.yaml

# 2. controller deployment 와 RBAC 와 PodMonitor 적용
make deploy-injector-dev

# 3. controller pod ready 확인
kubectl rollout status -n ebpf-project deployment/workload-injector-controller

# 4. LoadScenario CR 적용 (사용자 정의)
kubectl apply -f my-loadscenario.yaml
```

## 샘플 LoadScenario CR

매분 1회 `correlation-stress/victim` Pod에 30초 CPU 부하 인가와 spike alert 발화 관측 기록. spikeAlertAssertion이 켜져 있으면 부하 종료 뒤 polling window(최대 약 5분 30초) 동안 다음 run이 시작되지 않으므로 실제 주기는 1분보다 길다:

```yaml
apiVersion: injector.netobs.io/v1alpha1
kind: LoadScenario
metadata:
  name: dev-cpu-smoke
  namespace: ebpf-stress
spec:
  schedule: "@every 1m"
  kind: cpu
  duration: 30s
  intensity: 500m
  targetRef:
    namespace: correlation-stress
    name: victim
  concurrencyPolicy: Forbid
  spikeAlertAssertion: true
  maxFailures: 3
```

## examples 디렉터리 활용

위 inline 샘플은 빠른 참조용이고, `kubectl apply`로 바로 쓸 수 있는 base manifest는 `deploy/injector/examples/`에 따로 정리되어 있다(#118). 운영자가 새 LoadScenario CR을 작성할 때 이 디렉터리의 yaml을 복사해 `targetRef`와 `schedule`만 운영 환경에 맞게 고치면 바로 적용할 수 있다.

### 추천 base 매트릭스

| 시나리오 | 추천 base yaml |
|---|---|
| CPU 부하 (cgroup throttling 자극) | `cpu-stress-scenario.yaml` |
| memory 압박 (OOM 인접 신호) | `memory-pressure-scenario.yaml` |
| GPU 부하 (RTX 3090 단일 GPU) | `gpu-load-scenario.yaml` |
| network 트래픽 (iperf3 multi-stream) | `network-load-scenario.yaml` |
| 동일 target 단일 lock 시나리오 | `concurrency-allow-scenario.yaml` |
| 기존 run 보유 시 skip 의도 | `concurrency-forbid-scenario.yaml` |
| 기존 lease 해제 후 신규 trigger | `concurrency-replace-scenario.yaml` |
| 부하 종료 후 z-score spike alert 발화 관측 기록 | `spike-assertion-scenario.yaml` |
| correlation 간섭 score 기반 자동 트리거 | `score-trigger-scenario.yaml` |

### 운영자 워크플로우

- `deploy/injector/examples/`의 추천 base yaml을 운영 환경의 임시 디렉터리로 복사
- `targetRef.namespace`와 `targetRef.name`을 실제 부하 인가 대상 Pod로 정정
- `schedule`의 cron 표현식을 운영 의도에 맞춰 조정 (`@every 1m` 같은 짧은 schedule은 dev cluster 검증 한정)
- `intensity`의 안전 상한(cpu 4000m, memory 2Gi, network 1000M, gpu 점유율 100)을 넘지 않게 정정
- `kubectl apply -f <정정한-yaml>` 적용 후 `kubectl get loadscenario -n <namespace>`로 controller reconcile 진입 확인
- `status.lastScheduleTime`과 `status.lastSuccessfulRunTime` 갱신으로 정상 동작 확인

## 문제 해결

### LoadScenarioReconcilerStalled

`time() - max(loadscenario_reconcile_timestamp_seconds) > 300`이 1분 지속되면 발화한다(critical). 시리즈가 없거나 값이 0이면 발화하지 않는다. 이 시각은 reconcile이 실행될 때만 갱신되고, Idle 상태의 CR은 다음 schedule 시각까지 requeue해 기다린다. 그래서 schedule 간격이 5분보다 긴 CR만 있으면 정상 상태에서도 발화할 수 있다. 먼저 CR의 schedule과 `status.lastScheduleTime`이 기대와 맞는지 확인하고, 맞는데도 갱신이 멈췄다면 controller 자체를 확인한다.

- controller pod 상태 확인: `kubectl get pod -n ebpf-project -l app.kubernetes.io/component=controller`
- leader election lease 확인: `kubectl get lease -n ebpf-project loadscenario.injector.netobs.io`의 holder가 controller pod의 hostname과 같은지 본다
- 직전 crash log 확인: `kubectl logs -n ebpf-project deployment/workload-injector-controller --previous`

### lock conflict (`condition.Scheduled = False` with `ForbidLockHeld` reason)

`concurrencyPolicy = Forbid`인 LoadScenario가 run을 트리거하려 할 때 같은 target의 lock을 다른 injection이 잡고 있는 상태다. lock은 `LOCK_NAMESPACE`(배포값 `ebpf-stress`)의 ConfigMap `workload-injector-lock-<targetNamespace>-<targetPod>`이며, `injector.lease/expires` annotation으로 만료 시각을 확인한다. lease는 run이 끝날 때 해제되고, 해제되지 않아도 TTL(duration의 2배)이 지나면 다음 획득 시도가 넘겨받는다.

### spike alert 미발화 (`condition.SpikeAlertObserved = False`)

부하가 z-score spike alert 임계(#89의 stddev 기반)를 넘기지 못한 상태다. 기록 전용 계약이라 이 경우에도 run은 성공으로 집계된다. 가능성은 다음과 같다.

- `spec.intensity`가 baseline 변동보다 작음. intensity를 더 높여 재시도 (단 safety.CheckIntensity 상한 내)
- `spec.duration`이 너무 짧아 (예: 30초 미만) baseline 갱신 전 부하 종료. duration을 1분 이상으로 조정
- z-score baseline의 stddev가 이미 큰 환경 (이미 다른 합성 부하가 상주 중). 다른 부하 정리 후 재시도

### LoadScenarioConsecutiveFailures

LoadScenario의 마지막 run 결과가 error인 상태(`loadscenario_last_run_status{result="error"} == 1`)가 1시간 지속되면 발화한다(warning).

`status.consecutiveFailures`가 `spec.maxFailures`에 도달하면 controller가 spec을 바꾸지 않고 `Suspended` condition(reason `MaxFailuresExceeded`)으로 정지를 표현해 다음 run 트리거가 멈춘다. 재개하려면 원인을 해소한 뒤 `status.consecutiveFailures`를 0으로 초기화하거나(`kubectl patch loadscenario/<name> -n ebpf-stress --subresource=status --type=merge -p '{"status":{"consecutiveFailures":0}}'`) CR을 다시 생성한다.

### LoadScenarioNamespaceRBACMissing

허용 namespace에 controller ServiceAccount의 `pods` 권한이 15분째 없으면 발화한다(warning). 생성 namespace는 create, delete, get, list 중 하나라도, 대상 전용 namespace는 get이 없을 때다. 이 namespace에서 생성하거나 대상으로 삼는 run은 forbidden으로 실패한다.

- 빠진 권한 확인: `loadscenario_namespace_rbac_allowed == 0`의 `allowed_namespace`와 `verb` 라벨, 또는 `kubectl logs -n ebpf-project deployment/workload-injector-controller | grep 'rbac check'`
- 직접 확인: `kubectl auth can-i <verb> pods -n <namespace> --as=system:serviceaccount:ebpf-project:workload-injector`
- namespace를 쓸 계획이면 위 "허용 namespace 추가와 RBAC 검사" 절차대로 Role과 RoleBinding 추가. 재시작 없이 다음 검사(최대 10분)에서 해소된다
- 쓸 계획이 없거나 오타면 `INJECTOR_ALLOWED_TARGET_NAMESPACES`(생성 namespace면 `INJECTOR_ALLOWED_SPAWN_NAMESPACES`)에서 제거. dev overlay는 `correlation-stress`를 대상 목록에 넣으므로 `test/correlation-stress/` harness를 적용하지 않은 cluster에서는 이 alert가 발화한다. 그 cluster는 overlay의 두 patch에서 `correlation-stress`를 뺀다
- `loadscenario_namespace_rbac_check_total{result="error"}`만 늘면 권한 문제가 아니라 review 호출 실패다. API server 도달성과 controller 로그의 `review failed` 줄을 확인한다
