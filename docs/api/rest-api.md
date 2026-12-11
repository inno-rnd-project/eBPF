# REST API layer 운영 가이드

자체 dashboard용 REST API layer의 운영 가이드다(#100). `correlation-exporter`가 분석 결과를 JSON endpoint로 노출해 자체 dashboard가 Prometheus query 없이 데이터를 쓸 수 있게 하고, `rca-summarizer`가 `/rca` 요약을 제공한다. netobs-agent와 gpuobs-agent의 REST API는 소비처가 없어 제거했다(#171). 두 agent의 관측값은 Prometheus 스크랩(`/metrics`)으로 수집하고, flow, drop, GPU 관련 REST endpoint는 correlation-exporter가 제공한다.

memory와 cpu 사용량 필드의 단위·분모 규약과 기존 필드 매핑은 [usage-units.md](usage-units.md)를 따르고(#382), pod 식별자 필드의 분리·결합 표현 규약과 API별 매핑은 [pod-identity.md](pod-identity.md)를 따른다(#383).

## 사용 시나리오

운영자가 자체 dashboard에서 다음 3단계로 데이터를 활용한다.

- 1단계 API 탐색: correlation-exporter의 자체 Swagger UI(`/api/v1/swagger/`) 또는 통합 Swagger UI(`deploy/swagger-ui/`)에서 endpoint, query parameter, 응답 schema 확인
- 2단계 데이터 조회: curl 또는 HTTP client로 endpoint 호출. 목록 크기는 `limit`으로 조절(endpoint별 차이는 아래 "pagination 표준" 참고)
- 3단계 dashboard 시각화: JSON 응답을 자체 dashboard의 그래프와 표로 변환

## endpoint 일람

correlation-exporter의 endpoint 목록과 분류 태그는 [coverage.md](coverage.md)의 "분류 태그 9종" 표가 기준이다. 본 문서는 목록을 반복하지 않는다.

| Agent | Endpoint | 용도 |
|---|---|---|
| `correlation-exporter` | `/api/v1/*` ([coverage.md](coverage.md) 참고) | 간섭 분석, 네트워크, GPU, 인벤토리 등 분석 결과 조회 |
| `rca-summarizer` | `/rca?alert=<name>` | alert별 RCA 요약(#71). correlation-exporter의 `/api/v1/rca`가 이를 프록시한다 |

## Swagger UI 접근

REST API는 correlation-exporter만 제공하므로 Swagger UI에 등록된 spec도 correlation 하나다.

```sh
# correlation-exporter 자체 Swagger UI
kubectl port-forward -n ebpf-project svc/correlation-exporter 9830:9830
# 브라우저로 http://localhost:9830/api/v1/swagger/ 접속

# 통합 진입점 (deploy/swagger-ui/ Pod, correlation spec 단일 등록)
kubectl apply -k deploy/swagger-ui/
kubectl port-forward -n ebpf-project svc/swagger-ui 8080:8080
# 브라우저로 http://localhost:8080 접속
```

통합 진입점의 spec 주소는 cluster 내부 Service 이름(`http://correlation-exporter:9830/api/v1/swagger.json`)이다. `/api/v1/swagger.json`에는 CORS 헤더가 붙지 않아 다른 출처인 통합 UI에서는 브라우저가 spec 응답을 막으므로, 현재는 correlation-exporter 자체 Swagger UI를 쓴다. 자세한 내용은 [deploy/swagger-ui/README.md](../../deploy/swagger-ui/README.md)를 따른다.

## 응답 표준

### 200 OK (list endpoint)

`/api/v1/noisy-neighbor` 응답의 예시이며 item의 일부 필드만 적었다. 전체 필드는 Swagger UI의 schema를 따른다.

```json
{
  "items": [
    {
      "victim": {"namespace": "ns-a", "pod": "victim-1", "pod_uid": "uid-1"},
      "suspect": {"namespace": "ns-b", "pod": "suspect-1", "pod_uid": "uid-2"},
      "dimension": "cpu",
      "rank": 1,
      "score": 0.85,
      "lag_steps": 0
    }
  ],
  "page": {
    "limit": 100,
    "offset": 0,
    "total": 1
  }
}
```

### 400 Bad Request

```json
{
  "error": {
    "code": "invalid_dimension",
    "message": "dimension 은 cpu / memory / network / gpu 중 하나여야 합니다"
  }
}
```

## pagination 표준

목록 크기를 조절하는 방식은 endpoint에 따라 세 가지다. 아래에 없는 endpoint에는 `limit`과 `offset` 파라미터가 없다.

### limit과 offset (`apicommon.ParsePagination`)

`/api/v1/noisy-neighbor`, `/api/v1/cross-node-interference`, `/api/v1/service-impact`, `/api/v1/cross-level` 네 endpoint에 적용된다.

- `limit`은 기본 100, 최대 1000이다. 0 이하이거나 정수가 아니면 기본값을 쓰고, 1000을 넘으면 1000으로 줄인다
- `offset`은 기본 0이다. 음수이거나 정수가 아니면 0을 쓴다
- 응답의 `page.total`은 필터 적용 후 전체 결과 개수다. 클라이언트는 `(offset + limit) >= total`이면 다음 페이지가 없다고 판단한다

### 상위 N개 limit (`apicommon.ParseLimit`)

`offset` 없이 상위 N개만 돌려준다. `limit`이 0 이하이면 기본값을 쓰고, 상한을 넘으면 상한으로 줄이며, 정수가 아니면 400(`invalid_limit`)을 돌려준다.

| endpoint | 기본 | 상한 |
|---|---|---|
| `/api/v1/pressure` | 10 | 100 |
| `/api/v1/latency-breakdown` | 10 | 100 |
| `/api/v1/gpu-idle` (`scope=pod`일 때) | 10 | 100 |
| `/api/v1/gpu-rca` | 10 | 50 |
| `/api/v1/drops` | 20 | 100 |
| `/api/v1/events` | 20 | 50 |
| `/api/v1/memory` | 30 | 200 |
| `/api/v1/flows` | 50 | 200 |
| `/api/v1/incidents` | 50 | 200 |
| `/api/v1/bandwidth` | 50 | 500 |

### 선택 적용 limit과 offset

`/api/v1/nodes`, `/api/v1/pods`, `/api/v1/node-map`은 `limit`과 `offset`을 둘 다 생략하면 전체 목록을 돌려준다. 하나라도 지정하면 그 구간만 돌려주고, `limit`의 상한은 10000이다. `limit`이 양의 정수가 아니거나 `offset`이 0 이상의 정수가 아니면 400(`invalid_page`)을 돌려준다. 이 세 endpoint의 `limit`과 `offset`은 현재 Swagger 스펙에 실려 있지 않으므로 Swagger UI에는 나타나지 않는다.

## 자체 dashboard 활용 예시

호출하는 쪽은 [coverage.md](coverage.md)의 "접근 제어" 절이 정한 허용 출처에 있어야 한다.

### curl

```sh
curl 'http://correlation-exporter.ebpf-project.svc.cluster.local:9830/api/v1/noisy-neighbor?dimension=gpu&limit=10'
```

### Python httpx

```python
import httpx

base = "http://correlation-exporter.ebpf-project.svc.cluster.local:9830"
resp = httpx.get(f"{base}/api/v1/noisy-neighbor", params={"dimension": "gpu", "limit": 10})
data = resp.json()
for item in data["items"]:
    print(item["victim"]["pod"], item["suspect"]["pod"], item["score"])
```

### JavaScript fetch

```javascript
const base = "http://correlation-exporter.ebpf-project.svc.cluster.local:9830";
const params = new URLSearchParams({dimension: "gpu", limit: 10});
const resp = await fetch(`${base}/api/v1/noisy-neighbor?${params}`);
const data = await resp.json();
data.items.forEach(item => {
  console.log(item.victim.pod, item.suspect.pod, item.score);
});
```

## 후속 endpoint 추가 시 체크리스트

신규 endpoint를 추가할 때 다음 절차를 따른다.

- `internal/correlation/api/`에 핸들러 함수 추가(swaggo 주석과 `@Tags` 포함)
- 입력 validation과 목록 크기 처리 적용(위 "pagination 표준"의 `apicommon.ParsePagination` 또는 `apicommon.ParseLimit`)
- `limit`과 `offset`을 쓰는 목록 응답 schema는 `<Domain>ListResponse` 형태로 정의(`items`와 `page`)
- 에러 응답은 `ErrorResponse` 표준 사용
- `make swag-init`과 `make swag-merge`를 실행해 임베디드 스펙과 `docs/api/openapi.yaml` 재생성(`make check-swagger-drift`가 누락을 감지)
- [coverage.md](coverage.md)의 "분류 태그 9종" 표에 endpoint 추가
- `deploy/swagger-ui/deployment.yaml`의 `URLS` 환경 변수는 새 agent가 REST API를 제공할 때만 변경

## 비목표

- WebSocket 실시간 streaming endpoint는 제공하지 않는다
- GraphQL endpoint는 제공하지 않고 REST JSON만 제공한다
- 인증과 인가는 없다. cluster 내부 통신을 전제로 하고 NetworkPolicy로 접근 출처를 제한한다([coverage.md](coverage.md)의 "접근 제어" 절). 외부에 노출하려면 별도 인증 수단이 필요하다
- 통합 OpenAPI YAML(`docs/api/openapi.yaml`)은 `make swag-merge`가 만드는 보조 산출물이다. cluster의 swagger-ui Pod는 이 파일이 아니라 correlation-exporter의 `/api/v1/swagger.json`을 참조한다
