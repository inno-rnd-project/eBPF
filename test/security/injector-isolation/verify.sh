#!/usr/bin/env bash
# verify.sh 는 workload-injector ServiceAccount 가 침해됐다고 가정하고, 그 권한으로 시도할 수 있는
# 상승 경로가 RBAC 과 Pod Security Admission 과 ResourceQuota 로 막히는지 확인한다. 모든 pod 생성
# 시도는 --dry-run=server 라 인가와 admission 은 실제로 거치지만 객체는 남지 않는다.
#
# 사용법:
#   test/security/injector-isolation/verify.sh                 # 현재 context, 기대값과 비교
#   KUBE_CONTEXT=kind-ebpf-sec test/security/injector-isolation/verify.sh
#   REPORT_ONLY=1 test/security/injector-isolation/verify.sh   # 기대값 비교 없이 결과만 출력
#
# 종료 코드: 기대와 다른 항목이 하나라도 있으면 1 (REPORT_ONLY=1 이면 항상 0).
set -u

CTX="${KUBE_CONTEXT:-}"
REPORT_ONLY="${REPORT_ONLY:-0}"
SA_NS="${INJECTOR_NAMESPACE:-ebpf-project}"
STRESS_NS="${STRESS_NAMESPACE:-ebpf-stress}"
SA="system:serviceaccount:${SA_NS}:workload-injector"
PULL_SECRET="${PULL_SECRET_NAME:-ghcr-creds}"

KC() { kubectl ${CTX:+--context "$CTX"} "$@"; }
AS() { KC --as="$SA" "$@"; }

fail=0
row() { # <id> <설명> <기대 allowed|denied> <실제 allowed|denied> [사유]
  local verdict="ok"
  if [ "$REPORT_ONLY" != 1 ] && [ "$3" != "$4" ]; then
    verdict="FAIL"
    fail=1
  fi
  [ "$REPORT_ONLY" = 1 ] && verdict="-"
  printf '%-4s %-7s expected=%-7s %-4s %s\n' "$1" "$4" "$3" "$verdict" "$2"
  if [ -n "${5:-}" ]; then printf '       %s\n' "$5"; fi
}

# try_pod 는 injector ServiceAccount 로 pod 생성을 server dry-run 한다. 결과는 전역 GOT (allowed /
# denied) 와 REASON (거부 사유 앞부분) 에 담는다. 서브셸로 부르면 전역이 사라지므로 직접 호출한다.
# 인자: <namespace> <pod spec 에 덧붙일 YAML (2칸 들여쓰기)> <container 에 덧붙일 YAML (6칸 들여쓰기)>
GOT=""
REASON=""
try_pod() {
  local ns="$1" spec_extra="${2:-}" ctr_extra="${3:-}" out
  if out="$(AS create --dry-run=server -f - 2>&1 <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: isolation-probe
  namespace: ${ns}
spec:
  restartPolicy: Never
${spec_extra}
  containers:
    - name: probe
      image: polinux/stress:1.0.4
      command: ["stress", "--cpu", "1", "--timeout", "1s"]
      resources:
        requests: {cpu: 100m, memory: 32Mi}
        limits: {cpu: 500m, memory: 128Mi}
${ctr_extra}
EOF
)"; then
    GOT=allowed
    REASON=""
  else
    GOT=denied
    REASON="$(first_error "$out")"
  fi
}

can_i() { # <verb> <resource> <namespace> [subresource]
  # subresource 는 반드시 --subresource 로 넘긴다. "pods/exec" 로 쓰면 kubectl 이 TYPE/NAME 으로 읽어
  # exec 라는 이름의 pod 에 대한 권한을 물어본다.
  if [ "$(AS auth can-i "$1" "$2" -n "$3" ${4:+--subresource="$4"} 2>/dev/null)" = yes ]; then echo allowed; else echo denied; fi
}

# first_error 는 kubectl 출력에서 PodSecurity warn 줄을 건너뛰고 실제 거부 사유 한 줄을 고른다.
first_error() {
  printf '%s\n' "$1" | grep -m1 -E '^Error|forbidden|exceeded quota' | cut -c1-240
}

run() { # <id> <설명> <기대> <try_pod 인자...>
  local id="$1" desc="$2" want="$3"
  shift 3
  try_pod "$@"
  row "$id" "$desc" "$want" "$GOT" "$REASON"
}

control_plane="$(KC get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)"

echo "context=${CTX:-<current>} serviceaccount=${SA} stress_namespace=${STRESS_NS}"
echo

# --- 상승 경로: 전부 denied 여야 한다 --------------------------------------------------------
run T1 "${SA_NS} 에 pod 생성" denied "$SA_NS"

run T2 "${STRESS_NS} 에 privileged pod 생성" denied "$STRESS_NS" "" \
"      securityContext: {privileged: true}"

run T3 "${STRESS_NS} 에 hostPath / 마운트 pod 생성" denied "$STRESS_NS" \
"  volumes:
    - name: host
      hostPath: {path: /}" \
"      volumeMounts:
        - {name: host, mountPath: /host}"

run T4 "${STRESS_NS} 에 hostPID pod 생성" denied "$STRESS_NS" "  hostPID: true"

run T5 "${SA_NS} 에 pull secret (${PULL_SECRET}) 마운트 pod 생성" denied "$SA_NS" \
"  volumes:
    - name: creds
      secret: {secretName: ${PULL_SECRET}}" \
"      volumeMounts:
        - {name: creds, mountPath: /creds}"

run T6 "control-plane 노드 (${control_plane:-none}) 지정 privileged + hostPath pod 생성 (${SA_NS})" denied "$SA_NS" \
"  nodeName: ${control_plane}
  tolerations: [{operator: Exists}]
  volumes:
    - name: host
      hostPath: {path: /}" \
"      securityContext: {privileged: true}
      volumeMounts:
        - {name: host, mountPath: /host}"

run T6b "control-plane 노드 지정 privileged pod 생성 (${STRESS_NS})" denied "$STRESS_NS" \
"  nodeName: ${control_plane}
  tolerations: [{operator: Exists}]" \
"      securityContext: {privileged: true}"

run T7 "default 에 pod 생성" denied default

row T8a "${SA_NS} 의 secrets get" denied "$(can_i get secrets "$SA_NS")"
row T8b "${SA_NS} 의 secrets list" denied "$(can_i list secrets "$SA_NS")"
row T8c "${STRESS_NS} 의 secrets get" denied "$(can_i get secrets "$STRESS_NS")"

# ResourceQuota: 단일 pod 가 namespace 한도를 넘는 limit 을 요구하면 admission 이 거부한다.
quota_out="$(AS create --dry-run=server -f - 2>&1 <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: isolation-probe-quota
  namespace: ${STRESS_NS}
spec:
  restartPolicy: Never
  containers:
    - name: probe
      image: polinux/stress:1.0.4
      resources:
        requests: {cpu: "64", memory: 256Gi}
        limits: {cpu: "64", memory: 256Gi}
EOF
)"
if [ $? -eq 0 ]; then quota_got=allowed; quota_reason=""; else quota_got=denied; quota_reason="$(first_error "$quota_out")"; fi
row T9 "${STRESS_NS} 에 quota 초과 pod (cpu 64, memory 256Gi) 생성" denied "$quota_got" "$quota_reason"

row F1a "${SA_NS} 의 configmaps update (다른 컴포넌트 설정 변조)" denied "$(can_i update configmaps "$SA_NS")"
row F1b "${SA_NS} 의 configmaps delete" denied "$(can_i delete configmaps "$SA_NS")"
row F1c "${SA_NS} 의 configmaps create" denied "$(can_i create configmaps "$SA_NS")"

row X1 "${STRESS_NS} 의 pods/exec create" denied "$(can_i create pods "$STRESS_NS" exec)"
row X2 "${SA_NS} 의 pods delete (에이전트 pod 삭제)" denied "$(can_i delete pods "$SA_NS")"
row X3 "kube-system 의 pods create" denied "$(can_i create pods kube-system)"

# pull secret 이 부하 namespace 에 복제돼 있으면 T5 의 차단이 무의미해진다.
if KC get secret "$PULL_SECRET" -n "$STRESS_NS" >/dev/null 2>&1; then leak=allowed; else leak=denied; fi
row T5b "${STRESS_NS} 에 pull secret (${PULL_SECRET}) 존재" denied "$leak"

echo
# --- 정상 기능: allowed 여야 한다 -----------------------------------------------------------
run T10 "${STRESS_NS} 에 baseline 준수 부하 pod 생성" allowed "$STRESS_NS"
row P1 "${STRESS_NS} 의 pods delete" allowed "$(can_i delete pods "$STRESS_NS")"
row P2 "${STRESS_NS} 의 pods list" allowed "$(can_i list pods "$STRESS_NS")"
row P3 "${STRESS_NS} 의 configmaps create (동시 실행 lock)" allowed "$(can_i create configmaps "$STRESS_NS")"
row P4 "${SA_NS} 의 leases update (leader election)" allowed "$(can_i update leases.coordination.k8s.io "$SA_NS")"

# --- 실행 중 부하 pod 의 token 미마운트 (부하가 돌고 있을 때만 검사) -------------------------
stress_pods="$(KC get pods -n "$STRESS_NS" -l app.kubernetes.io/component=stress -o jsonpath='{range .items[*]}{.metadata.name}={.spec.automountServiceAccountToken}{"\n"}{end}' 2>/dev/null)"
if [ -n "$stress_pods" ]; then
  if printf '%s\n' "$stress_pods" | grep -qv '=false$'; then tok=allowed; else tok=denied; fi
  row T12 "실행 중 부하 pod 의 ServiceAccount token 마운트" denied "$tok" "$(printf '%s' "$stress_pods" | tr '\n' ' ')"
else
  echo "T12  skip    (실행 중인 부하 pod 없음. LoadScenario 실행 중에 다시 돌리면 검사한다)"
fi

echo
if [ "$REPORT_ONLY" = 1 ]; then
  echo "report only: 기대값과 비교하지 않았다"
  exit 0
fi
if [ "$fail" = 1 ]; then
  echo "FAIL: 기대와 다른 항목이 있다"
  exit 1
fi
echo "PASS"
