# loadscenario e2e 검증 시나리오

LoadScenario CRD와 controller가 dev cluster에서 정상 동작하는지, `deploy/injector/examples/`의 manifest가 CRD validation을 통과하는지 회귀 가드한다(#102, #118). dev cluster 전용이며 prod에서는 실행하지 않는다.

## 사전 조건

- dev overlay가 지정한 controller image(`ghcr.io/inno-rnd-project/workload-injector:<VERSION>`)를 dev cluster가 받을 수 있는 상태
- `make deploy-injector-dev` 적용 으로 CRD `loadscenarios.injector.netobs.io` 와 `workload-injector-controller` Deployment 와 PodMonitor 가 cluster 에 반영 된 상태
- `correlation-stress/victim` Pod 가 dev cluster 에 상주 중. 본 가드 가 target 으로 사용
- dev cluster 의 어느 Node 라도 `environment=dev` 라벨 보유 (controller 의 cluster label gate 통과 조건)

## 시나리오 개요

- 1차 가드: CRD `loadscenarios.injector.netobs.io` 등록 확인
- 2차 가드: `workload-injector-controller` Deployment Ready 확인 (`kubectl rollout status` timeout 5 분)
- 3차 가드: 짧은 schedule (`@every 1m`) 의 LoadScenario CR 적용 후 `status.lastScheduleTime` 갱신 까지 polling 대기 (timeout 5 분)
- 4차 가드: `status.lastSuccessfulRunTime` 갱신 확인 (duration `30s` + warmup, timeout 5 분)
- 5차 가드: skip. 스크립트의 LoadScenario는 `spec.spikeAlertAssertion=false`라 spike alert 발화 관측을 하지 않고 `[skip]` 줄만 출력한다. polling window(5분)가 스크립트의 status polling timeout과 맞지 않기 때문이다
- 6차 가드: `deploy/injector/examples/`의 yaml 전부를 `kubectl apply --dry-run=server`로 CRD validation 확인(#118)

## 실행

```sh
./verify.sh
```

종료할 때 `trap cleanup`이 LoadScenario CR을 삭제하고, 부하 pod는 CR의 finalizer가 정리한다. 스크립트는 삭제 완료를 기다리지 않는다(`--wait=false`).

## 종료 코드

- 0: 1~4차와 6차 가드 통과
- 1: CRD 미등록, controller Deployment ready 실패, target Pod 부재, 5분 polling 안에 status 갱신 실패, examples 디렉토리나 yaml 부재, examples의 CRD validation 실패

## 환경 변수

| 변수 | 기본값 | 설명 |
|---|---|---|
| `LS_NAMESPACE` | `ebpf-stress` | LoadScenario CR 생성 namespace (부하 pod도 여기에 생긴다) |
| `LS_CONTROLLER_NAMESPACE` | `ebpf-project` | controller Deployment namespace |
| `LS_TARGET_NAMESPACE` | `correlation-stress` | 부하 대상 Pod namespace |
| `LS_TARGET_POD` | `victim` | 부하 대상 Pod 이름 |
| `LS_NAME` | `verify-cpu-smoke` | LoadScenario CR 이름 |
| `LS_ROLLOUT_TIMEOUT` | `300s` | controller Deployment rollout timeout |
| `LS_TIMEOUT` | `300` | status polling timeout (초) |
| `LS_POLL_INTERVAL` | `15` | status polling 간격 (초) |

## 실패 시 진단

- `[fatal] CRD ... 가 cluster 에 등록 되어 있지 않다` 로 떨어지면 `make deploy-injector-dev` 적용 여부 점검
- `[fatal] controller Deployment rollout 이 ... ready 가 되지 않았다` 로 떨어지면 controller pod 상태 (`kubectl get pod -n ebpf-project -l app.kubernetes.io/component=controller`) 와 image pull / startup log 점검
- `[fatal] target Pod ... 가 부재` 로 떨어지면 `correlation-stress` workload (`test/correlation-stress/`) 적용 여부 점검
- `[fail] ... status.lastScheduleTime 이 갱신 되지 않았다` 로 떨어지면 controller log (`kubectl logs -n ebpf-project deployment/workload-injector-controller`) 의 reconcile error 확인. cluster label gate (`environment=dev` Node 부재), schedule parse error, lock conflict 가능성
- `[fail] ... status.lastSuccessfulRunTime 이 갱신 되지 않았다` 로 떨어지면 safety gate (CheckDuration / CheckIntensity / AcquireLock) 또는 loadgen의 stress Pod 생성 실패 가능성. controller log와 stress Pod(`kubectl get pod -n ebpf-stress -l loadscenario.name=verify-cpu-smoke`) 상태 점검
- `[fail] <파일> server-side validation 실패`로 떨어지면 함께 출력되는 에러 상세를 보고 해당 `deploy/injector/examples/` yaml이 CRD spec과 맞는지, yaml의 namespace(`ebpf-stress`)가 cluster에 있는지 점검

## GPU 부하 워크로드 정책

본 가드 는 `cpu` kind 만 사용 (target `correlation-stress/victim` 이 GPU 미부착). gpu kind 의 자동 부하 검증 은 별도 시나리오 로 분리 가능 하며 본 가드 의 hard 조건 에서 제외. cpu/memory/network kind 의 stress Pod 는 LoadScenario 삭제 시 finalizer 가 가비지 수거 한다.
