# send path stage latency 분해

## 배경

#65 에서 receive path 의 stage 별 처리 시간이 `rcv_demux`, `rcv_established`, `rcv_app` 3 stage 로 분해되었지만 send path 는 `tcp_sendmsg` 단일 stage 의 latency 만 측정되었다. "단순히 느리다 가 아니라 커널 내부 처리에 NN ms 소요됨" 의 원래 목표를 send path 에서도 달성하기 위해 #82 에서 4 stage 로 분해한다.

## stage 정의

앞의 4 stage가 #82에서 분해한 것이고 dashboard의 Send path 패널이 보여 주는 대상이다. `to_veth`와 `connect`도 같은 histogram에 `direction=egress`로 기록된다.

| stage | kernel 함수 | 측정 의미 |
|---|---|---|
| `sendmsg_ret` | `tcp_sendmsg` (kretprobe) | syscall 진입부터 retn 까지의 전체 wall-clock |
| `tcp_write_xmit` | `tcp_write_xmit` (entry/ret pair) | TCP control path. cwnd / nagle / window throttle 의 비용 |
| `tcp_transmit_skb` | `__tcp_transmit_skb` (entry/ret pair) | 개별 segment transmit entry. TSO/GSO 활성 시 첫 segment 만 측정 |
| `to_devq` | `__dev_queue_xmit` (kprobe) | NIC queue 진입 직전 까지의 누적 latency |
| `to_veth` | `veth_xmit` (kprobe) | `tcp_sendmsg` 진입부터 veth 송신까지의 누적 latency. 아래 절 참고 |
| `connect` | `tcp_v4_connect` / `tcp_v6_connect` 진입부터 `tcp_finish_connect`까지 | client 쪽 TCP 연결 수립 시간(#227). 수립에 성공한 연결만 기록하고 10초 이상 걸린 것은 버린다 |

## `to_devq`와 `to_veth`의 측정 범위

두 stage는 `tcp_sendmsg` 진입부터 `__dev_queue_xmit`이나 `veth_xmit`에 닿기까지의 경과를 재며, 그 호출이 반환하기 전에 닿은 첫 skb만 잰다. 그래서 값이 같은 호출의 `sendmsg_ret`을 넘지 않는다.

`tcp_sendmsg`가 반환한 뒤에 나가는 skb는 재지 않는다. cwnd나 window에 막혀 softirq에서 뒤늦게 나가는 데이터, 같은 소켓의 ACK와 FIN이 여기에 든다. 이런 skb는 sendmsg 진입 시각과 짝지으면 호출의 송신 지연으로 볼 수 없는 초 단위 값이 되고, socket cookie가 0인 소켓끼리는 cookie 가드로 다른 소켓의 skb를 가려내지 못한다. 반환 뒤 skb가 송신 버퍼에서 기다린 시간은 어느 send stage도 재지 않는다. `tcp_write_xmit` stage와 segment 누적 latency(`netobs_send_path_full_latency_seconds`)는 커널 함수의 실행 시간이라 이 대기를 담지 않고, 송신 버퍼 공간이 날 때까지 `tcp_sendmsg`가 막혀 있던 시간만 `sendmsg_ret`에 들어간다.

NIC layer 바이트 누적(`netobs_pod_bytes_total{layer="nic"}`)은 이 제한과 무관하게 종전대로 반환 뒤의 skb도 센다.

## 6 stage 명세 와의 차이

이슈 #82 본문 의 6 stage 명세 (`syscall_sendmsg`, `tcp_sendmsg`, `tcp_write_xmit`, `ip_queue_xmit`, `dev_queue_xmit`, `driver tx`) 중 측정하는 자리는 4 stage다. 다음 자리는 측정하지 않는다.

- `syscall_sendmsg`: `tcp_sendmsg` 가 syscall 진입 직후라 동등 함수로 대체 가능. 별도 kprobe 불필요
- `ip_queue_xmit`: kernel 6.x 에서 static inline 함수로 정의되어 kprobe attach 불가
- `ip_finish_output2`: 위 6 stage 명세에는 없는 함수이며, 동일하게 static inline 으로 attach 불가
- `driver tx`: NIC vendor 종속 함수가 모두 static inline (i40e, mlx5, virtio 등). driver agnostic한 최후단은 `__dev_queue_xmit`이며 `to_devq` stage로 측정한다

## TSO / GSO 활성 시 주의

대규모 sendmsg 호출은 TCP Segmentation Offload 또는 Generic Segmentation Offload로 단일 `tcp_sendmsg`가 N회의 `__tcp_transmit_skb` 호출을 트리거한다. `seen_transmit` flag 가드는 starts map의 slot race를 피하려고 첫 segment만 `tcp_transmit_skb` stage의 latency로 측정하므로 `netobs_pod_stage_latency_labeled_seconds{stage="tcp_transmit_skb"}`의 값은 syscall마다 첫 segment의 latency다. 전체 segment의 합산 latency는 #121의 `netobs_send_path_full_latency_seconds` histogram으로 따로 emit된다.

## Segment 누적 latency

첫 segment만 재는 측정(#82)을 보완하려고 socket_cookie 기반 segment 누적 BPF map(`seg_accum`)을 둔다(#121). 이 절은 BPF 동작, 메트릭 의미, 운영자 활용 시나리오를 정리한다.

### BPF 동작

`bpf/netlat.bpf.c` 의 `seg_accum` map 은 `BPF_MAP_TYPE_LRU_HASH` 타입에 max_entries 8192 로 cardinality cap 한다. key 는 `socket_cookie` (u64), value 는 첫 transmit timestamp 와 누적 latency (nanoseconds) 와 segment 개수 를 보관하는 struct 다.

- `handle_tcp_transmit_skb` 의 모든 segment entry 마다 `ts_segment_entry` 를 갱신하고 `seg_accum` 의 segment_count 를 증가
- `handle_tcp_transmit_skb_ret` 의 모든 segment ret 마다 segment 단위 latency (now - ts_segment_entry) 를 `seg_accum.cumulative_latency_ns` 에 누적
- `handle_tcp_sendmsg_ret` 시점에 `seg_accum` 조회 후 누적 결과를 ringbuf event 의 `full_latency_ns` 와 `segment_count` 필드에 carry 한 뒤 map entry 를 cleanup

기존 첫 segment 의 stage_latency emit 흐름은 `seen_transmit` flag 로 그대로 유지되어 stage_latency 메트릭의 회귀 zero 다.

### 메트릭 카탈로그

- `netobs_send_path_full_latency_seconds` histogram은 sendmsg 사이클의 모든 `tcp_transmit_skb` segment latency 합산(seconds)을 emit한다. bucket은 stage latency와 같이 1µs부터 2배씩 커지는 25단계다(최대 유한 경계 16.777216s, #442). 라벨 셋은 `node`, `src_namespace`, `src_pod`, `src_pod_uid`, `traffic_scope`, `direction`, `dst_namespace`, `dst_workload`, `dst_pod_uid`의 9종이다
- `netobs_send_path_segment_count_total` counter 는 segment 개수 누적 합산. `Add(segment_count)` 형식으로 segment_count 자체를 라벨로 두지 않고 누적해 cardinality 폭증 회피

### 운영자 활용 시나리오

- TSO/GSO 활성 환경의 large message latency 정확 추적. `netobs_pod_stage_latency_labeled_seconds{stage="tcp_transmit_skb"}` 의 p99 가 낮아 보여도 `netobs_send_path_full_latency_seconds` 의 p99 가 높으면 segment 합산 비용이 커널 내부에서 누적되고 있다는 신호
- segment 분할 빈도 모니터링. `rate(netobs_send_path_segment_count_total[5m])` 와 `rate(netobs_pod_stage_events_labeled_total{stage="sendmsg_ret"}[5m])` 의 비율로 평균 segment 개수 산출 가능. 비율이 큰 Pod 는 large message 발생기 식별 후보

### 한계

- segment 개별 latency 분포는 emit하지 않는다. cardinality 폭증을 피하려고 합산만 노출한다
- GRO, LRO 같은 receive path의 segment 합산은 다루지 않는다
- `seg_accum` map의 `max_entries`는 8192로 고정되어 있다. 동시 socket이 많은 환경에서는 LRU eviction으로 일부 sendmsg의 누적이 유실될 수 있다. 점유율은 `netobs_bpf_map_utilization_ratio{map="seg_accum"}`으로 본다

## 본질 라벨 셋

`netobs_stage_latency_labeled_seconds_bucket` 메트릭은 #65 와 동일 라벨 셋 (`stage`, `node`, `src_namespace`, `src_workload`, `traffic_scope`, `direction`, `dst_namespace`, `dst_workload`) 을 유지한다. 신규 2 stage 는 `direction=egress` 로 emit되며 dashboard 의 PromQL 그룹화 (#76 표준) 가 추가 코드 없이 자동 적용된다.

## dashboard 참조

`deploy/dashboards/netobs.json` 의 panel 1 (Send path stage latency p99) 가 4 stage 의 stage 별 p99 를 timeseries 로 노출한다. panel 2 (Receive path stage latency p99) 와 한 화면 좌우 배치로 양방향 stage breakdown 을 즉시 비교 가능하다.
