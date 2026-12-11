# drop flow 5-tuple 분석 가이드

`netobs_drop_events_flow_total` 메트릭과 `NetObsDropBurst` alert로 packet drop의 정확한 5-tuple flow를 식별하는 운영 워크플로다. 본 도구는 #64에서 도입되었으며 기존 `netobs_drop_events_labeled_total` 의 workload 단위 emit 을 보완해 connection 단위 진단을 즉시 가능하게 한다.

## 메트릭 카탈로그

- `netobs_drop_events_flow_total{node, src_namespace, src_workload, src_pod, traffic_scope, direction, drop_reason, drop_category, protocol, src_ip, src_port, dst_ip, dst_port, ip_version}` counter. drop event의 5-tuple flow context emit
- `netobs_drop_last_timestamp_seconds{node, src_namespace, src_workload, src_pod, traffic_scope, direction, drop_reason, drop_category, protocol, src_ip, src_port, dst_ip, dst_port, ip_version}` gauge (#142). 각 flow의 가장 최근 drop 발생 시각을 wall-clock unix seconds로 노출한다. counter rate가 잃는 "원인이 언제 발생했는가" 정보를 보존하며 `netobs_drop_events_flow_total`과 같은 `DropFlowGuard`(namespace allow-list와 flow 수 상한)를 거쳐 emit된다
- `netobs_drop_burst:rate1m{src_namespace, src_pod, src_ip, src_port, dst_ip, dst_port, protocol, drop_reason, drop_category}` recording rule. 1분 윈도우 rate 산출. evaluation interval 30s, ServiceMonitor scrape interval (15s) 보다 충분히 긴 rate window로 sample 부족을 회피

## 활성화 절차

`netobs_drop_events_flow_total` 은 cardinality 위험이 크다. 운영자가 진단 대상 namespace를 명시 등록해야 emit이 시작된다.

```sh
# DaemonSet env로 namespace allow-list 주입
kubectl -n ebpf-project set env daemonset/netobs-agent \
  NETOBS_DROP_FLOW_ALLOW_NAMESPACES=correlation-stress,my-app

# rollout 후 메트릭 확인
kubectl rollout status -n ebpf-project daemonset/netobs-agent
PROM_POD=$(kubectl get pod -n monitoring -l app.kubernetes.io/name=prometheus -o jsonpath='{.items[0].metadata.name}')
kubectl exec -n monitoring $PROM_POD -c prometheus -- \
  wget -qO- 'http://localhost:9090/api/v1/query?query=netobs_drop_events_flow_total' | jq
```

빈 allow-list가 기본값이며 그 경우 emit 자체가 일어나지 않아 cardinality가 0 series로 유지된다.

## 카디널리티 분석

`DropFlowGuard`는 노드마다 `(src_namespace, 5-tuple)` 조합을 `NETOBS_DROP_FLOW_MAX_ACTIVE`개(기본 1024)까지만 받아들인다. 한 flow가 여러 `drop_reason`으로 drop되면 reason마다 series가 따로 생기므로 메트릭 하나의 노드당 상한은 다음과 같다.

```text
series 상한 ≈ NETOBS_DROP_FLOW_MAX_ACTIVE × flow 하나가 겪는 drop_reason 종류 수
```

이 값은 근사다. guard 키에는 `src_pod` 같은 라벨이 없어, pod IP 재사용 등으로 같은 5-tuple의 `src_pod`가 바뀌면 회수 전까지 series가 일시적으로 더 늘 수 있다.

`netobs_drop_last_timestamp_seconds`도 같은 라벨 셋으로 같은 수만큼 생긴다.

상한에 도달하면 새 flow는 거부되고 `netobs_flow_guard_rejected_total{guard="drop_flow"}`가 증가한다(#403). 이미 등록된 flow는 계속 집계된다. 종료된 pod의 flow는 슬롯과 series가 함께 회수된다(#407). 거부가 계속 늘면 allow-list를 좁히거나 `NETOBS_DROP_FLOW_MAX_ACTIVE`를 올린다.

## `NetObsDropBurst` alert runbook

alert가 발화하면 다음 5단계로 root cause를 좁힌다.

### 1단계 — alert label에서 5-tuple 추출

alert label의 `src_namespace`, `src_pod`, `src_ip`, `src_port`, `dst_ip`, `dst_port`, `protocol`, `drop_reason`, `drop_category` 9 필드가 burst의 정체성을 정의한다. 본 라벨 조합이 정확한 connection과 해당 drop 분류를 함께 가리킨다.

### 2단계 — drop_reason 분류 확인

`drop_category`가 어느 값인지 확인한다. 값은 `socket`, `checksum`, `policy`, `queue`, `resource`, `routing`, `protocol`, `device`, `unknown` 중 하나다. 자주 보는 값은 다음과 같다.

- `policy`: netfilter, tc, XDP가 내린 drop. NetworkPolicy와 방화벽 규칙을 확인한다
- `queue`: qdisc, backlog, NIC ring 포화. 노드의 NIC와 큐 자원 압박을 의심한다
- `socket`: 수신 버퍼나 소켓 backlog 포화, 매칭되는 소켓 없음. 수신 pod의 처리 지연을 의심한다
- `unknown`: TCP 상태 머신 관련 reason 대부분이 여기에 속한다. `drop_reason` 이름으로 구분한다

category별 매칭 규칙과 reason 표는 [drop reason 매핑](drop-reason.md)에 있다.

### 3단계 — 발생 시점 정밀 확인

counter rate는 1분 윈도우 평균이라 burst가 정확히 언제 발생했는지 흐려진다. `netobs_drop_last_timestamp_seconds{...5-tuple...}`로 해당 flow의 가장 최근 drop 발생 시각을 unix seconds로 직접 읽고, `time() - netobs_drop_last_timestamp_seconds{...}`로 마지막 drop 이후 경과를 산정한다. 경과가 짧으면 현재 진행 중인 burst이고 길면 과거 사건이라 alert 노이즈와 실시간 사건을 구분할 수 있다.

### 4단계 — 동시 신호 cross-reference

burst 시점의 다음 메트릭을 같은 시간대에 확인한다.

- `gpuobs_device_pcie_rx_bytes_per_second` 와 `gpuobs_device_pcie_tx_bytes_per_second`: GPU 노드의 PCIe 포화 여부
- `pod:cpu_throttle_score:5m`: src_pod의 cpu 압박
- `pod:memory_pressure_score:5m`: src_pod의 메모리 압박
- `correlation_noisy_neighbor_score{victim_pod=$src_pod}`: src_pod가 다른 워크로드의 영향을 받는지

### 5단계 — 합성 부하 검증

drop이 자연 발생이라면 `workload-injector`(#52)로 같은 src_pod에 합성 부하를 추가해 burst 패턴이 재현되는지 확인한다. 예시 매니페스트는 `correlation-stress` namespace의 `victim` pod를 대상으로 하므로, 적용하기 전에 `TARGET_NAMESPACE`와 `TARGET_POD`를 진단 대상으로 바꾼다.

```sh
kubectl apply -f test/injector-examples/network.yaml  # network 부하 inject 후 burst 재현 확인
```

## 문제 해결

- **`netobs_drop_events_flow_total` 가 비어 있음**: `NETOBS_DROP_FLOW_ALLOW_NAMESPACES` 가 비어 있음. allow-list 등록 후 DaemonSet rollout 필요
- **burst alert가 1분 이상 지속돼도 발화 안 함**: drop rate가 10/s 임계 미만이거나 sustain 시간이 alert rule의 `for: 1m` 조건을 만족하지 않음. 합성 시나리오로 검증하려면 iptables `-A FORWARD -d <pod_ip> -j DROP`으로 1분 이상 sustained drop 발생
- **`0.0.0.0` 또는 빈 IP를 기대한 5-tuple series가 보이지 않음**: 정상 동작. `DropFlowGuard`가 socket bind 전 drop의 5-tuple을 등록 단계에서 거부하므로 해당 series는 `netobs_drop_events_flow_total`에 나타나지 않음
- **allow-list에 있는 namespace인데 새 flow가 보이지 않음**: flow 수가 `NETOBS_DROP_FLOW_MAX_ACTIVE`에 도달해 거부된 경우. `netobs_flow_guard_rejected_total{guard="drop_flow"}`의 증가를 확인
- **protocol 라벨이 `unknown`**: TCP와 UDP 외의 protocol. `protocol` 라벨 값은 `TCP`, `UDP`, `unknown` 세 가지

## 비목표

- conntrack table dump의 자동 통합은 다루지 않는다
- drop 시점의 socket buffer 상태와 TCP 윈도우 추적은 다루지 않는다

IPv4와 IPv6 drop을 모두 수집하며 `ip_version` 라벨(`4` 또는 `6`)로 구분한다(#103).
