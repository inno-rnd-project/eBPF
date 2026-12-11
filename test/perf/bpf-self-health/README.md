# bpf-self-health e2e 회귀 가드

BPF program attach self-health 메트릭(#105)을 dev cluster에서 검증하는 회귀 가드 스크립트다. 3단계 가드(정상 attach 누적, fake symbol 실패 발화, 시뮬 정리)로 메트릭이 제대로 연결되어 있는지와 attach 실패 분류가 정확한지를 확인한다. kernel 버전 mismatch와 BTF 부재 시뮬은 별도 환경(구 kernel 노드, BTF를 뺀 이미지)이 필요해 이 가드에서 다루지 않고 fake symbol 시뮬로 대신한다. 메트릭의 의미는 [BPF program attach self-health 운영 가이드](../../../docs/netobs/bpf-self-health.md)에 있다.

## 실행

```sh
test/perf/bpf-self-health/verify.sh
```

스크립트가 `NETOBS_BPF_FAKE_ATTACH_SYMBOLS` env를 daemonset에 patch한 뒤 rollout하고, 검증 직후 env를 정리하고 다시 rollout해 시뮬을 끝낸다(trap cleanup이 있어 비정상 종료 때도 자동 복구한다). 다음 env로 동작을 바꿀 수 있다.

- `BPF_TIMEOUT` (기본 300s): 단계별 polling timeout
- `BPF_POLL_INTERVAL` (기본 15s): polling 간격
- `BPF_FAKE_SYMBOL` (기본 `__netobs_nonexistent_probe`): 인위적 attach 실패 대상 symbol 이름
- `NETOBS_NAMESPACE` (기본 `ebpf-project`): netobs-agent DaemonSet의 namespace
- `PROM_NAMESPACE` (기본 `monitoring`), `PROM_SVC` (기본 `kube-prometheus-stack-prometheus`), `PROM_PORT` (기본 `9090`): Prometheus Service 위치. 스크립트는 이 Service의 ClusterIP로 직접 query하므로 ClusterIP에 닿는 곳에서 실행해야 한다

## 가드 단계

- 1차 (fail-on-miss): `netobs_bpf_program_attach_total{program="tcp_sendmsg",result="success"} > 0` 확인. required kprobe 가 정상 attach 되어 누적되는 회귀 차단
- 2차 (fail-on-miss): fake symbol env patch + rollout 후 `attach_total{result="failure"}` 와 `attach_retry_total{reason="symbol_not_found"}` 시리즈 1 이상 발화 확인. retry budget 소진 후 failure 마감 의미 검증
- 3차 (cleanup): env unset + rollout 으로 시뮬 종료. fake symbol 시리즈는 stale 로 남되 정상 program 의 신호는 회복

## 한계

- kernel 버전 mismatch (`reason=kernel_version_mismatch`) 시뮬은 해당 feature를 지원하지 않는 구 kernel 노드가 있어야 한다
- BTF 부재 (`reason=btf_missing`) 시뮬은 BTF-stripped 컨테이너 이미지 빌드 필요
- verifier_rejected 시뮬은 BPF source 의 의도적 invalid 패턴 도입 필요로 본 가드 범위 밖

위 3종 reason 의 분류 정확성은 단위 테스트 (`internal/netobs/ebpf/attach_errors_test.go`) 가 cover 한다.
