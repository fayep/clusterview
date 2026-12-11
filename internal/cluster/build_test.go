package cluster

import (
	"testing"
	"time"

	"gopkg.in/inf.v0"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	cvv1 "github.com/example/clusterview/api/v1alpha1"
)

func node(name string, ready corev1.ConditionStatus, lbls map[string]string) corev1.Node {
	n := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: lbls},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("110")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("3800m"), corev1.ResourceMemory: resource.MustParse("7Gi"), corev1.ResourcePods: resource.MustParse("110")},
		},
	}
	if ready != "" {
		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
	}
	return n
}

func pod(ns, name, nodeName string, phase corev1.PodPhase, cpu string) corev1.Pod {
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "app"}}},
		Status:     corev1.PodStatus{Phase: phase},
	}
	if cpu != "" {
		p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}
	}
	return p
}

func TestBuild(t *testing.T) {
	now := time.Unix(1700000000, 0)
	nodes := []corev1.Node{
		node("b", corev1.ConditionTrue, map[string]string{"pool": "web", "node-role.kubernetes.io/worker": ""}),
		node("a", corev1.ConditionFalse, map[string]string{"pool": "db"}),
		node("c", "", nil), // no Ready condition yet -> Unknown, counted as not ready
	}
	pods := []corev1.Pod{
		pod("default", "p1", "a", corev1.PodRunning, "500m"),
		pod("default", "p2", "a", corev1.PodSucceeded, "1"), // terminated: not counted in requests
		pod("kube-system", "p3", "b", corev1.PodRunning, "250m"),
		pod("default", "p4", "", corev1.PodPending, ""),     // unscheduled
		pod("default", "p5", "gone", corev1.PodRunning, ""), // node not in list
		pod("default", "p6", "b", "", ""),                   // empty phase -> Pending
	}

	t.Run("no filter", func(t *testing.T) {
		s := Build(nodes, pods, Filter{}, now)
		if got := [3]string{s.Nodes[0].Name, s.Nodes[1].Name, s.Nodes[2].Name}; got != [3]string{"a", "b", "c"} {
			t.Fatalf("nodes not sorted: %v", got)
		}
		sum := s.Summary
		if sum.Nodes != 3 || sum.ReadyNodes != 1 || sum.NotReadyNodes != 2 {
			t.Errorf("node counts = %d/%d/%d, want 3/1/2", sum.Nodes, sum.ReadyNodes, sum.NotReadyNodes)
		}
		if sum.Pods != 5 || sum.UnscheduledPods != 1 {
			t.Errorf("pods=%d unscheduled=%d, want 5/1", sum.Pods, sum.UnscheduledPods)
		}
		wantPhases := map[string]int{"Pending": 2, "Running": 2, "Succeeded": 1, "Failed": 0, "Unknown": 0}
		for k, v := range wantPhases {
			if sum.PodPhases[k] != v {
				t.Errorf("phase %s = %d, want %d", k, sum.PodPhases[k], v)
			}
		}
		a, b, c := s.Nodes[0], s.Nodes[1], s.Nodes[2]
		if a.Status != NodeNotReady || b.Status != NodeReady || c.Status != NodeUnknown {
			t.Errorf("statuses = %s,%s,%s", a.Status, b.Status, c.Status)
		}
		if a.PodCount != 2 || b.PodCount != 2 || c.PodCount != 0 {
			t.Errorf("pod counts = %d,%d,%d, want 2,2,0", a.PodCount, b.PodCount, c.PodCount)
		}
		if a.Requested.CPUMilli != 500 {
			t.Errorf("node a requested cpu = %d, want 500 (terminated pod excluded)", a.Requested.CPUMilli)
		}
		if a.Allocatable.CPUMilli != 3800 || a.Capacity.MemoryBytes != 8<<30 {
			t.Errorf("resources = %+v / %+v", a.Allocatable, a.Capacity)
		}
		if len(b.Roles) != 1 || b.Roles[0] != "worker" {
			t.Errorf("roles = %v, want [worker]", b.Roles)
		}
		if sum.Allocatable.CPUMilli != 3*3800 {
			t.Errorf("summary allocatable cpu = %d", sum.Allocatable.CPUMilli)
		}
	})

	t.Run("namespace filter keeps node requests cluster-wide", func(t *testing.T) {
		s := Build(nodes, pods, Filter{Namespaces: []string{"kube-system"}}, now)
		if s.Summary.Pods != 1 || s.Summary.UnscheduledPods != 0 {
			t.Errorf("pods = %d, unscheduled = %d, want 1, 0", s.Summary.Pods, s.Summary.UnscheduledPods)
		}
		if s.Nodes[0].PodCount != 0 || s.Nodes[0].Requested.CPUMilli != 500 {
			t.Errorf("node a = %d pods, %dm requested; want 0 pods, 500m", s.Nodes[0].PodCount, s.Nodes[0].Requested.CPUMilli)
		}
	})

	t.Run("node selector", func(t *testing.T) {
		s := Build(nodes, pods, Filter{NodeSelector: labels.SelectorFromSet(labels.Set{"pool": "web"})}, now)
		if s.Summary.Nodes != 1 || s.Nodes[0].Name != "b" {
			t.Fatalf("nodes = %+v", s.Nodes)
		}
		// p3, p6 on b + unscheduled p4; p1/p2 (node a) and p5 (unknown node) are excluded.
		if s.Summary.Pods != 3 {
			t.Errorf("pods = %d, want 3", s.Summary.Pods)
		}
	})
}

func TestFilterFromSpec(t *testing.T) {
	f, err := FilterFromSpec(cvv1.ClusterViewSpec{
		Namespaces:   []string{"a"},
		NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"x": "y"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !f.MatchesNamespace("a") || f.MatchesNamespace("b") {
		t.Error("namespace filter mismatch")
	}
	n := node("n", corev1.ConditionTrue, map[string]string{"x": "y"})
	if !f.MatchesNode(&n) {
		t.Error("expected node to match")
	}

	_, err = FilterFromSpec(cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "x", Operator: "Bogus"}},
	}})
	if err == nil {
		t.Error("expected error for invalid selector")
	}

	if !(Filter{}).MatchesNamespace("anything") {
		t.Error("empty filter should match all namespaces")
	}
}

func TestConvertPod(t *testing.T) {
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "web"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app", Image: "nginx"}, {Name: "sidecar"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", Ready: true, RestartCount: 2, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				{Name: "sidecar", RestartCount: 5, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}},
			},
		},
	}
	got := ConvertPod(&p)
	if got.Ready != "1/2" || got.Restarts != 7 || got.Reason != "CrashLoopBackOff" || got.Phase != "Running" {
		t.Errorf("got %+v", got)
	}
	if got.Containers[0].State != "running" || got.Containers[1].State != "waiting" {
		t.Errorf("container states = %+v", got.Containers)
	}
}

func TestPodRequestsInitContainers(t *testing.T) {
	p := pod("ns", "p", "n", corev1.PodRunning, "100m")
	p.Spec.InitContainers = []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
	}}}
	p.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")}
	if got := podRequests(&p).CPUMilli; got != 1050 {
		t.Errorf("requests = %dm, want 1050m (max(init, sum) + overhead)", got)
	}
}

func TestQuantityCaps(t *testing.T) {
	for _, tc := range []struct {
		cpu  string
		want int64
	}{
		{"250m", 250},
		{"65535", 65_535_000},
		{"65536", MaxCPUMilli},
		{"9e15", MaxCPUMilli},
		{"9223372036854775807", MaxCPUMilli}, // Quantity.MilliValue alone wraps to -1000
		{"1e18", MaxCPUMilli},                // Quantity.MilliValue alone returns 0
		{"10E", MaxCPUMilli},
		{"1e40", MaxCPUMilli}, // exponent above maxDecimalExponent
		{"1n", 1},             // rounds up, like the scheduler
		{"0", 0},
		{"-5", 0},
	} {
		p := pod("a", "p", "n", corev1.PodRunning, tc.cpu)
		if got := podRequests(&p).CPUMilli; got != tc.want {
			t.Errorf("cpu %s: requested = %d, want %d", tc.cpu, got, tc.want)
		}
	}

	mem := func(s string) int64 {
		return fromResourceList(corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(s)}).MemoryBytes
	}
	if got := mem("48Ti"); got != 48<<40 {
		t.Errorf("48Ti = %d", got)
	}
	if got := mem("2Pi"); got != MaxMemoryBytes {
		t.Errorf("2Pi = %d, want cap %d", got, MaxMemoryBytes)
	}
	if got := fromResourceList(corev1.ResourceList{corev1.ResourcePods: resource.MustParse("1e9")}).Pods; got != MaxPods {
		t.Errorf("pods 1e9 = %d, want cap %d", got, MaxPods)
	}
}

// Sums of capped values can still exceed int64 (e.g. 300k containers each requesting 1 PiB)
// and must saturate rather than wrap.
func TestResourcesAddSaturates(t *testing.T) {
	const maxI64 = int64(^uint64(0) >> 1)
	r := Resources{MemoryBytes: maxI64 - 1}.add(Resources{MemoryBytes: MaxMemoryBytes})
	if r.MemoryBytes != maxI64 {
		t.Errorf("sum = %d, want %d", r.MemoryBytes, maxI64)
	}
}

func TestConvertPodSaturatesRestarts(t *testing.T) {
	p := corev1.Pod{
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a"}, {Name: "b"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{Name: "a", RestartCount: 2147483647}, {Name: "b", RestartCount: 5},
		}},
	}
	if got := ConvertPod(&p).Restarts; got != 2147483647 {
		t.Errorf("restarts = %d, want saturation at MaxInt32", got)
	}
}

// Quantities are built directly (not parsed) so that extreme scales reach capped regardless of
// parser behavior. Each conversion must finish quickly.
func TestCappedExtremeExponents(t *testing.T) {
	for _, tc := range []struct {
		name     string
		unscaled int64
		scale    inf.Scale // value = unscaled * 10^-scale
		want     int64
	}{
		{"1e2147483000", 1, -2147483000, MaxCPUMilli},
		{"1e31", 1, -31, MaxCPUMilli},
		{"1e-2147483000", 1, 2147483000, 1},
		{"1e-19", 1, 19, 1},
		{"1e-18", 1, 18, 1},
		{"1 core", 1, 0, 1000},
		{"-1e2147483000", -1, -2147483000, 0},
	} {
		q := resource.NewDecimalQuantity(*inf.NewDec(tc.unscaled, tc.scale), resource.DecimalSI)
		done := make(chan int64, 1)
		go func() { done <- capped(*q, MaxCPUMilli, 1000, q.MilliValue) }()
		select {
		case got := <-done:
			if got != tc.want {
				t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: capped did not return within 2s", tc.name)
		}
	}
}
