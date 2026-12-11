# protocol-coverage e2e 검증 시나리오

IPv6와 UDP 추적(#103)의 probe가 dev cluster에서 정상 attach되고 기존 IPv4 수집이 깨지지 않았는지 회귀 가드한다. dev cluster 전용이며 prod에서는 실행하지 않는다. 기능 설명은 [IPv6와 UDP 트래픽 추적 운영 가이드](../../../docs/netobs/protocol-coverage.md)에 있다.

## 사전 조건

- netobs-agent image (`netobs-agent:<VERSION>`)가 dev cluster에 push/load되어 있는 상태
- `make deploy-netobs-dev` 적용으로 daemonset이 `Running` 상태
- dev cluster의 자연 IPv4 TCP 트래픽 활성 (Prometheus scrape, kube-apiserver 등)
- (선택) IPv6 트래픽 합성 부하 활성 시 ip_version=6 시리즈 자연 emit

## 시나리오 개요

- 1차 가드: 신규 6 kprobe (`tcp_v6_rcv`, `tcp_v6_do_rcv`, `udp_sendmsg`, `udp_recvmsg`, `udpv6_sendmsg`, `udpv6_recvmsg`)의 `netobs_bpf_program_loaded == 1` 확인 (timeout 5분)
- 2차 가드: 기존 IPv4 TCP 회귀 차단. `count(netobs_pod_bytes_total) >= 1` 확인 (BPF struct 확장 후 누적 흐름 유지)
- 3차 가드 (warn only): `ip_version` 라벨이 붙은 `netobs_flow_bytes_total` 시리즈 존재. flow_bytes는 `NETOBS_FLOW_ALLOW_NAMESPACES`에 있는 namespace만 emit한다. 기본 매니페스트는 `ebpf-project,ebpf-stress,correlation-stress,default`를 설정하므로, 이 namespace들에 트래픽이 없거나 env를 비웠을 때는 시리즈가 없다
- 4차 가드 (skip 허용): `netobs_send_path_full_latency_seconds` 시리즈 emit 확인(#121). 통과하면 `netobs_send_path_segment_count_total` 합계를 함께 출력한다. 최대 120초 기다리고, sample이 없으면 실패로 처리하지 않고 건너뛴다

## 실행

```sh
./verify.sh
```

## 종료 코드

- 0: 1-2차 가드 통과 (3차 가드의 warn과 4차 가드의 skip은 종료 코드에 영향 없음)
- 1: 6 kprobe 중 하나라도 attach 실패, 또는 기존 IPv4 TCP 회귀 (pod_bytes 시리즈 0)

## 환경 변수

| 변수 | 기본값 | 설명 |
|---|---|---|
| `NETOBS_NAMESPACE` | `ebpf-project` | netobs-agent가 위치한 namespace |
| `PROM_NAMESPACE` | `monitoring` | prometheus service 위치 namespace |
| `PROM_SVC` | `kube-prometheus-stack-prometheus` | prometheus service 이름 |
| `PROM_PORT` | `9090` | prometheus service port |
| `PROTO_TIMEOUT` | `300` | attach 확인 polling timeout (초) |
| `PROTO_POLL_INTERVAL` | `15` | polling 간격 (초) |

## 실패 시 진단

- `[wait] <symbol> attach 미확인 (loaded=0 또는 scrape 미완)`이 반복되면 다음 점검
  - kernel 심볼 존재 확인: `kubectl debug node/<name> --image=alpine:3.18 -ti -- chroot /host grep -E ' <symbol>$' /proc/kallsyms`
  - netobs-agent log의 `attached kprobe/<symbol>` 메시지 확인 (`kubectl logs -n ebpf-project -l app.kubernetes.io/name=netobs-agent`)
  - netobs의 최소 kernel은 5.8이다. 그보다 낮은 노드는 지원하지 않는다([기능별 최소 커널 매트릭스](../../../docs/deploy/kernel-matrix.md))
- `[fail] IPv4 TCP 회귀: netobs_pod_bytes_total 시리즈 0`으로 떨어지면 BPF struct 확장 후 누적 흐름이 깨진 상태. `go test -run TestFlowKeySize ./internal/netobs/ebpf/`로 size 회귀 가드 통과 여부 확인 후 image 재배포
- `[warn] netobs_flow_bytes_total 시리즈 0`은 `NETOBS_FLOW_ALLOW_NAMESPACES`가 비어 있거나 allow-list namespace에 트래픽이 없을 때 나온다. 스크립트의 경고 문구는 "dev overlay 기본 동작"이라고 하지만, 기본 매니페스트는 이 env를 설정한다. DaemonSet의 env 값과 대상 namespace의 트래픽을 확인한다

## 합성 IPv6/UDP 트래픽 정책

본 가드는 추가 합성 트래픽 Pod를 spawn하지 않는다. dev cluster의 자연 IPv4 트래픽만으로 회귀 차단을 확인한다. IPv6/UDP 트래픽 시각화 검증이 필요한 경우 별도 시나리오로 `socat` 또는 `iperf3 -V` listener/client Pod를 적용하되 검증 직후 즉시 `kubectl delete`로 정리 (`test/perf/*` 정리 정책 동일 적용).
