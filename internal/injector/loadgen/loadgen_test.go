package loadgen

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func defaultParams() Params {
	return Params{
		TargetNode:      "ebpf-worker1",
		TargetNamespace: "default",
		TargetPod:       "victim",
		SpawnNamespace:  "ebpf-project",
		Duration:        60 * time.Second,
		Intensity:       "500m",
	}
}

// TestCPU_StartSpawnsPodWithExpectedSpec 는 cpu 모듈이 target node 강제 배치, stress --cpu N
// command, cpu limit 을 정확히 설정하는지 검증한다.
func TestCPU_StartSpawnsPodWithExpectedSpec(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindCPU, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.Start(context.Background(), defaultParams()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pods, err := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pods.Items) != 1 {
		t.Fatalf("len=%d want 1", len(pods.Items))
	}
	pod := pods.Items[0]
	if pod.Spec.NodeName != "ebpf-worker1" {
		t.Errorf("nodeName=%s want ebpf-worker1", pod.Spec.NodeName)
	}
	if pod.Spec.Containers[0].Image != stressImage {
		t.Errorf("image=%s", pod.Spec.Containers[0].Image)
	}
	cmd := pod.Spec.Containers[0].Command
	if len(cmd) < 5 || cmd[0] != "stress" || cmd[1] != "--cpu" {
		t.Errorf("command=%v", cmd)
	}
	cpuLimit := pod.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU]
	if cpuLimit.String() != "500m" {
		t.Errorf("cpu limit=%s want 500m", cpuLimit.String())
	}
	if pod.Labels["injector.kind"] != "cpu" {
		t.Errorf("injector.kind label=%s", pod.Labels["injector.kind"])
	}
}

// TestNetwork_StartSpawnsServerAndClient 는 network 모듈이 server / client 두 Pod 를 spawn 하고
// server 가 target node 에 배치되는지 검증한다.
func TestNetwork_StartSpawnsServerAndClient(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindNetwork, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.Start(context.Background(), defaultParams()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pods, err := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pods.Items) != 2 {
		t.Fatalf("len=%d want 2 (server + client)", len(pods.Items))
	}
	var server, clientPod *corev1.Pod
	for i := range pods.Items {
		switch pods.Items[i].Labels["injector.role"] {
		case "server":
			server = &pods.Items[i]
		case "client":
			clientPod = &pods.Items[i]
		}
	}
	if server == nil || clientPod == nil {
		t.Fatalf("server=%v client=%v", server, clientPod)
	}
	if server.Spec.NodeName != "ebpf-worker1" {
		t.Errorf("server nodeName=%s", server.Spec.NodeName)
	}
	if clientPod.Spec.NodeName != "" {
		t.Errorf("client nodeName=%s want empty (any node)", clientPod.Spec.NodeName)
	}
}

// TestGPU_StartSpawnsRealLoadPod 는 gpu 모듈이 CUDA devel 이미지에서 nvcc 로 부하 프로그램을 컴파일해
// 점유율 percent 와 duration 을 인자로 실행하고 단일 nvidia.com/gpu device 를 요청하는지 검증한다.
func TestGPU_StartSpawnsRealLoadPod(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindGPU, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	params := defaultParams()
	params.Intensity = "80"
	if err := g.Start(context.Background(), params); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pods, _ := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	if len(pods.Items) != 1 {
		t.Fatalf("len=%d", len(pods.Items))
	}
	c := pods.Items[0].Spec.Containers[0]
	if !strings.Contains(c.Image, "devel") {
		t.Errorf("image=%s want devel (nvcc 포함)", c.Image)
	}
	if len(c.Command) != 3 || c.Command[0] != "sh" {
		t.Fatalf("command=%v want sh -c <script>", c.Command)
	}
	script := c.Command[2]
	for _, want := range []string{"nvcc", "/tmp/gpuload", "timeout"} {
		if !strings.Contains(script, want) {
			t.Errorf("script 에 %q 없음", want)
		}
	}
	// 점유율 80 과 duration 60 (defaultParams) 이 부하 프로그램 인자로 전달돼야 한다.
	if !strings.Contains(script, "/tmp/gpuload 80 60 ") {
		t.Errorf("script 에 부하 인자 (pct=80 dur=60) 없음: %s", script)
	}
	if gpu := c.Resources.Limits["nvidia.com/gpu"]; gpu.String() != "1" {
		t.Errorf("nvidia.com/gpu limit=%s want 1", gpu.String())
	}
	if greq := c.Resources.Requests["nvidia.com/gpu"]; greq.String() != "1" {
		t.Errorf("nvidia.com/gpu request=%s want 1", greq.String())
	}
}

// TestGPU_DefaultIntensityWhenEmpty 는 intensity 가 비면 80 percent 기본을 적용하는지 검증한다.
func TestGPU_DefaultIntensityWhenEmpty(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, _ := New(KindGPU, client)
	params := defaultParams()
	params.Intensity = ""
	if err := g.Start(context.Background(), params); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pods, _ := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	script := pods.Items[0].Spec.Containers[0].Command[2]
	if !strings.Contains(script, "/tmp/gpuload 80 ") {
		t.Errorf("기본 점유율 80 미적용: %s", script)
	}
}

// TestGPU_InvalidIntensity 는 1~100 범위 밖이거나 비정수인 점유율을 Start 가 거부하는지 검증한다.
func TestGPU_InvalidIntensity(t *testing.T) {
	for _, in := range []string{"0", "101", "-1", "abc", "1.5"} {
		client := fake.NewSimpleClientset()
		g, _ := New(KindGPU, client)
		params := defaultParams()
		params.Intensity = in
		if err := g.Start(context.Background(), params); err == nil {
			t.Errorf("intensity=%q 인데 Start 가 통과 (거부 기대)", in)
		}
	}
}

// TestStop_IsIdempotent 는 Stop 이 동일 인스턴스에 두 번 호출되어도 NotFound 를 무시하는지 검증
// 한다. cleanup 흐름이 race 로 중복 호출되는 시나리오 가드.
func TestStop_IsIdempotent(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindCPU, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.Start(context.Background(), defaultParams()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := g.Stop(context.Background()); err != nil {
		t.Fatalf("Stop 1: %v", err)
	}
	if err := g.Stop(context.Background()); err != nil {
		t.Errorf("Stop 2: %v want nil (idempotent)", err)
	}
	pods, _ := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	if len(pods.Items) != 0 {
		t.Errorf("after stop pods=%d want 0", len(pods.Items))
	}
}

// TestStop_AfterExternalDelete 는 외부에서 Pod 가 먼저 삭제된 후 Stop 이 호출되어도 NotFound 가
// 무시되는지 검증한다.
func TestStop_AfterExternalDelete(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindCPU, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.Start(context.Background(), defaultParams()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	spawned := g.SpawnedPods()
	for _, n := range spawned {
		_ = client.CoreV1().Pods(n.Namespace).Delete(context.Background(), n.Name, metav1.DeleteOptions{})
	}
	if err := g.Stop(context.Background()); err != nil {
		t.Errorf("Stop after external delete: %v", err)
	}
}

// TestNew_UnknownKindError 는 정의되지 않은 kind 가 error 로 거부되는지 검증한다.
func TestNew_UnknownKindError(t *testing.T) {
	client := fake.NewSimpleClientset()
	if _, err := New(Kind("disk"), client); err == nil {
		t.Errorf("err=nil want non-nil for unknown kind")
	}
}

// TestCPU_StartParseError 는 잘못된 intensity 가 parse error 로 fail-fast 되는지 검증한다.
func TestCPU_StartParseError(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, _ := New(KindCPU, client)
	params := defaultParams()
	params.Intensity = "not-a-quantity"
	if err := g.Start(context.Background(), params); err == nil {
		t.Errorf("err=nil want parse error")
	}
}

// TestMemory_StartSpawnsPodWithExpectedSpec 는 memory 모듈이 target node 강제 배치와 stress --vm
// --vm-bytes 명령, memory limit 설정을 정확히 만드는지 검증한다.
func TestMemory_StartSpawnsPodWithExpectedSpec(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindMemory, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	params := defaultParams()
	params.Intensity = "512Mi"
	if err := g.Start(context.Background(), params); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pods, err := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pods.Items) != 1 {
		t.Fatalf("pod count=%d want 1", len(pods.Items))
	}
	p := pods.Items[0]
	if p.Spec.NodeName != "ebpf-worker1" {
		t.Errorf("nodeName=%q want ebpf-worker1", p.Spec.NodeName)
	}
	if got := p.Labels["injector.kind"]; got != "memory" {
		t.Errorf("injector.kind=%q want memory", got)
	}
	// 512Mi == 536870912 bytes 가 K8s Quantity 규약. stress 와 cgroup limit 양쪽에 동일 bytes 정수.
	const expected512MiBytes = "536870912"
	if got := p.Spec.Containers[0].Command; len(got) < 6 || got[1] != "--vm" || got[3] != "--vm-bytes" || got[4] != expected512MiBytes {
		t.Errorf("command=%v want stress --vm 1 --vm-bytes %s ...", got, expected512MiBytes)
	}
	if got := p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory]; got.String() != "512Mi" {
		t.Errorf("memory limit=%s want 512Mi", got.String())
	}
}

// TestMemory_StartParseError 는 잘못된 intensity 가 parse error 로 fail-fast 되는지 검증한다.
func TestMemory_StartParseError(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, _ := New(KindMemory, client)
	params := defaultParams()
	params.Intensity = "not-a-quantity"
	if err := g.Start(context.Background(), params); err == nil {
		t.Errorf("err=nil want parse error")
	}
}

// TestNetwork_PartialSpawnCleanup 는 server 만 spawn 되고 client 가 실패할 때 server 도 cleanup
// 되는지 검증한다 (현재 fake clientset 에서는 client create 도 성공해서 이 시나리오 재현이 어려워
// AlreadyExists 시뮬레이션으로 대체).
func TestNetwork_AlreadyExistsTolerated(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, _ := New(KindNetwork, client)
	if err := g.Start(context.Background(), defaultParams()); err != nil {
		t.Fatalf("first start: %v", err)
	}
	// stop 후 같은 params 로 재시작.
	if err := g.Stop(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	g2, _ := New(KindNetwork, client)
	if err := g2.Start(context.Background(), defaultParams()); err != nil {
		t.Errorf("restart with same names: %v", err)
	}
}

// TestSanitizeName 은 DNS-1123 위반 문자가 정상 정규화되고 63 자 상한이 적용되는지 검증한다.
func TestSanitizeName(t *testing.T) {
	cases := []struct {
		prefix string
		target string
		want   string
	}{
		{"stress-cpu", "victim", "stress-cpu-victim"},
		{"stress-cpu", "Victim_Pod", "stress-cpu-victim-pod"},
		{"stress-cpu", "POD.NAME", "stress-cpu-pod-name"},
		{"stress-cpu", "", "stress-cpu"},
		{"stress-cpu", "1234567890123456789012345678901234567890123456789012345678901234", "stress-cpu-1234567890123456789012345678901234567890123456789012"},
	}
	for _, tc := range cases {
		got := sanitizeName(tc.prefix, tc.target)
		if got != tc.want {
			t.Errorf("sanitizeName(%q, %q)=%q want %q", tc.prefix, tc.target, got, tc.want)
		}
		if len(got) > 63 {
			t.Errorf("len=%d exceeds 63", len(got))
		}
	}
}

// ensure apierrors / schema imported even if not directly referenced (compile guard for future tests).
var _ = apierrors.IsNotFound
var _ schema.GroupVersionResource
var _ types.NamespacedName

// TestNetwork_RejectsShellMetaIntensity 는 #253 의 sh -c 결합 전 재검증을 검증한다. 셸 메타문자를
// 담은 intensity 는 safety 패키지의 상태와 무관하게 loadgen 경계에서 거부되고 Pod 가 spawn 되지
// 않아야 한다.
func TestNetwork_RejectsShellMetaIntensity(t *testing.T) {
	for _, evil := range []string{
		"100M; rm -rf /",
		"100M$(reboot)",
		"100M`id`",
		"100M|nc attacker 4444",
		"100 M",
	} {
		client := fake.NewSimpleClientset()
		g, err := New(KindNetwork, client)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		params := defaultParams()
		params.Intensity = evil
		if err := g.Start(context.Background(), params); err == nil {
			t.Errorf("intensity %q 인데 Start 가 성공함 (재검증 누락)", evil)
			continue
		}
		pods, err := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(pods.Items) != 0 {
			t.Errorf("intensity %q 거부 후 pods=%d want 0 (고아 Pod 금지)", evil, len(pods.Items))
		}
	}
}

// TestNetwork_TrimsIntensityWhitespace 는 safety 와의 일관성을 검증한다. 앞뒤 공백만 있는 정상
// 값은 trim 후 통과해 spawn 되고, 내부 공백은 셸 토큰 분리라 여전히 거부되어야 한다.
func TestNetwork_TrimsIntensityWhitespace(t *testing.T) {
	client := fake.NewSimpleClientset()
	g, err := New(KindNetwork, client)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	params := defaultParams()
	params.Intensity = "  200M  "
	if err := g.Start(context.Background(), params); err != nil {
		t.Fatalf("Start(공백 trim 대상): %v want 통과", err)
	}
	pods, _ := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	if len(pods.Items) != 2 {
		t.Fatalf("pods=%d want 2 (공백 trim 후 정상 spawn)", len(pods.Items))
	}

	// 내부 공백은 trim 으로 사라지지 않아 거부된다.
	client2 := fake.NewSimpleClientset()
	g2, _ := New(KindNetwork, client2)
	params.Intensity = "100 M"
	if err := g2.Start(context.Background(), params); err == nil {
		t.Errorf("intensity %q 인데 통과함 (내부 공백은 거부)", params.Intensity)
	}
}

// TestSpawnedPodsHaveOrphanGuards 는 #418 의 고아 방지 장치 2종을 전 부하 모듈에 대해 단정한다.
// spawn 된 모든 pod 에 activeDeadlineSeconds (duration + 여유) 가 걸리고, iperf3 server 는 timeout
// wrapper 로 자체 종료 명령을 갖는다.
func TestSpawnedPodsHaveOrphanGuards(t *testing.T) {
	for _, kind := range []Kind{KindCPU, KindMemory, KindNetwork, KindGPU} {
		client := fake.NewSimpleClientset()
		gen, err := New(kind, client)
		if err != nil {
			t.Fatalf("%s: New: %v", kind, err)
		}
		intensity := map[Kind]string{
			KindCPU:     "2",
			KindMemory:  "256Mi",
			KindNetwork: "100M",
			KindGPU:     "50",
		}[kind]
		params := Params{
			TargetNode:     "n1",
			TargetPod:      "victim",
			SpawnNamespace: "ebpf-project",
			Duration:       60 * time.Second,
			Intensity:      intensity,
		}
		if err := gen.Start(context.Background(), params); err != nil {
			t.Fatalf("%s: Start: %v", kind, err)
		}
		pods, _ := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
		if len(pods.Items) == 0 {
			t.Fatalf("%s: no pods spawned", kind)
		}
		for _, p := range pods.Items {
			if p.Spec.ActiveDeadlineSeconds == nil {
				t.Errorf("%s: pod %s has no activeDeadlineSeconds", kind, p.Name)
				continue
			}
			if got, want := *p.Spec.ActiveDeadlineSeconds, int64(60+deadlineGraceSec); got != want {
				t.Errorf("%s: pod %s activeDeadlineSeconds=%d want %d", kind, p.Name, got, want)
			}
			if p.Labels["injector.role"] == "server" {
				cmd := strings.Join(p.Spec.Containers[0].Command, " ")
				if !strings.Contains(cmd, "timeout") || !strings.Contains(cmd, "iperf3 -s") {
					t.Errorf("server command lacks timeout wrapper: %q", cmd)
				}
			}
		}
	}
}

// TestSelfOwnerReference_NamespaceGuard 는 #418 ownerReference 의 동일 namespace 제약 가드를
// 단정한다. cross-namespace owner 는 GC 가 소유자 부재로 간주해 pod 를 즉시 회수하므로 nil 로
// degrade 해야 한다.
func TestSelfOwnerReference_NamespaceGuard(t *testing.T) {
	if ref := SelfOwnerReference("ctrl-1", "ebpf-project", "uid-1", "ebpf-project"); ref == nil {
		t.Fatal("동일 namespace 인데 nil")
	} else if ref.Kind != "Pod" || ref.Name != "ctrl-1" || string(ref.UID) != "uid-1" {
		t.Fatalf("ownerReference 필드 불일치: %+v", ref)
	}
	if ref := SelfOwnerReference("ctrl-1", "ebpf-project", "uid-1", "other-ns"); ref != nil {
		t.Fatalf("cross-namespace 인데 부여됨: %+v", ref)
	}
	if ref := SelfOwnerReference("", "", "", "ebpf-project"); ref != nil {
		t.Fatalf("env 부재인데 부여됨: %+v", ref)
	}
}

// TestSpawnedPodsCarryOwnerReference 는 Params.Owner 가 spawn 되는 전 pod 에 전파됨을 단정한다.
func TestSpawnedPodsCarryOwnerReference(t *testing.T) {
	client := fake.NewSimpleClientset()
	gen, _ := New(KindNetwork, client)
	owner := SelfOwnerReference("ctrl-1", "ebpf-project", "uid-1", "ebpf-project")
	err := gen.Start(context.Background(), Params{
		TargetNode: "n1", TargetPod: "victim", SpawnNamespace: "ebpf-project",
		Duration: 30 * time.Second, Intensity: "100M", Owner: owner,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	pods, _ := client.CoreV1().Pods("ebpf-project").List(context.Background(), metav1.ListOptions{})
	for _, p := range pods.Items {
		if len(p.OwnerReferences) != 1 || p.OwnerReferences[0].Name != "ctrl-1" {
			t.Errorf("pod %s ownerReferences=%+v", p.Name, p.OwnerReferences)
		}
	}
	if len(pods.Items) != 2 {
		t.Fatalf("spawned=%d want 2", len(pods.Items))
	}
}

// TestSpawnedPodsAreHardened 는 네 부하 모듈이 만드는 모든 pod 이 최소 권한 설정을 갖는지 고정한다.
// ServiceAccount token 을 마운트하지 않고, capability 를 전부 버리고, 권한 상승을 막고, seccomp 기본
// 프로필을 쓰며, 이미지는 digest 로 고정돼야 한다. 부하 namespace 의 PSA baseline 이 거부하는 필드
// (privileged, host namespace, hostPath) 도 없어야 한다.
func TestSpawnedPodsAreHardened(t *testing.T) {
	for _, kind := range []Kind{KindCPU, KindMemory, KindNetwork, KindGPU} {
		t.Run(string(kind), func(t *testing.T) {
			client := fake.NewSimpleClientset()
			g, err := New(kind, client)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			p := defaultParams()
			switch kind {
			case KindMemory:
				p.Intensity = "64Mi"
			case KindNetwork:
				p.Intensity = "100M"
			case KindGPU:
				p.Intensity = "50"
			}
			if err := g.Start(context.Background(), p); err != nil {
				t.Fatalf("Start: %v", err)
			}
			pods, err := client.CoreV1().Pods(p.SpawnNamespace).List(context.Background(), metav1.ListOptions{})
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(pods.Items) == 0 {
				t.Fatal("부하 pod 이 생성되지 않음")
			}
			for _, pod := range pods.Items {
				if pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
					t.Errorf("%s: automountServiceAccountToken 이 false 가 아님", pod.Name)
				}
				if pod.Spec.HostPID || pod.Spec.HostNetwork || pod.Spec.HostIPC {
					t.Errorf("%s: host namespace 사용", pod.Name)
				}
				for _, v := range pod.Spec.Volumes {
					if v.HostPath != nil || v.Secret != nil {
						t.Errorf("%s: volume %s 가 hostPath 또는 secret", pod.Name, v.Name)
					}
				}
				for _, c := range pod.Spec.Containers {
					sc := c.SecurityContext
					if sc == nil {
						t.Fatalf("%s/%s: securityContext 없음", pod.Name, c.Name)
					}
					if sc.Privileged != nil && *sc.Privileged {
						t.Errorf("%s/%s: privileged", pod.Name, c.Name)
					}
					if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
						t.Errorf("%s/%s: allowPrivilegeEscalation 이 false 가 아님", pod.Name, c.Name)
					}
					if sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" || len(sc.Capabilities.Add) != 0 {
						t.Errorf("%s/%s: capabilities=%+v want drop ALL, add 없음", pod.Name, c.Name, sc.Capabilities)
					}
					if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
						t.Errorf("%s/%s: seccompProfile=%+v want RuntimeDefault", pod.Name, c.Name, sc.SeccompProfile)
					}
					if !strings.Contains(c.Image, "@sha256:") {
						t.Errorf("%s/%s: image=%s 가 digest 로 고정되지 않음", pod.Name, c.Name, c.Image)
					}
					if c.Resources.Limits.Cpu().IsZero() || c.Resources.Limits.Memory().IsZero() {
						t.Errorf("%s/%s: cpu / memory limits 없음 (부하 namespace 의 ResourceQuota 가 거부한다)", pod.Name, c.Name)
					}
				}
			}
		})
	}
}
