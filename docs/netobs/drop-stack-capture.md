# drop event kernel stack trace capture

## 배경

#44 에서 `netobs_drop_events_labeled_total{drop_reason, drop_category}` 로 drop reason 과 카테고리가 노출되고 #64 에서 5-tuple flow context 가 추가되었지만 "원인이 발생한 지점" 의 진정한 식별은 kernel stack trace 까지 capture 해야 가능하다. 같은 reason 코드라도 호출 경로가 다르면 원인이 다르다 (예: `tcp_v4_do_rcv` → `tcp_filter` → drop vs `tcp_v4_rcv` → `__inet_lookup_skb` → drop).

drop stack capture(#83)는 BPF stack id 수집, userspace symbol resolver, cardinality 가드, self-health 연계의 4 stage로 구성된다.

## 4 stage 개요

| stage | 위치 | 책임 |
|---|---|---|
| BPF stack id 수집 | `bpf/netlat.bpf.c` 의 `handle_kfree_skb_reason` | `bpf_get_stackid` 로 `BPF_MAP_TYPE_STACK_TRACE` 에 stack 적재 후 id 만 ringbuf event 에 carry |
| userspace symbol resolver | `internal/netobs/symbols/` | `/proc/kallsyms` 파싱 후 stack_id → (top_function, stack_hash) LRU cache |
| cardinality 가드 | `internal/netobs/metrics/dropstack.go` | namespace allow-list 와 top-N flow LRU 로 stack 메트릭 emit 제한. resolver cache hit/miss counter 정의 |
| self-health 연계 | `internal/netobs/selfhealth/refresher.go` | stack trace map utilization 노출 |

## BPF struct 확장

`bpf/common.h`의 `netobs_event`에는 `__s32 stack_id` 필드와 `__u8 pad83[4]` 명시 패딩 슬롯이 있다. 이 슬롯은 C 컴파일러의 8-byte align trailing padding에 의존하지 않도록 `netobs_start_info`의 `pad82`와 같은 방식으로 둔 것이다. `netobs_event`의 현재 크기는 144 byte이고 `internal/netobs/ebpf/sizecheck_test.go`의 `TestEventSize`가 Go 쪽 `types.Event`의 크기를 가드한다.

drop이 아닌 stage는 모두 `stack_id = -1`로 emit해 drop 외 메트릭 라벨에 stack 차원이 새지 않게 한다. 소켓 종료 정리(`sock_teardown`)도 stack을 캡처하지 않고 -1로 둔다.

## stack 수집 helper 선택

`bpf_get_stackid`와 `BPF_F_FAST_STACK_CMP` flag 조합만 쓴다. `bpf_get_stack`으로 raw IP를 실으면 ringbuf payload가 stack depth에 비례해 늘어나, 정수 하나만 싣는다는 설계와 어긋난다.

## userspace symbol resolver

`/proc/kallsyms`는 DaemonSet이 hostPath read-only 마운트로 `/host/proc/kallsyms`에 노출하고 `NETOBS_KALLSYMS_PATH` env로 그 경로를 가리킨다. `kptr_restrict=1` 환경에서도 컨테이너의 `CAP_SYSLOG`로 실제 주소를 읽을 수 있음을 dev cluster의 `netobs-agent`에서 확인했다.

resolver의 핫 패스 비용은 `stack_id → (top_function, stack_hash)` LRU cache(cap 1024)로 회피한다. cache miss 시 `BPF_MAP_TYPE_STACK_TRACE`의 `Lookup(stack_id)`로 IP 배열을 얻고 사전 로드된 in-memory sorted symbol map으로 O(log n) 검색해 frame별 함수명을 산정한다. IP는 kallsyms에서 추출된 절대 주소 그대로 비교하며 `_text` base는 `Resolver.Base()`로 진단용으로만 노출하고 주소 정규화에는 쓰지 않는다. BPF program reload 시 stack_id 의미가 reset되므로 `ebpfReady` false 전환 시 resolver cache도 함께 invalidate한다.

resolver 의 startup 이 실패해도 fail-open 정책 으로 stack 메트릭 만 skip 하고 기존 drop 메트릭 (`netobs_drop_events_labeled_total`, `netobs_drop_events_flow_total`) 은 정상 emit 한다.

### top_function 의 의미

`bpf_get_stackid` 의 stack 배열 은 stack[0] 이 가장 안쪽 frame 이라 `kfree_skb_reason` 자체가 항상 stack[0] 에 잡힌다. 그대로 노출 하면 모든 drop 이 동일 라벨로 묶여 변별력 이 사라지므로 다음 휴리스틱 으로 첫 caller frame 을 선택한다.

- stack[0] 부터 순회
- 함수명 이 `kfree_skb_reason`, `handle_kfree_skb_reason`, `kfree_skb` 중 하나면 skip
- 첫 번째 비-skip frame 을 `top_function` 으로 채택

### stack_hash 의 의미

`bpf_get_stackid`가 반환하는 u32 stack id를 hex 8글자로 표기한다. stack의 의미적 hash가 아니라 단일 BPF program lifetime 안에서만 유의미한 단순 식별자이며, BPF program reload 후에는 같은 stack이라도 다른 hash로 잡힐 수 있다(resolver cache invalidate와 정합). reboot이나 reload를 넘어 같은 stack을 식별하는 기능은 없다.

## 카디널리티 분석

`NETOBS_DROP_STACK_ALLOW_NAMESPACES`와 `NETOBS_DROP_STACK_MAX_ACTIVE`(기본 1024) env가 stack 메트릭의 emit 범위를 정한다. Go config struct의 `DropStackAllowNamespaces`, `DropStackMaxActive` 필드에 대응한다. `DropStackGuard`가 admit한 flow에 한해 stack 메트릭을 emit한다. allow-list가 비어 있으면 emit하지 않는다. `DropFlowGuard`와 admit 결과가 독립이라 max_active도 따로 둔다. `DropStackGuard`는 상한에 도달하면 가장 오래 쓰이지 않은 flow를 내보내고 새 flow를 받는다.

메트릭 라벨 셋은 다음과 같다.

```text
netobs_drop_stack_total{node, src_namespace, src_workload, drop_reason, drop_category, stack_hash, top_function}
```

`top_function` 라벨은 처음 등장한 64개 함수명까지만 그대로 싣고, 그 뒤에 새로 등장한 함수명은 `other`로 묶는다. 한 번 받아들인 함수명은 agent가 재시작할 때까지 유지된다. 그래서 startup 뒤 늦게 등장한 caller frame은 `other`로만 보인다.

## self-health 연계

self-health refresher는 `netobs_bpf_map_utilization_ratio{map="netobs_drop_stacks"}`로 stack map의 점유율을 노출한다. `BPF_MAP_TYPE_STACK_TRACE`의 entry iterate가 실패하면 refresher는 로그만 남기고 그 주기에는 이 map의 값을 갱신하지 않는다.

resolver 효율 은 두 counter 로 분리 해 노출한다.

- `netobs_drop_stack_resolver_cache_hits_total`
- `netobs_drop_stack_resolver_cache_misses_total`

본 두 counter 의 비율 로 kallsyms 접근 실패 진단 과 cache cap 적정성 판단 이 가능 하다.

## capability 와 kernel 요건

`deploy/netobs/base/daemonset.yaml`은 `privileged: false`에 capability를 모두 drop한 뒤 `BPF`, `PERFMON`, `SYSLOG`, `SYS_ADMIN` 4종만 추가한다(#216). `BPF`는 BPF 프로그램 로드와 map 사용에, `PERFMON`은 kprobe attach에, `SYSLOG`는 `kptr_restrict=1` 상태에서 `/proc/kallsyms`의 실제 주소를 읽는 데 필요하다.

`bpf_get_stackid`와 `BPF_MAP_TYPE_STACK_TRACE`는 kernel 4.6부터 쓸 수 있어 netobs 전체의 하한(5.8)보다 낮다. 기능별 하한은 [기능별 최소 커널 매트릭스](../deploy/kernel-matrix.md)를 따른다.

## 비목표

- userspace stack trace는 다루지 않는다(kernel stack 한정)
- DWARF inline expansion과 source line resolution은 다루지 않는다
- `netobs_drop_stack_total`을 쓰는 dashboard 패널과 alert는 없다

IPv4와 IPv6 소켓의 drop을 모두 캡처한다(#103).

## 검증

dev cluster의 자연 drop 6.79/s(`NOT_SPECIFIED`, `QUEUE_PURGE`, `REASON_1`, `TC_EGRESS`, `QDISC_DROP`)와 allow-list에 등록한 namespace의 워크로드 drop으로 reason별 stack 분포가 노출되는지 확인한다. `test/perf/drop-stack/verify.sh`는 기본(`auto`) 모드에서 listen하지 않는 포트로 `nc` 연결을 시도하는 `nc-noport` trigger를 쓴다. `DROP_STACK_TRIGGER_MODE=cnp-drop`으로 cilium CNP DROP rule trigger로 바꿀 수 있다. 스크립트는 CNP DROP이 `kfree_skb_reason`을 호출하는지 미리 점검하지 않으므로, 필요하면 운영자가 노드에서 `bpftrace`로 직접 확인한다.
