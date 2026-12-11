# Pod 간 정상 flow의 5-tuple RX/TX 실시간 추적

## 배경

기존 `netobs_drop_events_flow_total`은 drop된 flow의 5-tuple만 노출한다. 정상 flow의 RX/TX 대역폭은 `netobs_pod_bytes_total{direction, layer, node, src_namespace, src_pod, src_pod_uid}`로 pod 단위 합계만 노출되어 connection 단위로는 추적할 수 없다. 5-tuple 단위 정상 flow 추적(#85)은 pod 간 네트워크 흐름을 connection 단위로 보여 준다. IPv4와 IPv6, TCP와 UDP를 모두 다룬다(#103).

## 4 stage 개요

| stage | 위치 | 책임 |
|---|---|---|
| BPF flow_bytes map | `bpf/netlat.bpf.c` | LRU_HASH(max_entries 131072)에 5-tuple → bytes 누적 |
| inc_flow_bytes hook | `bpf/netlat.bpf.c` | TCP는 `tcp_sendmsg` kretprobe(egress)와 `tcp_cleanup_rbuf`(ingress), UDP는 `udp_sendmsg`·`udpv6_sendmsg`(egress)와 `udp_recvmsg`·`udpv6_recvmsg` kretprobe(ingress)에서 5-tuple 누적 |
| userspace collector | `internal/netobs/flow/` | scrape 시점 BPF map iterate와 `netobs_flow_bytes_total` emit |
| cardinality 가드 | `internal/netobs/metrics/flowguard.go` | namespace allow-list와 scrape당 emit budget으로 series 폭주 차단 |

## BPF struct 확장

`bpf/common.h`의 `netobs_flow_key` struct가 map의 key다. 5-tuple(saddr, daddr, sport, dport, protocol), direction, family, cgroup_id를 key에 포함해 같은 connection의 egress와 ingress가 별도 entry로 누적된다. saddr와 daddr는 16 byte 슬롯이고 IPv4는 앞 4 byte만 쓴다. 8-byte align trailing padding에 의존하지 않도록 pad 필드를 명시했다. `netobs_flow_value`에는 bytes 누적 필드 하나만 있다.

## BPF map 선택

`BPF_MAP_TYPE_LRU_HASH`(max_entries=131072)를 쓴다. 처음에는 1024였으나 노드의 모든 flow가 슬롯을 두고 경쟁해 활성 flow가 밀려나는 것이 실측되어 32768(#351), 131072(#403)로 올렸다. `pod_bytes`의 LRU_PERCPU_HASH와 달리 per-CPU 복제가 없어 memory footprint가 작다. race 안전성은 `inc_flow_bytes` 안의 `__sync_fetch_and_add`로 확보한다.

## hook 누적

TCP는 `tcp_sendmsg` kretprobe의 ret > 0 분기와 `tcp_cleanup_rbuf`의 copied > 0 분기에서 `inc_flow_bytes`를 호출한다. UDP는 `handle_udp_msg`와 recvmsg kretprobe에서 호출하며 범위는 [IPv6와 UDP 트래픽 추적 운영 가이드](protocol-coverage.md)에 있다. `inc_flow_bytes`는 cgroup_id가 0이거나 family가 IPv4·IPv6가 아닌 소켓을 건너뛰어 host 작업과 비-IP flow를 제외한다. IPv6 link-local, multicast, loopback 주소도 건너뛴다.

## userspace collector

`internal/netobs/flow/collector.go`의 `flow.Collector`가 담당한다. `internal/netobs/podbytes`의 `Collector`와 같은 방식(`atomic.Pointer` 기반 SetMap, BPF map iterate, throttled error log)이다. scrape 시점에 BPF map의 모든 entry를 iterate하고 `FlowGuard.Admit`을 통과한 entry만 `netobs_flow_bytes_total`로 emit한다.

### 메트릭 카탈로그

```text
netobs_flow_bytes_total{node, src_namespace, src_workload, src_pod, src_pod_uid, src_ip, src_port, dst_namespace, dst_pod_uid, dst_ip, dst_port, protocol, direction, ip_version}
```

`protocol` 값은 `TCP`, `UDP`, `unknown`이고 `ip_version` 값은 `4` 또는 `6`이다. `dst_namespace`와 `dst_pod_uid`는 다른 pod 메트릭과 같은 `dstClassifier` 정책(`POD_FLOW_DST_ENABLED`, `POD_FLOW_DST_UID_ALLOW_NAMESPACES`)을 따른다. `POD_FLOW_DST_ENABLED`가 꺼져 있으면 두 라벨 모두 빈 문자열이다. 켜져 있으면 `dst_namespace`는 항상 채워지고(외부 IP는 `_external`, 해석 실패는 `_unresolved`), `dst_pod_uid`는 대상 pod의 namespace가 `POD_FLOW_DST_UID_ALLOW_NAMESPACES`에 있을 때만 채워진다.

## 카디널리티 분석

`internal/netobs/metrics/flowguard.go`의 `FlowGuard`가 emit 대상을 제한한다. 정상 flow와 drop flow의 admit 결과가 독립이라 `DropFlowGuard`와 별도의 상한을 둔다.

### opt-in 정책

`NETOBS_FLOW_ALLOW_NAMESPACES` env가 비어 있으면 `flow.Collector`가 BPF map iterate를 건너뛰어 userspace의 scrape 비용이 0으로 유지된다. 코드 기본값은 빈 값이고, `deploy/netobs/base/daemonset.yaml`은 `ebpf-project,ebpf-stress,correlation-stress,default`로 설정한다(#193).

`NETOBS_FLOW_MAX_ACTIVE`(기본 1024)는 한 scrape에서 emit하는 `(5-tuple, direction)` 키 수의 상한이다(#403). 이전 scrape에만 있던 키는 새 flow에 자리를 내주고, 한 scrape 안에서 상한을 넘는 flow는 거부되어 `netobs_flow_guard_rejected_total{guard="flow"}`가 증가한다. `NETOBS_FLOW_SRC_PORT_MODE`(`full` 기본, `none`, `fold`)로 `src_port` 라벨을 접어 series 수를 줄일 수 있다.

## self-health 연계

`internal/netobs/selfhealth/refresher.go`가 `netobs_bpf_map_utilization_ratio{map="flow_bytes"}`로 map 점유율을 노출한다. `flow_bytes`는 entry가 만료되지 않는 누적 map이라 점유율이 1.0 근처에 머무는 것이 정상이고 `NetObsBpfMapUtilizationHigh` alert 대상에서 빠져 있다(#416). 활성 flow가 LRU에 밀려나 counter가 0부터 다시 쌓이는 실제 피해는 `netobs_flow_counter_resets_total`과 `NetObsFlowCounterResets` alert로 본다.

## src / dst 라벨의 sender convention

본 메트릭의 `src_*` 라벨은 항상 송신측 Pod, `dst_*` 라벨은 항상 수신측 Pod를 가리킨다. BPF가 sk에서 채운 raw 5-tuple은 `src=local` 형태이나 ingress 방향에서는 `src`와 `dst`를 swap해 프로젝트 내 `emit_rcv_event`의 saddr/daddr swap 패턴 및 `netobs_stage_events_labeled_total` / `netobs_drop_events_flow_total`의 sender 의미 라벨과 정합을 맞춘다.

- egress (BPF cgroup 주인이 sender): `src_*` = local Pod, `dst_*` = remote peer
- ingress (BPF cgroup 주인이 receiver): swap 적용으로 `src_*` = remote peer (IP resolve), `dst_*` = local Pod

FlowGuard의 namespace 가드는 swap과 무관하게 본 노드의 local Pod namespace로 검사한다. 운영자가 `NETOBS_FLOW_ALLOW_NAMESPACES`에 등록한 namespace의 Pod이 보내거나 받는 모든 flow의 양 방향이 본 노드 agent에서 capture된다.

## 양 종단 동시 관측

동일 connection은 Pod A의 agent와 Pod B의 agent 양쪽에서 각각 관측된다. 한 connection에 대해 BPF flow_bytes map에는 다음 4 entry가 분산 누적된다.

- Pod A의 agent: `(cgroup_A, egress)`와 `(cgroup_A, ingress)` 두 entry
- Pod B의 agent: `(cgroup_B, egress)`와 `(cgroup_B, ingress)` 두 entry

cgroup_id가 노드별로 다르므로 BPF 측에서는 자동으로 별개 entry로 분리된다. sender convention 덕분에 A의 egress와 B의 ingress는 src와 dst 5-tuple이 같다. 다만 `direction` 라벨이 달라(두 pod가 다른 노드에 있으면 `node`도 다르다) 별개 시리즈이므로, cluster 전체를 합산하면 같은 바이트가 두 번 세어진다. 한 방향만 골라 중복을 피한다.

```promql
sum by(...) (netobs_flow_bytes_total{direction="egress"})
```

양 종단이 모두 allow-list namespace의 pod이면 이 한 방향 합산이 그 구간의 송신 바이트(= 수신 바이트)와 같다.

## sanity check

운영자는 egress를 local pod 기준으로 pod 단위 메트릭과 비교해 누락을 확인한다. 아래 두 값이 ±5% 안에서 일치해야 한다.

```promql
sum by(src_pod_uid) (netobs_flow_bytes_total{direction="egress"})
sum by(src_pod_uid) (netobs_pod_bytes_total{layer="l4", direction="egress"})
```

ingress는 local pod가 `dst_*` 쪽이므로 `dst_pod_uid`로 묶어 `netobs_pod_bytes_total{layer="l4", direction="ingress"}`와 비교한다. `dst_pod_uid`는 `POD_FLOW_DST_UID_ALLOW_NAMESPACES`에 등록한 namespace에서만 채워지므로, 등록하지 않았다면 이 비교는 할 수 없다.

차이가 5%를 넘으면 다음 세 가지를 확인한다.

- `netobs_flow_guard_rejected_total{guard="flow"}` 증가: emit budget(`NETOBS_FLOW_MAX_ACTIVE`)을 넘어 일부 flow가 emit되지 않았다
- `netobs_flow_counter_resets_total` 증가: 활성 flow가 BPF map에서 LRU evict되어 counter가 0부터 다시 쌓였다
- unconnected UDP 수신: pod 볼륨에는 들어가지만 flow로는 emit되지 않는다

## 비목표

- SCTP 등 TCP와 UDP 외의 protocol은 다루지 않는다
- unconnected UDP 수신의 5-tuple은 다루지 않는다(볼륨만 `netobs_pod_bytes_total`에 계상)
- flow lifetime(connection 시작·종료 시각)은 다루지 않는다
- rca-summarizer는 flow를 노출하지 않는다

## 검증

`test/perf/flow-tracking/verify.sh`가 회귀 가드다. `observability-test` namespace와 그 안의 `client`, `server` 워크로드는 이 저장소에 매니페스트가 없으므로 실행 전에 따로 준비해야 한다. netobs-agent의 `NETOBS_FLOW_ALLOW_NAMESPACES`에 `observability-test`가 들어 있어야 하며, 스크립트는 다음 두 조건을 확인한다.

- `count(netobs_flow_bytes_total{src_namespace="observability-test"}) >= 2` (egress + ingress 최소 2 entry)
- `sum(netobs_flow_bytes_total{src_namespace="observability-test",src_workload="client"}) > 0` (Deployment hash가 바뀌는 `src_pod` 대신 안정적인 `src_workload` 라벨 사용)

검증하려고 env를 바꿨다면 끝난 뒤 원래 값으로 되돌린다. `kubectl set env`는 목록 전체를 덮어쓰므로 기존 namespace를 함께 적는다.
