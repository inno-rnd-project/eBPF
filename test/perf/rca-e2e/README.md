# rca-e2e 검증 시나리오

이슈 #71 수용 조건 2번 (workload-injector cpu kind 발화 시 dominant_dimension 이 cpu 로 식별)
의 자동화된 e2e 검증이다. dev cluster 한정으로 사용하며 prod 에서는 실행하지 않는다.

## 사전 조건

- dev cluster 의 `rca-summarizer` Deployment 가 ready 상태
- `correlation-exporter`, `netobs-agent`, `gpuobs-agent` Deployment / DaemonSet 가 ready
- `cpu-throttle.yaml`이 지정한 `workload-injector:0.4.8` 이미지가 dev 노드에 로컬로 있음 (imagePullPolicy=Never). 다른 태그의 이미지를 쓰려면 `cpu-throttle.yaml`의 `image`를 그 태그로 고친다
- `correlation-stress` namespace 의 `victim` pod 가 존재
- 본 스크립트 실행 호스트가 dev cluster 의 Service CIDR 에 routable (kubectl 컨텍스트가 dev 를 가리키는 control plane 또는 worker 노드)

## 실행

```sh
./verify.sh
```

본 스크립트는 cpu kind 부하 인가 후 최대 360 초 (15 초 간격 polling) 안에
`GPUIdleWithCPUThrottle` alert 에 대한 RCA 요약 응답의 `dominant_dimension` 필드가 `cpu` 인지
확인한다. 임계값은 `RCA_E2E_TIMEOUT` env로 바꿀 수 있다. 이어서 같은 응답의
`confidence_score`가 0-1 범위인지, `/metrics`에 `rca_summary_confidence_score` 시리즈가 있는지
확인한다 (#122). 스크립트는 성공과 실패에 관계없이 종료할 때 injector Job을 삭제한다.

## 종료 코드

- 0: 검증 통과
- 1: 검증 실패 (응답 timeout, dominant_dimension mismatch, rca-summarizer unreachable 등)
