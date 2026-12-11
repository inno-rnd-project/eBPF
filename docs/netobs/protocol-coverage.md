# netobs IPv6 와 UDP 트래픽 추적 운영 가이드

IPv6와 UDP 추적(#103)의 운영 가이드다. IPv4 TCP만 보이던 한계를 없애고 cluster의 DNS, QUIC, SRT 같은 UDP 워크로드와 IPv6 트래픽을 같은 메트릭, dashboard, API 체계로 추적한다.

## 적용 대상과 비목표

- 적용 대상은 dev, staging, prod 모든 cluster의 netobs-agent다. 최소 kernel은 5.8이며 기능별 하한은 [기능별 최소 커널 매트릭스](../deploy/kernel-matrix.md)를 따른다. 검증 환경은 gpu 노드 `6.8.0-60-generic`, 그 외 노드 `6.2.0-33-generic`이다. IPv6와 UDP probe는 모두 optional attach라 해당 심볼이 없는 kernel에서도 agent가 fail-close하지 않고 그 probe만 건너뛴다
- 비목표는 SCTP 추적, ICMP/ICMPv6 추적, IPv6 link-local `fe80::/10`·multicast `ff00::/8`·loopback `::1` 추적(BPF 필터로 제외), UDP unconnected RX의 5-tuple 소스 추적(`udp_recvmsg` 진입 시점에는 소스가 skb에만 있어 skb 파싱이 필요하다), UDP packet 단위 stateful tracking, IPv6·UDP 전용 drop reason 세분화다

## BPF probe 카탈로그

IPv6와 UDP용 kprobe는 6종이다(#103). UDP 수신 바이트는 `udp_recvmsg`와 `udpv6_recvmsg`의 kretprobe가 센다(#443). 이 둘의 `program` 라벨은 `udp_recvmsg_ret`, `udpv6_recvmsg_ret`이다.

| Symbol | 역할 | 시그니처 |
|---|---|---|
| `tcp_v6_rcv` | IPv6 TCP receive entry (L3 진입 시각 기록, event emit 없음) | `int(struct sk_buff*)` |
| `tcp_v6_do_rcv` | IPv6 TCP demux (sock 기반 event emit) | `int(struct sock*, struct sk_buff*)` |
| `udp_sendmsg` | IPv4 UDP TX (connected sk peer + unconnected msg_name) | `int(struct sock*, struct msghdr*, size_t)` |
| `udp_recvmsg` | IPv4 UDP RX (connected sk peer, unconnected는 볼륨만) | `int(struct sock*, struct msghdr*, size_t, ...)` |
| `udpv6_sendmsg` | IPv6 UDP TX (connected sk peer + unconnected msg_name) | `int(struct sock*, struct msghdr*, size_t)` |
| `udpv6_recvmsg` | IPv6 UDP RX (connected sk peer, unconnected는 볼륨만) | `int(struct sock*, struct msghdr*, size_t, ...)` |

기존 `tcp_v4_rcv`/`tcp_v4_do_rcv`/`tcp_rcv_established`/`tcp_recvmsg` 4 종은 family 무관 단일 함수 (`tcp_rcv_established`와 `tcp_recvmsg`) 와 IPv4 전용 함수 (`tcp_v4_rcv`/`tcp_v4_do_rcv`) 의 조합 으로 동작 한다. `emit_rcv_event` 가 family 분기 처리 라 IPv4/IPv6 양쪽 event 가 동일 hook 으로 capture 된다.

## ip_version 라벨 PromQL join 패턴

`netobs_flow_bytes_total`과 `netobs_drop_events_flow_total`에는 `ip_version` 라벨(값 `"4"` 또는 `"6"`)이 있다. `protocol` 라벨 값은 대문자 `TCP`, `UDP`와 `unknown`이다.

IPv4 와 IPv6 합산 (기존 PromQL 그대로):

```promql
sum by (src_namespace, src_pod) (rate(netobs_flow_bytes_total[5m]))
```

`sum by` 절에 `ip_version`이 없으므로 IPv4와 IPv6가 합산된다.

IPv4/IPv6 분리 (dashboard panel 200 패턴):

```promql
sum by (ip_version) (rate(netobs_flow_bytes_total{src_namespace="my-ns"}[5m]))
```

IPv6 만 (DNS over IPv6 모니터링 예):

```promql
sum by (src_namespace, src_pod) (rate(netobs_flow_bytes_total{ip_version="6",protocol="UDP"}[5m]))
```

## 비-routable IPv6 자동 필터

`inc_flow_bytes` 진입 시점에 다음 3 종 IPv6 prefix 가 자동 skip 된다 (BPF 단 zero-cost):

- link-local `fe80::/10` (`addr[0] == 0xfe && (addr[1] & 0xc0) == 0x80`)
- multicast `ff00::/8` (`addr[0] == 0xff`)
- loopback `::1` (`addr[0..14] == 0 && addr[15] == 0x01`)

이 필터는 CoreDNS link-local 트래픽과 IPv6 Router Advertisement 같은 cluster 자체 신호가 flow_bytes의 cardinality를 키우지 않게 한다. IPv4에는 같은 필터(`127.0.0.0/8`, `224.0.0.0/4`, `169.254.0.0/16`)가 없다.

## UDP 카디널리티 추정과 한계

UDP 볼륨(`netobs_pod_bytes_total`)은 connected와 unconnected를 가리지 않고 센다(#197). 5-tuple flow(`netobs_flow_bytes_total`)는 connected이면 sk peer(skc_daddr / skc_dport)로, unconnected TX이면 `msghdr->msg_name`(sendto 목적지)으로 emit한다. unconnected RX는 `udp_recvmsg` 진입 시점에 msg_name이 비어 있고 소스를 알려면 skb 파싱이 필요하므로 flow를 emit하지 않고 볼륨만 센다.

cardinality 추정은 다음과 같다.

- IPv4 TCP 기존 cardinality (활성 5-tuple) 의 약 1.5-2 배 증가 예상
- IPv6 트래픽 가 IPv4 의 약 0.3 배 (cluster internal 의 대다수 가 IPv4 라 dev/prod 모두 적용)
- UDP connected 는 보통 DNS resolver socket (한 Pod 당 1-2 개) 와 QUIC connection (server 당 수 십 개) 라 노드 당 100-300 entries 추가

BPF LRU map `flow_bytes`의 `max_entries`는 131072다. emit되는 series 수는 map 크기가 아니라 `FlowGuard`의 scrape당 emit budget(`NETOBS_FLOW_MAX_ACTIVE`, 기본 1024)이 제한한다. `flow_bytes`는 누적 map이라 `netobs_bpf_map_utilization_ratio{map="flow_bytes"}`가 1.0 근처인 것이 정상이며, 활성 flow가 evict되는 실제 피해는 `netobs_flow_counter_resets_total`과 `NetObsFlowCounterResets` alert로 확인한다. 자세한 내용은 [flow 추적 문서](flow-tracking.md)에 있다.

RX 정확도: #443부터 `udp_recvmsg`/`udpv6_recvmsg` kretprobe의 ret(실제 user로 복사된 byte)로 누적한다. 종전 entry size 인자는 user buffer 크기라 CoreDNS처럼 큰 버퍼(65535)로 작은 응답을 받는 워크로드에서 수백 배 과대 계상됐고, 이 결함이 제거됐다. TX는 datagram 전송이 all-or-nothing이라 entry size 누적을 유지한다(성공 시 ret와 동일).

## allow-list와 IP version

`NETOBS_FLOW_ALLOW_NAMESPACES` 환경 변수는 IP version과 무관하게 local pod의 namespace만 본다. netobs-agent는 자신의 트래픽을 따로 걸러내지 않으므로, agent pod의 namespace가 allow-list에 있으면 agent의 flow도 emit된다.

## kernel 호환성 요건

- 최소 kernel: 5.8 (event 전달이 BPF ringbuf라 `BPF_MAP_TYPE_RINGBUF` 도입 커널이 하한이다. 기능별 하한은 [기능별 최소 커널 매트릭스](../deploy/kernel-matrix.md)에 있다)
- 검증 cluster kernel: gpu 노드 `6.8.0-60-generic`, 그 외 `6.2.0-33-generic`
- 호환성 검사: 아래 명령으로 6개 심볼이 있는지 확인한다. 없는 심볼은 kprobe attach가 실패하고 `netobs_bpf_program_loaded{symbol="..."} == 0`으로 표시된다

```sh
kubectl debug node/<name> --image=alpine:3.18 -ti -- chroot /host \
  grep -E ' (tcp_v6_rcv|tcp_v6_do_rcv|udp_sendmsg|udp_recvmsg|udpv6_sendmsg|udpv6_recvmsg)$' /proc/kallsyms
```

## dashboard panel 가이드

`deploy/dashboards/netobs.json`에 다음 panel 2종이 있다.

- panel id 200: `Network flow bytes by ip_version (IPv4/IPv6 stacked, requires NETOBS_FLOW_ALLOW_NAMESPACES)`. `netobs_flow_bytes_total`의 5분 rate를 `ip_version`별로 합산한다. ip_version=4는 blue, ip_version=6은 red다. flow_bytes는 `NETOBS_FLOW_ALLOW_NAMESPACES`에 있는 namespace만 emit하므로 panel이 비어 있을 수 있다
- panel id 201: `Drop events by ip_version (5m rate)`. `netobs_drop_events_flow_total`의 5분 rate를 `ip_version`과 `drop_category`별로 합산한다

## 문제 해결

### `netobs_flow_bytes_total{ip_version="6"}` 시리즈 부재

다음 순서로 점검한다.

1. IPv6 flow를 쌓는 probe가 attach됐는지 확인한다. `netobs_bpf_program_loaded`의 `symbol` 라벨이 TCP 송신 `tcp_sendmsg_ret`, TCP 수신 `tcp_cleanup_rbuf`, UDP 송신 `udpv6_sendmsg`, UDP 수신 `udpv6_recvmsg_ret`인 시리즈 값이 모두 1이어야 한다. `udpv6_recvmsg_ret`은 0으로 미리 등록되지 않아 attach에 실패하면 시리즈 자체가 없다. 값이 0이거나 시리즈가 없으면 kernel에 해당 심볼이 있는지(`grep udpv6_recvmsg /proc/kallsyms`처럼 확인)와 attach 권한을 확인한다
2. `NETOBS_FLOW_ALLOW_NAMESPACES` 환경 변수 에 대상 namespace 설정. 비어 있으면 flow_bytes 자체 가 emit 안 됨 (cardinality 보호)
3. 실제 IPv6 트래픽 활성 여부 확인. `kubectl exec` 로 `ss -tn6` 또는 `ip -6 route` 로 cluster 의 IPv6 connectivity 검증
4. link-local/multicast/loopback 만 발생 했는지 확인. 이 3 종은 BPF 단 필터 로 자동 skip 되어 flow_bytes 에 등장 하지 않음

### `udp_sendmsg` attach 후 `protocol="UDP"` 시리즈 부재

`netobs_bpf_program_loaded{symbol="udp_sendmsg"} == 1`이지만 `netobs_flow_bytes_total{protocol="UDP"}`가 비어 있으면 다음을 확인한다. 라벨 값은 대문자 `UDP`다.

1. 대상 pod의 namespace가 `NETOBS_FLOW_ALLOW_NAMESPACES`에 있는지 확인한다
2. 수신만 하는 unconnected UDP 소켓인지 확인한다. unconnected RX는 flow를 emit하지 않고 `netobs_pod_bytes_total`에만 들어간다. connected 소켓과 unconnected `sendto` 송신은 flow로 emit된다
3. `netobs_flow_guard_rejected_total{guard="flow"}`가 증가하는지 확인한다. 증가하면 emit budget(`NETOBS_FLOW_MAX_ACTIVE`)을 넘은 것이다

### IP version과 주소 표기가 어긋나 보임

1. dual-stack pod의 소켓이 IPv4-mapped IPv6(`::ffff:1.2.3.4`)이면 `skc_family`가 AF_INET6(10)이라 `ip_version="6"`으로 분류되고, `src_ip`와 `dst_ip`는 `1.2.3.4` 형식으로 표기된다
2. eBPF struct layout이 어긋났는지 `go test -run TestFlowKeySize ./internal/netobs/ebpf/`로 size 회귀 가드를 확인한다
