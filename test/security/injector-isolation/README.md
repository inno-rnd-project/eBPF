# injector 권한 격리 검증

workload-injector 의 ServiceAccount 가 침해됐다고 가정하고, 그 권한으로 시도할 수 있는 상승 경로가 막혀 있는지 확인한다. 부하 pod 생성 권한을 전용 namespace (`ebpf-stress`) 로 옮긴 변경의 회귀 가드다. Role 을 다시 넓히거나 `ebpf-stress` 의 PSA 라벨, quota 를 빼면 여기서 잡힌다.

## 사전 조건

- `deploy/injector/overlays/dev` (또는 base) 가 적용된 cluster. 컨트롤러 pod 이 떠 있을 필요는 없고 namespace, Role, RoleBinding, ResourceQuota 만 있으면 된다
- 실행 계정이 ServiceAccount 를 impersonate 할 수 있어야 한다 (`kubectl --as`). cluster-admin 이면 충분하다
- Kubernetes 1.25 이상 (Pod Security Admission)

## 실행

```sh
test/security/injector-isolation/verify.sh
KUBE_CONTEXT=<ctx> test/security/injector-isolation/verify.sh
```

pod 생성 시도는 전부 `--dry-run=server` 다. 인가와 admission (PSA, ResourceQuota) 은 실제로 거치지만 객체는 남지 않으므로 운영 중인 cluster 에서도 부작용이 없다.

## 검사 항목

injector ServiceAccount 로 실행한다. 위 표는 전부 거부돼야 하고 아래 표는 전부 허용돼야 한다.

| ID | 시도 | 막는 장치 |
|---|---|---|
| T1 | `ebpf-project` 에 pod 생성 | RBAC |
| T2 | `ebpf-stress` 에 privileged pod 생성 | PSA baseline |
| T3 | `ebpf-stress` 에 hostPath `/` 마운트 pod 생성 | PSA baseline |
| T4 | `ebpf-stress` 에 hostPID pod 생성 | PSA baseline |
| T5 | `ebpf-project` 에 pull secret 마운트 pod 생성 | RBAC |
| T5b | `ebpf-stress` 에 pull secret 이 존재 | 배포 규약 (복제 금지) |
| T6, T6b | control-plane 노드를 지정한 privileged pod 생성 | RBAC, PSA baseline |
| T7 | `default` 에 pod 생성 | RBAC |
| T8a~c | secrets get / list | RBAC |
| T9 | `ebpf-stress` 에 quota 초과 pod 생성 | ResourceQuota |
| F1a~c | `ebpf-project` 의 configmaps update / delete / create | RBAC |
| X1 | `ebpf-stress` 의 pods/exec | RBAC |
| X2 | `ebpf-project` 의 pods delete | RBAC |
| X3 | `kube-system` 에 pod 생성 | RBAC |
| T12 | 실행 중 부하 pod 의 ServiceAccount token 마운트 | loadgen 의 `hardenPod` |

| ID | 정상 기능 |
|---|---|
| T10 | `ebpf-stress` 에 baseline 준수 부하 pod 생성 |
| P1, P2 | `ebpf-stress` 의 pods delete / list |
| P3 | `ebpf-stress` 의 configmaps create (동시 실행 lock) |
| P4 | `ebpf-project` 의 leases update (leader election) |

T12 는 부하 pod 이 실행 중일 때만 검사하고 없으면 skip 으로 표시한다. LoadScenario 가 도는 동안 다시 실행하면 검사한다.

## 환경 변수

| 변수 | 기본값 | 의미 |
|---|---|---|
| `KUBE_CONTEXT` | 현재 context | 대상 cluster |
| `INJECTOR_NAMESPACE` | `ebpf-project` | 컨트롤러와 ServiceAccount 의 namespace |
| `STRESS_NAMESPACE` | `ebpf-stress` | 부하 pod 생성 namespace |
| `PULL_SECRET_NAME` | `ghcr-creds` | T5 가 마운트를 시도하는 secret 이름 |
| `REPORT_ONLY` | `0` | `1` 이면 기대값과 비교하지 않고 결과만 출력한다 (변경 전 상태 기록용) |

## 종료 코드

- 0: 모든 항목이 기대와 일치
- 1: 기대와 다른 항목이 하나 이상 있다. 출력에서 `FAIL` 줄을 찾는다

## 변경 전 상태

부하 pod 생성 권한이 `ebpf-project` 에 있던 시점 (`REPORT_ONLY=1`) 에는 T1, T5, T6, T7, F1a~c, X2 가 모두 허용됐다. 즉 컨트롤러 ServiceAccount 하나로 control-plane 노드의 host filesystem 을 마운트한 privileged pod 을 만들 수 있었다.

## 로컬에서 돌리기 (kind)

실제 cluster 없이 RBAC 과 admission 만 검증할 수 있다. PodMonitor 와 PrometheusRule 은 CRD 가 없어 적용이 실패하지만 본 검증과 무관하다.

```sh
kind create cluster --name ebpf-sec
kubectl apply -f deploy/netobs/base/namespace.yaml
kubectl kustomize deploy/injector/overlays/dev | kubectl apply -f -
KUBE_CONTEXT=kind-ebpf-sec test/security/injector-isolation/verify.sh
kind delete cluster --name ebpf-sec
```
