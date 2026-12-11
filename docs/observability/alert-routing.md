# Alert routing 운영 가이드

본 문서는 `deploy/rca-summarizer/base/alertmanagerconfig.yaml`의 AlertmanagerConfig `rca-summarizer`가 정의하는 route 구조와 선행 조건, 외부 채널 receiver를 추가하는 방법, 검증 절차를 정리한다. 현재 route는 자식 route가 없는 단일 route이고 receiver는 `rca-summarizer` webhook 하나다 (#234). Slack, SMTP, PagerDuty 같은 외부 채널은 연결돼 있지 않다.

## route 구조

`spec.route`는 다음 값으로 구성된다.

- matcher: `component=~"correlation|netobs|gpuobs|observability|cpu|memory|prometheus"`. 관측 rule이 부여하는 `component` 라벨로 대상을 골라 Watchdog 같은 스택 기본 alert를 제외한다. Alertmanager는 matcher 정규식이 라벨 값 전체와 일치하는지를 평가한다
- `groupBy: ["alertname"]`
- `groupWait: 15s`, `groupInterval: 1m`, `repeatInterval: 30m`
- receiver: `rca-summarizer`. `webhookConfigs`의 URL은 `http://rca-summarizer.ebpf-project.svc.cluster.local:9850/webhook`이고 `sendResolved: true`라 resolved 알림도 전달한다

severity나 component에 따라 갈라지는 자식 route는 없다. matcher에 일치한 alert는 모두 같은 시간 값으로 같은 receiver에 전달된다.

matcher는 라벨 값 전체와 비교하므로 `component`가 `*-capacity`(capacity-trends alert 4종), `*-anomaly`(resource-anomaly-spike alert 4종), `injector`(6종), `prometheus-capacity`(Prometheus 용량 warning 4종)인 alert 18종은 이 route와 일치하지 않아 어떤 receiver로도 전달되지 않는다. matcher에 들어 있는 `cpu`와 `memory`는 현재 어떤 alert도 쓰지 않는 값이다.

## group_by 정책

`groupBy`는 `alertname` 하나다. 같은 이름의 alert는 component, namespace, node가 달라도 한 그룹으로 묶여 한 번의 webhook 호출로 전달된다.

## 외부 채널 통합 시 receiver 추가 절차

외부 채널을 연결하려면 AlertmanagerConfig의 `spec.receivers`에 다음과 같은 항목을 추가한다. 실제 값은 Secret으로 분리해 주입한다.

### Slack incoming webhook 추가

```yaml
receivers:
  - name: slack-oncall
    slackConfigs:
      - apiURL:
          name: alertmanager-slack-secret
          key: oncall-webhook-url
        channel: "#oncall"
        sendResolved: true
        title: "[{{ .Status }}] {{ .GroupLabels.alertname }}"
        text: "{{ range .Alerts }}{{ .Annotations.description }}{{ end }}"
```

### SMTP email 추가

```yaml
receivers:
  - name: email-fallback
    emailConfigs:
      - to: oncall@example.com
        from: alertmanager@example.com
        smarthost: smtp.internal.example.com:587
        authUsername: alertmanager
        authPassword:
          name: alertmanager-smtp-secret
          key: password
        sendResolved: false
```

### PagerDuty integration 추가

```yaml
receivers:
  - name: pagerduty-critical
    pagerdutyConfigs:
      - routingKey:
          name: alertmanager-pagerduty-secret
          key: integration-key
        severity: critical
        description: "{{ .GroupLabels.alertname }} ({{ .CommonLabels.component }})"
```

receiver를 추가하는 것만으로는 alert가 전달되지 않는다. route가 그 receiver를 가리켜야 하는데 현재 `spec.route.receiver`는 `rca-summarizer` 하나만 가리킨다. 외부 채널로 보내는 route는 매니페스트에 아직 없으므로 채널을 연결할 때 route 구성을 함께 정한다.

## kube-prometheus-stack Alertmanager 의 픽업 흐름

kube-prometheus-stack의 Alertmanager CR은 `alertmanagerConfigSelector: {}`라서 본 AlertmanagerConfig를 자동으로 선택하고, operator가 그 내용을 Alertmanager 설정에 병합한다.

선행 조건이 하나 있다. AlertmanagerConfig는 기본 전략(`OnNamespace`)에서 자기 namespace와 일치하는 alert만 받도록 namespace matcher가 강제된다. 관측 alert의 `namespace` 라벨은 victim pod의 namespace를 따르거나 아예 없어서 이 matcher와 일치하지 않고, 그대로 두면 alert가 전달되지 않는다. 그래서 Alertmanager CR에 `alertmanagerConfigMatcherStrategy`를 `None`으로 한 번 적용해야 한다.

```sh
kubectl -n monitoring patch alertmanager kube-prometheus-stack-alertmanager \
  --type merge -p '{"spec":{"alertmanagerConfigMatcherStrategy":{"type":"None"}}}'
```

AlertmanagerConfig를 바꾼 뒤 반영 여부는 `kubectl logs -n monitoring alertmanager-kube-prometheus-stack-alertmanager-0 -c alertmanager`의 reload 로그로 확인한다.

## dev cluster 검증 절차

route 반영 여부는 외부 채널 없이 다음 3단계로 확인할 수 있다.

### 1. CRD 등록 확인

```sh
kubectl get alertmanagerconfig -n ebpf-project rca-summarizer
```

### 2. Alertmanager API 의 configYAML 정합 확인

```sh
ALERTMGR_IP=$(kubectl get svc -n monitoring kube-prometheus-stack-alertmanager -o jsonpath='{.spec.clusterIP}')
curl -sf "http://${ALERTMGR_IP}:9093/api/v2/status" \
  | python3 -c 'import sys, json; print(json.load(sys.stdin)["config"]["original"])' \
  | grep -EA 20 'ebpf-project[/-]rca-summarizer[/-]rca-summarizer'
```

응답에 `rca-summarizer` receiver를 가리키는 route와 위 `component` matcher, `group_by`, 시간 값이 보여야 한다. webhook URL은 응답에서 가려지므로 receiver 이름으로 찾는다. receiver 이름의 구분자는 prometheus-operator 버전에 따라 slash 또는 hyphen이라 `[/-]`로 두 형식을 모두 받는다.

### 3. 합성 alert payload dry-run 매칭

```sh
amtool config routes test --config.file=<(curl -s "http://${ALERTMGR_IP}:9093/api/v2/status" | python3 -c "import sys,json; print(json.load(sys.stdin)['config']['original'])") \
  severity=critical component=correlation namespace=ebpf-project
```

위 라벨 셋은 `component=correlation`이 matcher에 일치하므로 `rca-summarizer` receiver가 출력돼야 한다. `component` 값을 바꿔 가며 matcher 일치 여부를 확인한다.

`test/perf/alert-routing/verify.sh`는 예전 4분기 구조를 전제로 작성돼 있다. 2차 가드가 찾는 `component=~".*-capacity"`와 `component=~".*-anomaly"` matcher가 현재 매니페스트에 없으므로 현재 구성의 검증에는 위 절차를 쓴다.

## 문제 해결

- alert가 webhook에 도달하지 않음: alert의 `component` 라벨 값이 matcher 정규식과 전체 일치하는지 먼저 확인한다. 이어서 `kubectl describe alertmanagerconfig -n ebpf-project rca-summarizer`로 spec을 확인하고, `kubectl -n monitoring get alertmanager kube-prometheus-stack-alertmanager -o jsonpath='{.spec.alertmanagerConfigMatcherStrategy}'`로 선행 조건이 적용됐는지 확인한다. reload 오류는 `kubectl logs -n monitoring alertmanager-kube-prometheus-stack-alertmanager-0 -c config-reloader`에서 본다
- 알림 주기가 매니페스트 값과 다름: 변경이 아직 반영되지 않았을 수 있다. 위 검증 2의 응답에서 실제 적용된 `group_wait`, `group_interval`, `repeat_interval`을 확인한다
- alert가 Slack, Email, PagerDuty로 가지 않음: 외부 채널 receiver와 route가 없으므로 정상이다. matcher에 일치한 alert는 `rca-summarizer` webhook으로만 전달된다
