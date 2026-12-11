# BPF map race safety audit 결과

이 문서는 audit 시점(#107)에 `bpf/netlat.bpf.c`에 정의되어 있던 BPF map 7종과 `internal/netobs/`의 userspace map 핸들 접근 패턴 4종의 race condition audit 결과를 정리한다. key와 value의 struct는 `bpf/common.h`에 있다. audit 대상이 아닌 map은 아래 표 다음에 따로 적는다.

## audit 종합 결론

audit 대상인 BPF map 7종과 userspace 핸들 패턴 4종은 모두 race-free로 검증했고 새로 발견한 race는 없다. audit 이전의 정정 4건(PR #82 `21ec1e9`, PR #85 `2bb0dd5`, PR #83 `9b59fcd`, PR #87 `3fe71d0`)이 유지되고 있음도 다시 확인했다. `target_daddr` ARRAY의 TOCTOU는 운영 영향이 없다고 결론지었다. 이 map은 테스트용 필터이고 값이 0이면 모든 트래픽을 통과시키므로, 일시적인 race가 생겨도 통과 쪽으로만 어긋난다.

## BPF map 7종 audit 표

| Map | Type | max_entries | update 패턴 | race 보호 | 결론 |
|---|---|---|---|---|---|
| `starts` | LRU_HASH | 16384 | `bpf_map_update_elem(BPF_ANY)` (tid 기반 entry-delete) | kernel LRU spin lock + #82 socket_cookie 가드 (PR `21ec1e9`) | race-free |
| `flow_bytes` | LRU_HASH | 131072 | lookup → `BPF_NOEXIST` zero init → re-lookup → `__sync_fetch_and_add` | atomic add (#85 PR `2bb0dd5`) | race-free |
| `pod_bytes` | LRU_PERCPU_HASH | 16384 | lookup → simple assign | per-CPU 독립 슬롯 | race-free (per-CPU 보장) |
| `events` | RINGBUF | 16 MiB | `bpf_ringbuf_reserve` → `bpf_ringbuf_submit` pair | kernel ringbuf lock-free | race-free |
| `events_dropped` | PERCPU_ARRAY | 1 | non-atomic increment (`(*v)++`) | per-CPU 독립 | race-free (per-CPU 보장) |
| `drop_stacks` | STACK_TRACE | 10240 | `bpf_get_stackid(BPF_F_FAST_STACK_CMP)` | idempotent lookup-or-insert | race-free |
| `target_daddr` | ARRAY | 1 | userspace write + BPF read | TOCTOU 가능 (test 환경 한정) | 운영 영향 zero (아래 별도 절) |

`flow_bytes`의 max_entries는 audit 시점에 1024였고 지금은 131072다(#351, #403). update 패턴은 그대로다.

`bpf/netlat.bpf.c`에는 위 표에 없는 map이 6종 더 있고, 이 audit의 대상이 아니다.

| Map | Type | max_entries |
|---|---|---|
| `pod_retrans` | LRU_HASH | 16384 (CPU가 많은 노드에서는 loader가 로드 시점에 더 크게 잡는다) |
| `seg_accum` | LRU_HASH | 8192 |
| `recv_starts` | LRU_HASH | 8192 |
| `connect_starts` | LRU_HASH | 8192 |
| `udp_rcv_starts` | LRU_HASH | 8192 |
| `nic_ingress` | PERCPU_ARRAY | 1 |

### `target_daddr` TOCTOU 평가

`target_daddr`는 ARRAY map이다. userspace가 startup 시점에 한 번 write하고, `tcp_sendmsg`, `tcp_retransmit_skb`, `kfree_skb_reason` kprobe가 호출될 때마다 read한다. write와 read 사이의 timing 보장이 없어 transient race 가능성이 이론적으로 존재하지만 다음 3가지 사실로 운영 영향은 없다.

- `match_target` 의 분기 가 `target == 0` 또는 `target == NULL` 면 1 (= 모두 통과) 을 반환 하는 fallback-allow 패턴 이라 race 가 발생 해도 false positive (의도치 않은 통과) 만 발생 하며 false negative (정상 트래픽 차단) 는 불가
- userspace write 는 agent startup 시점 1회 만 발생 하고 runtime 변경 경로가 없어 race window 가 단일 부팅 사이클 의 sub-second 범위에 한정
- IPv6 path (`tcp_v6_rcv` / `tcp_v6_do_rcv` / `udpv6_*`) 는 본 필터 미적용으로 항상 통과 (IPv4 only filter) 이며 본 race 와 무관

따라서 정정하지 않는다. 이 필터를 IPv6에도 적용하게 되면 `bpf_atomic_xchg` 도입을 다시 검토한다.

## userspace 핸들 패턴 4종 audit 표

| 패턴 | 위치 | 용도 | race 보호 | 결론 |
|---|---|---|---|---|
| `atomic.Pointer[cebpf.Map]` Store-once | `flow/collector.go`와 `podbytes/collector.go`의 `Collector.bpfMap` | BPF map 핸들 startup 주입 | Store 1회 + Load N회 (lock-free) | race-free |
| `sync.RWMutex` RLock-to-Lock promote | `metadata/enricher.go`의 `Enricher.mu` | flow cache rotate와 `lookupFlow` promote의 idempotent 가드 | RUnlock 후 Lock 재획득 사이 TOCTOU를 `if _, already := ...; !already` idempotent 분기로 흡수 | race-free |
| `atomic.Value` resolver 핸들 | `metrics/dropstack.go`의 `dropStackResolverHandle` | drop stack resolver onReady startup Store + emit Load | Store 1회 + Load 다회 (zero value safe) | race-free |
| `sync.Mutex` 단순 보호 | `metrics/{flowguard,tcpstate,dropflow,dropstack}.go` | 단일 cycle 안 emit/evict 직렬화 | mutex 보호 | race-free |

### `metadata/enricher.go` promote 경로 상세

`metadata/enricher.go`의 `Enricher.lookupFlow`는 previous 맵에서 찾은 entry를 current 맵으로 promote하며, 다음 순서로 invariant를 유지한다.

- `RLock()`으로 `flowCurrent`를 조회하고, hit이면 `RUnlock()` 후 바로 반환한다
- `flowCurrent`에 없으면 `flowPrevious`를 조회하고 `RUnlock()`한다. 여기에도 없으면 miss로 반환한다
- `flowPrevious`에서 찾았으면 `Lock()`을 다시 잡고, 다른 goroutine이 이미 promote했는지 `if _, already := e.flowCurrent[cookie]; !already`로 확인한다
- 아직 promote되지 않았을 때만 entry를 `flowCurrent`에 넣는다
- `RUnlock()`과 `Lock()` 사이의 TOCTOU는 이 idempotent 가드가 흡수한다

단위 테스트 `TestEnricher_RWMutexPromoteIdempotent`(`metadata/enricher_race_test.go`)가 여러 goroutine이 같은 cookie로 `lookupFlow`를 동시에 호출해도 이 invariant가 유지되는지 검증한다.

## PR 별 race 정정 히스토리

본 audit 이전에 race-prone 패턴이 PR 4건 으로 정정된 흔적을 git log 로 확인했다. 본 audit 은 본 정정들의 현재 정합성을 재검증한 결과이며 모든 정정이 유지되고 있다.

- PR #82 `21ec1e9` send path: socket_cookie 가드를 도입해 `tcp_write_xmit`와 `tcp_transmit_skb` 사이의 cross-socket race를 차단한다. `starts` map의 key는 tid 그대로이고, entry에 저장한 socket_cookie가 현재 소켓의 cookie와 같을 때만 entry를 갱신한다
- PR #85 `2bb0dd5` flow 추적: `inc_flow_bytes` 의 lookup-miss-update race 를 `BPF_NOEXIST` zero init + 재-lookup + `__sync_fetch_and_add` 의 3 단계 패턴 으로 정정. `BPF_ANY` 단발 update 시 동시 lookup miss 한 두 CPU 의 init 가 서로 덮어 써 delta 가 유실 되던 결함 해소
- PR #83 `9b59fcd` drop stack: drop stack resolver 핸들 을 `atomic.Value` 로 전환 해 onReady 1회 Store + emit 다회 Load 흐름 의 zero value safe 보장
- PR #87 `3fe71d0` Pod 메트릭 토글: `podMetricsEnabled` 와 `dstClassifier` 를 `atomic.Bool` / `atomic.Pointer` 로 전환 해 init race-free

## race detector 가 잡지 못하는 영역의 운영적 식별 절차

Go race detector(`-race`)는 userspace goroutine 사이의 race만 잡고 BPF와 userspace 경계의 race는 감지하지 못한다. e2e 가드 `test/perf/bpf-map-race/verify.sh`는 cross-node iperf3 `-P 16` 트래픽을 흘리면서 다음 세 가지를 확인한다.

- counter monotonic: `sum(netobs_flow_bytes_total)`과 `sum(netobs_pod_bytes_total)`이 폴링 사이에 줄어들지 않는지 본다. 줄어들면 lookup-miss-update race의 delta 유실이나 stale read를 의심한다
- `starts` map 점유율: `netobs_bpf_map_utilization_ratio{map="starts"}`가 0과 1 사이인지 본다
- ringbuf drop: `rate(netobs_bpf_ringbuf_drops_total[1m])`이 초당 100 미만인지 본다

스크립트는 map entry 수를 연결 수와 비교하거나 ringbuf 수신 건수와 emit 건수를 직접 비교하지 않는다. 둘째와 셋째 확인은 값이 정상 범위에 있는지만 본다.

## 검증

회귀 가드는 다음 두 가지다.

- 단위 테스트: `go test -race -count=10 ./internal/netobs/...`로 10회 반복 실행해 통과하는지 본다. `flow`와 `podbytes` 패키지의 `TestCollector_ConcurrentSetMapAndCollectRace`, `metadata` 패키지의 `TestEnricher_RWMutexPromoteIdempotent`가 audit의 회귀 가드다
- e2e 가드: `test/perf/bpf-map-race/verify.sh`의 위 세 가지 확인. timing에 따라 결과가 달라지므로 첫째 확인만 실패로 처리하고 둘째와 셋째는 경고만 낸다

## 비목표

- `internal/gpuobs/cuda/` 의 BPF map race (`cuda_tid_device` / `cuctx_to_device` / `cuctx_create_args` / `sync_starts` 와 userspace `podMap` / `visDev` 의 stale read 가능성) 는 본 audit 비목표. gpuobs / cuda 도메인 분리 정책 유지
- gpuobs-agent 의 NVML 호출 race 는 이슈 #107 본문 비목표 그대로 별도 이슈 위임
- BPF map 의 sizing / LRU eviction 정확성 audit 은 본 이슈 외 (별도 sizing 검증 이슈)
- BPF program 자체의 runtime crash 추적은 본 audit 외 (#105 의 attach self-health 와 별개 도메인)
