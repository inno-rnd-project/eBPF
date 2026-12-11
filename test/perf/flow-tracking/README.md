# flow tracking e2e 검증 시나리오

pod 간 정상 flow 5-tuple RX/TX 추적(#85)이 dev cluster에서 정상 emit되는지 회귀 가드한다. dev cluster 전용이며 prod에서는 실행하지 않는다. 기능 설명은 [flow 추적 문서](../../../docs/netobs/flow-tracking.md)에 있다.

## 사전 조건

- dev cluster의 `netobs-agent` DaemonSet이 flow 추적(#85)이 들어간 image로 배포되어 있음
- `netobs-agent`의 `NETOBS_FLOW_ALLOW_NAMESPACES` env에 `observability-test`가 들어 있음. 기본 매니페스트의 값(`ebpf-project,ebpf-stress,correlation-stress,default`)에는 없으므로 추가해야 한다
- `kube-prometheus-stack-prometheus` Service가 monitoring namespace에 ready
- `observability-test` namespace에 `app=client` 라벨의 `client` pod와 `server` Service가 있고 서로 트래픽을 주고받는 중. 이 namespace와 워크로드는 저장소에 매니페스트가 없으므로 미리 준비한다

## 시나리오 개요

`observability-test` namespace의 client → server 트래픽을 활용한다. 별도 워크로드는 띄우지 않는다. 다만 검증하는 동안 flow가 끊기지 않도록 스크립트가 `client` pod에서 `server.observability-test`로 1초마다 `curl` 요청을 보내고, 끝나면 멈춘다. `client` pod를 찾지 못하면 경고만 내고 이 트래픽 없이 진행한다.

- 1차 가드: `count(netobs_flow_bytes_total{src_namespace="observability-test"}) >= 2` (egress + ingress 최소 2 entry)
- 2차 가드: `sum(netobs_flow_bytes_total{src_namespace="observability-test",src_workload="client"}) > 0` (client workload의 누적 bytes 양수. Deployment hash가 변동하는 `src_pod` 대신 안정적인 `src_workload` 라벨을 사용)

## 실행

```sh
./verify.sh
```

스크립트는 최대 300초(15초 간격 polling) 안에 두 가드를 동시에 통과하는지 확인한다.

## 종료 코드

- 0: 검증 통과
- 1: 검증 실패 (timeout, prometheus 미접근, opt-in 비활성 등)

## 환경 변수

| 변수 | 기본값 | 설명 |
|---|---|---|
| `FLOW_NAMESPACE` | `ebpf-project` | netobs-agent DaemonSet의 namespace |
| `FLOW_ALLOW_NAMESPACE` | `observability-test` | 회귀 가드의 src_namespace 라벨 값 |
| `FLOW_TIMEOUT` | `300` | 통과 대기 timeout 초 |
| `FLOW_POLL_INTERVAL` | `15` | prometheus polling 주기 초 |
| `FLOW_PROM_NAMESPACE` | `monitoring` | prometheus Service namespace |
| `FLOW_PROM_SVC` | `kube-prometheus-stack-prometheus` | prometheus Service 이름 |
| `FLOW_PROM_PORT` | `9090` | prometheus Service port |
| `FLOW_PROM_IP` | (자동 lookup) | prometheus ClusterIP override |
| `FLOW_CLIENT_POD` | (`app=client` 라벨로 자동 탐색) | background 트래픽을 보낼 client pod 이름 |
| `FLOW_SERVER_HOST` | `server.<FLOW_ALLOW_NAMESPACE>` | background 트래픽의 목적지 host |

## 실패 시 진단

`[fail] timed out` 으로 떨어지면 다음 순서로 점검한다.

- `netobs-agent`의 env에 `NETOBS_FLOW_ALLOW_NAMESPACES=observability-test` 가 포함되어 있는지
- `observability-test` namespace의 `client` Pod가 `Running` 상태인지
- `client` → `server` 사이의 TCP 트래픽이 실제로 발생하는지 (kubectl exec로 connection 상태 확인)
- `netobs_bpf_map_utilization_ratio{map="flow_bytes"}` 가 0보다 큰지 (BPF map에 entry가 누적되는지 확인)
- `netobs_flow_guard_rejected_total{guard="flow"}`가 증가하는지 (증가하면 emit budget `NETOBS_FLOW_MAX_ACTIVE`를 넘어 일부 flow가 emit되지 않은 것)
