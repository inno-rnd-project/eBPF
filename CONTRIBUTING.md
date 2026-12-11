# 기여 가이드

이 문서는 코드/문서 기여 시 따라야 할 컨벤션과 절차를 정리한 것이며, 프로젝트의 기존 파일들이 해당 규칙의 기준 예시이다.

## 작성 언어

커밋 메시지, 이슈 본문, PR 설명, README/문서, 코드 주석 등 프로젝트의 텍스트 산출물은 **한국어를 기본 언어**로 사용한다. 영문으로 작성된 기여도 수용하지만 메인테이너가 한국어로의 변환을 요청할 수 있으며, 함수명/설정 키/약어 등 기술 식별자는 가능한 한 영문을 유지한다.

한국어 작성 시에는 다음 규칙을 따른다.

- 완결된 문장 형태로 작성할 때는 `~한다` / `~이다` 종결어미를 사용하고, 문장을 잘게 쪼개지 않도록 쉼표와 연결어미(`~하며`, `~하고` 등)로 자연스럽게 이어 쓴다
- 불릿(`-`)으로 항목을 구분할 때는 마침표를 붙이지 않으며, 단순 항목/구성 요소 나열은 명사형 어미(예: "~ 확인", "~ 검증", "~ 처리")를, 동작 규칙이나 행동 지침 서술은 `~한다` 종결을 사용한다
- 기술 용어는 원문을 유지하며, 필요 시 괄호로 한국어 부연을 덧붙인다
- 조사는 앞말에 붙여 쓰며, 영문, 코드, 괄호 뒤에서도 붙인다 (예: `flow의`, `` `node`를 ``, `(#412)에서`)
- 어미와 접사를 띄우지 않는다 (예: `추가한다`, `적용되어`, `안정적으로`)
- 숫자와 단위는 붙여 쓴다 (예: `5분`, `9종`)

## 문서 작성 규칙

`README.md`, `docs/`, 각 디렉터리의 `README.md`는 다음 형식을 따른다. 이미 있는 문서가 기준 예시이다.

### 파일과 제목

- 영역별 문서는 `docs/<영역>/<주제>.md`에 두고, 파일 이름은 소문자와 하이픈으로 쓴다
- 문서를 추가하면 `docs/ONBOARDING.md`의 영역별 색인에 한 줄을 더한다
- alert annotation, dashboard link, 코드 주석이 문서 경로와 절 제목(anchor)을 가리키므로, 파일 이름이나 절 제목을 바꿀 때는 `git grep`으로 참조를 찾아 함께 고친다
- 문서 제목(H1)에는 이슈 번호를 붙이지 않고, 운영 절차를 다루는 문서는 "… 운영 가이드"로 끝낸다
- alert 대응 절차의 소제목은 alert 이름만 쓴다 (예: `### InjectorStuck`). alert의 `runbook_url`이 이 anchor를 가리킨다

### 절 이름

같은 뜻의 절은 다음 이름으로 쓴다.

| 절 | 다루는 내용 |
|---|---|
| `메트릭 카탈로그` | 문서가 다루는 메트릭의 이름, 라벨, 의미 (alert를 함께 실으면 `메트릭과 alert 카탈로그`) |
| `카디널리티 분석` | 시리즈 수의 계산 근거와 상한 |
| `검증` | 동작을 확인하는 절차와 회귀 가드 |
| `문제 해결` | 증상별 원인과 대응 |
| `한계` | 측정하지 못하는 범위와 알려진 오차 |
| `비목표` | 문서의 기능이 의도적으로 다루지 않는 범위 |

`test/` 아래 검증 스크립트의 README는 `사전 조건`, `시나리오 개요`, `실행`, `종료 코드`, `환경 변수`, `실패 시 진단` 순서를 기본으로 한다.

### 내용

- 문서는 현재 동작을 서술한다. PR 설명에 쓰는 "본 PR", "follow-up 예정" 같은 시점 표현은 쓰지 않으며, 변경 이력은 본문에서 괄호 안 이슈 번호(`(#412)`)로만 남긴다
- 메트릭 이름, 라벨, 임계값, 기본값은 코드와 배포 매니페스트가 기준이다. 코드를 바꾸는 PR은 그 값을 적은 문서를 함께 고친다
- cause, alert, dashboard, endpoint의 개수처럼 자주 바뀌는 값은 한 문서에만 적고 다른 문서는 그 문서를 링크한다
- 코드 블록에는 언어를 표시한다. 셸 명령은 `sh`, 명령 출력과 수식은 `text`를 쓴다
- 나열은 쉼표로 하며, "A와 B와 C와 D"처럼 `와`/`과`를 거듭 잇지 않는다

## 개발 환경

이 프로젝트는 Linux 커널 eBPF 프로그램과 Go 에이전트로 구성되므로, 다음 도구가 준비되어야 한다.

- Go 1.24 이상
- clang (BPF 컴파일)
- bpftool (`vmlinux.h` 생성)
- BTF가 활성화된 Linux 커널 (기능별 최소 버전은 [docs/deploy/kernel-matrix.md](docs/deploy/kernel-matrix.md) 참고)
- Docker 및 Kubernetes 클러스터 (배포 검증 시)

의존성 초기 설정과 빌드는 `Makefile`에 정리되어 있다. `make build-all`은 `go fmt`, BPF 코드 재생성, 전체 Go 바이너리 빌드를 한 번에 수행하고, `make test`는 단위 테스트를, `make lint`는 golangci-lint를 실행한다.

## 커밋 메시지 규약

커밋 메시지는 [Conventional Commits](https://www.conventionalcommits.org/) 형식을 따른다. 헤더는 `type(scope): subject` 구조이며, 한 커밋이 여러 영역에 걸치면 scope를 생략할 수 있다. 주로 쓰는 scope는 컴포넌트(`netobs`, `gpuobs`, `correlation`, `injector`, `rca`), 관측 자원(`observability`, `dashboards`), 공용 코드(`apicommon`, `api`), 배포(`deploy`), 릴리스(`release`) 등이다.

사용하는 type은 다음과 같다.

- `feat`: 새 기능 추가
- `fix`: 버그 수정 또는 동작 보정
- `refactor`: 동작 변화 없는 구조 개선
- `docs`: 문서 변경
- `build`: 빌드, 이미지 관련
- `test`: 테스트 추가/수정
- `perf`: 동작 변화 없는 성능 개선
- `style`: 동작과 의미 변화 없는 표기 정리
- `chore`: 릴리스 버전 갱신 등 그 밖의 관리 작업
- `ci`: CI 워크플로 변경

subject는 무엇이 바뀌었는지 요약한 한국어 문장 또는 구로 쓰며, 마침표 없이 끝낸다. 본문에는 변경 이유와 배경을 `~한다` 종결로 이어서 서술하고, 파일 단위의 세부 내역은 불릿으로 정리한다.

예시는 다음과 같다.

```text
fix(netobs): flow 캐시 메모리 주석 보정 및 이벤트 로그 기본값 비활성화

flow 캐시의 peak 메모리 주석을 실측 수치에 맞춰 보정하고, PrintEvents 설정의 기본값을 true에서 false로 변경한다. 기본 실행 시 stdout 로그가 과도하게 쏟아지지 않도록 한다.

- `internal/netobs/metadata/enricher.go`: peak 메모리 주석을 "~60MB"에서 "~200MB"로 수정
- `internal/netobs/config/config.go`: PrintEvents 기본값을 false로 변경
```

## Go 코드 컨벤션

`cmd/netobs-agent/main.go`와 `internal/` 하위 패키지들이 기준 예시이다. 스타일은 `gofmt` 출력을 기본으로 하며, `make build-all`과 각 `build-*` 타깃에 `go fmt`가 포함되어 있다.

### 패키지와 디렉터리 구조

- 바이너리 진입점은 `cmd/<binary-name>/main.go`에 둔다
- 에이전트 전용 구현은 `internal/<agent>/<domain>/`에 도메인별 패키지로 분리한다 (예: netobs는 `internal/netobs/{metadata,ebpf,config,drop,flow,metrics,types}`, gpuobs는 `internal/gpuobs/{collector,nvml,cuda,config,metrics,types}`)
- 에이전트 무관 공용 인프라는 `internal/<domain>/`에 둔다 (예: `internal/server` HTTP 핸들러, `internal/kube` pod 식별, `internal/apicommon` REST 공통 처리)
- 에이전트가 아닌 컴포넌트는 `internal/<component>/`에 둔다 (예: `internal/correlation`, `internal/injector`, `internal/rca`)
- 패키지명은 디렉터리명과 일치시키며, 외부 라이브러리와 충돌하는 경우에만 import 시점에서 alias를 준다 (예: `ebpfx "netobs/internal/netobs/ebpf"`)

### Import 그룹

`import` 블록은 stdlib, 외부 라이브러리, 프로젝트 내부 순서로 **빈 줄로 구분된 세 그룹**으로 쓴다. 이 순서는 `goimports`, `gci` 등 Go 표준 포맷터의 기본과 일치하며, 들여쓰기는 gofmt가 출력하는 **탭**을 그대로 사용한다.

```go
import (
	"context"
	"errors"
	"log"

	"github.com/prometheus/client_golang/prometheus"

	"netobs/internal/netobs/config"
	"netobs/internal/netobs/metadata"
)
```

### 네이밍과 식별자

- 외부로 노출되는 타입, 함수, 상수는 `PascalCase`로 쓴다
- 패키지 내부 식별자는 `camelCase`로 쓴다
- 의미 있는 축약이 아닌 이상 1~2글자 변수는 지양한다
- Kubernetes/eBPF 도메인 용어는 원문을 유지한다 (예: `PodIdentity`, `CgroupID`, `SkbIif`)

### 에러 처리

- 에러는 호출 경로 위로 전달하는 것을 기본으로 하며, `main()`에서만 `log.Fatalf`로 종료한다
- 라이브러리성 패키지 내부에서는 `log.Fatal*` 호출을 피하고 에러를 반환한다
- 래핑이 필요하면 `fmt.Errorf("context: %w", err)` 또는 `fmt.Errorf("context: %v", err)`를 사용한다
- 사용자 상호작용과 무관한 예외 상황은 `log.Printf`로 남긴다

### 동시성

- 공유 상태 접근은 `sync.RWMutex` + `defer r.mu.RUnlock()` 패턴을 기본으로 한다
- 단순 플래그는 `atomic.Bool` 등 원자 타입을 쓰고, 세터가 startup 시점에만 호출되는 경우 그 조건을 주석으로 명시한다
- 종료 경로는 `context.Context`를 통해 전파하고, goroutine은 `ctx.Done()` 또는 채널 close를 종료 신호로 삼는다

### 설정과 튜닝 값

- 튜닝 가능한 값은 패키지 상수가 아니라 **struct field**로 두고 생성자에서 기본값을 초기화한다 (예: `flowRotateEvery`, `flowMaxCurrent`)
- 외부에서 조정이 필요한 값은 `internal/netobs/config`의 `Config` 구조체 필드로 노출하고, env와 CLI flag 양쪽에서 받을 수 있게 한다
- 기본 동작은 "조용하고 안전한 쪽"을 고르되, 구체 기본값은 코드와 배포 매니페스트, README의 Configuration 표가 단일 진실원으로 일치하도록 유지한다

### 주석

- 한국어 주석을 기본으로 하며, exported 식별자에 대한 godoc은 필요 시 한국어로 작성한다
- 주석은 "무엇을"이 아닌 "왜"를 설명하는 것을 우선으로 한다
- 수치/상한 등 구체 값을 주석에 적을 때는 계산 근거를 함께 남긴다 (예: `flowCacheEntry ~1KB × 100,000 × 2 ≈ ~200MB`)

## C / eBPF 코드 컨벤션

`bpf/common.h`, `bpf/netlat.bpf.c`가 기준 예시이다.

### 파일 구조와 헤더

- 첫 블록은 프로젝트 내부 헤더(`vmlinux.h`, `common.h`), 이어서 `<bpf/...>` 헤더를 빈 줄로 구분해 include한다
- 라이선스는 BPF 로더가 요구하므로 반드시 명시한다: `char LICENSE[] SEC("license") = "GPL";`
- struct 및 enum 공유 정의는 `bpf/common.h`에 두고, Go 쪽 `types.Event`와 필드 offset이 일치하도록 유지한다

### 맵과 섹션

- 맵 정의는 anonymous struct + `SEC(".maps")` 형식을 쓴다
- kprobe/kretprobe 프로그램은 `SEC("kprobe/<symbol>")` 형식으로 선언하고, 함수는 `BPF_KPROBE` / `BPF_KRETPROBE` 매크로로 감싼다
- 이벤트 전달은 ringbuf를 우선 사용한다

### 커널 필드 접근

- 커널 구조체 필드는 `BPF_CORE_READ(obj, field.path)`로 읽어 CO-RE relocation 적용을 받는다
- 같은 파일 내에서 필드 접근 방식은 일관성을 우선한다 (예: `__sk_common.skc_*` 필드는 모두 `BPF_CORE_READ`로 통일)
- helper 함수(`bpf_*`)는 런타임 서비스 성격(현재 pid/cgroup, 시간, 맵 통신 등)에 한해 사용한다

### 들여쓰기와 코드 스타일

- 4 스페이스 들여쓰기를 쓴다
- 반복되는 필드 읽기는 `static __always_inline` 헬퍼로 묶어 재사용한다
- 주석은 한국어를 기본으로 하며, kernel ABI나 비정상 동작에 대한 배경은 주석으로 명시한다

## Kubernetes 배포 자원

각 에이전트의 배포 자원은 `deploy/<agent-domain>/{base,overlays}/` Kustomize 구조를 따른다 (예: netobs는 `deploy/netobs/{base,overlays}/`, gpuobs는 `deploy/gpuobs/{base,overlays}/`).

- 공통 자원은 에이전트 도메인별 `base/`에, 롤아웃 단계별 차이는 `overlays/<stage>/`에 patch로 둔다 (stage는 canary 성격의 `dev`와 fleet 성격의 `prod`로 나눈다)
- 에이전트 컨테이너는 `privileged: false`로 두고 모든 capability를 drop한 뒤 필요한 것만 추가한다. `hostPID`와 capability 목록은 eBPF 로딩과 pod 귀속에 필요한 최소 조합이므로, 바꿀 때는 [docs/deploy/kernel-matrix.md](docs/deploy/kernel-matrix.md)의 판정 절차를 따른다
- 프로덕션 overlay에서는 `accelerator`/`observability.netobs/*` 라벨 등으로 대상 노드가 제한되어 있는지 확인한다
- 새 env 변수를 추가할 때는 해당 에이전트의 `internal/<agent>/config/config.go`, `deploy/<agent>/base/daemonset.yaml`, `README.md`의 Configuration 표를 함께 갱신한다

## 버전 관리

버전은 프로젝트 루트의 `VERSION` 파일을 단일 진실원(single source of truth)으로 사용한다.

- 버전은 `make bump`으로만 증가시키며, 이 명령은 `VERSION`과 `deploy/*/overlays/*/kustomization.yaml`의 image tag를 함께 갱신한다
- 버전 변경은 별도 커밋으로 분리하고, 메시지는 `chore(release): X.Y.Z bump` 형식을 유지한다

## Pull Request 절차

- 브랜치는 `feature/<topic>` 또는 `fix/<topic>` 형식으로 이름을 정한다
- PR 전에 `make build-all`로 `go fmt`와 빌드 통과 여부를, `make test`로 단위 테스트 통과 여부를 확인한다
- PR 본문에는 변경 목적, 주요 설계 결정, 운영 영향(메모리/카디널리티/최소 커널 등)을 한국어로 기술하고, 리뷰어가 이해할 수 있도록 배경을 충분히 제공한다
- 자동 코드 리뷰(Copilot, Gemini 등)의 지적에 대응할 때는 현재 코드 맥락과 규모에 맞춰 타당성을 검토한 뒤 수용/기각 근거를 PR 코멘트로 남긴다

## AI Assistant 활용

본 프로젝트는 AI Assistant 활용을 적극적으로 권장하며, 이슈사항 발생 시에는 인간의 적극적인 개입 및 해결을 원칙으로 한다.
