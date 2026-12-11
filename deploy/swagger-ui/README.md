# deploy/swagger-ui

자체 dashboard용 REST API layer의 Swagger UI 진입점이다(#100). `swaggerapi/swagger-ui` 공식 image의 `URLS` 환경 변수로 correlation-exporter의 `/api/v1/swagger.json` spec을 등록한다. netobs-agent와 gpuobs-agent의 REST API는 미사용 scaffold라 #171에서 제거했고 REST API는 소비처(injector)가 있는 correlation-exporter만 유지하므로, 본 UI에 등록된 spec도 correlation 하나다. rca-summarizer는 `/rca` endpoint만 제공하므로 포함하지 않는다.

## 적용

```sh
kubectl apply -k deploy/swagger-ui/
```

## 접속 방법

### 접근 범위

Service `swagger-ui`는 `type: ClusterIP`이고 port는 8080이다. NetworkPolicy는 8080으로 들어오는 접근을 같은 namespace의 pod와 `observability.netobs/api-consumer: "true"` 라벨이 붙은 namespace에만 허용한다. 등록된 spec 주소는 Service 숏네임(`http://correlation-exporter:9830/api/v1/swagger.json`)이므로, UI가 spec을 불러오려면 이 이름을 해석할 수 있어야 한다.

### port-forward 접근 (한계 있음)

`kubectl port-forward`로 로컬 브라우저에서 접속하면 UI 화면은 표시되지만 spec은 불러오지 못한다. 로컬 환경은 cluster 내부 Service 이름을 해석할 수 없기 때문이다.

```sh
kubectl port-forward -n ebpf-project svc/swagger-ui 8080:8080
# 브라우저로 http://localhost:8080 접속하면 swagger UI 자체는 표시되지만
# spec 주소(cluster 내부 Service 이름)를 해석하지 못해 swagger.json 로드 실패
```

로컬에서 spec까지 보려면 아래의 correlation-exporter 자체 Swagger UI를 쓴다.

## correlation-exporter 자체 Swagger UI

correlation-exporter는 자체 Swagger UI를 `/api/v1/swagger/`로 제공한다. 이 UI는 같은 주소의 `/api/v1/swagger.json`을 쓰므로 port-forward만으로 spec까지 볼 수 있다.

```sh
kubectl port-forward -n ebpf-project svc/correlation-exporter 9830:9830
# 브라우저로 http://localhost:9830/api/v1/swagger/ 접속
```

## URLS 환경 변수 형식

`URLS` 는 swagger-ui 의 multi-spec dropdown source 다. JSON 배열로 각 spec 의 `url` 과 `name` 을 지정한다. 동일 namespace 의 Service 숏네임 으로 접근해 namespace 하드코딩을 회피한다.

```json
[
  {"url":"http://correlation-exporter:9830/api/v1/swagger.json","name":"correlation"}
]
```

신규 agent 의 API 합류 시 본 배열에 1 항목 추가만으로 통합된다. 본 swagger-ui Pod 가 ebpf-project 외 다른 namespace 로 배포 되어도 동일 namespace 의 agent Service 를 가리키므로 별도 수정 불필요.
