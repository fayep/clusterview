package cluster

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"testing"
	"time"

	"gopkg.in/inf.v0"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// FuzzBuild generates a small cluster from fuzz input and checks invariants of the aggregation
// that must hold for any input:
//   - every converted quantity is within [0, cap] and totals are never negative,
//   - per-node pod counts + unscheduled pods == total pods, and phase counts add up,
//   - ready + not-ready nodes == nodes,
//   - the namespace filter never changes node requests,
//   - converted pods have a well-formed "ready/total" and non-negative restarts,
//   - the deployment total equals the sum of the status counts, with no unknown status,
//   - deployments are sorted, pass the filter, and don't change when trimmed,
//   - a pod's deployment index value doesn't change when trimmed.
//
// Run: go test ./internal/cluster -run '^$' -fuzz FuzzBuild -fuzztime 30s
func FuzzBuild(f *testing.F) {
	// Seeds: values beyond int64 and the caps, plus ordinary values.
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, "9e15", "9223372036854775807", "250m")
	f.Add([]byte{255, 0, 255, 0, 128, 64}, "1e18", "10E", "1Gi")
	f.Add([]byte{1, 1, 1, 1}, "100m", "64Mi", "0")
	f.Add([]byte{}, "", "-1", "1.5")
	f.Add([]byte{0, 0, 0}, "65536", "65535999m", "1Pi")
	// One node, no pods, then deployments with extreme counts. The strings become reasons,
	// labels and hashes there.
	for _, tail := range []string{
		"\x05\x01\x01\x01\xff\xff\xff\xff\x7f\xff\xff\xff\x80\x00\x00\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09",
		"\x05the quick brown fox jumps over the lazy dog, 0123456789 times, and then pauses its rollout for a while",
		"\x04\x01\x01\x01\x01\x01\x01\x00\x03\x01\x01\x01\x00\x03\x00\x03\x00\x03\x00\x02\x00\x00\x01\x00\x00\x01\x00\x00\x00\x00",
	} {
		f.Add([]byte("\x00\x00\x01\x00\x00\x01\x00\x00\x00"+tail), "NewReplicaSetAvailable", "ProgressDeadlineExceeded", "web")
	}

	f.Fuzz(func(t *testing.T, data []byte, q0, q1, q2 string) {
		quantities := []string{q0, q1, q2}
		in := &fuzzInput{data: data}
		nodes, pods := in.cluster(quantities)

		all := Build(nodes, pods, Filter{}, time.Unix(0, 0))
		checkSnapshot(t, all)

		// The cache stores trimmed objects (TrimPod/TrimNode); aggregation must not change.
		tNodes, tPods := make([]corev1.Node, len(nodes)), make([]corev1.Pod, len(pods))
		for i := range nodes {
			tNodes[i] = *trimNode(t, &nodes[i])
		}
		for i := range pods {
			tPods[i] = *trimPod(t, &pods[i])
		}
		if trimmed := Build(tNodes, tPods, Filter{}, time.Unix(0, 0)); !reflect.DeepEqual(all, trimmed) {
			t.Fatalf("Build differs on trimmed objects:\n full:    %+v\n trimmed: %+v", all, trimmed)
		}

		filtered := Build(nodes, pods, Filter{Namespaces: []string{"ns-0"}}, time.Unix(0, 0))
		checkSnapshot(t, filtered)
		for i := range all.Nodes {
			if all.Nodes[i].Requested != filtered.Nodes[i].Requested {
				t.Fatalf("namespace filter changed node %s requests: %+v vs %+v",
					all.Nodes[i].Name, all.Nodes[i].Requested, filtered.Nodes[i].Requested)
			}
		}

		readyRe := regexp.MustCompile(`^(\d+)/(\d+)$`)
		for i := range pods {
			p := ConvertPod(&pods[i])
			m := readyRe.FindStringSubmatch(p.Ready)
			if m == nil {
				t.Fatalf("malformed ready %q", p.Ready)
			}
			var ready, total int
			_, _ = fmt.Sscan(m[1], &ready)
			_, _ = fmt.Sscan(m[2], &total)
			if ready > total || total != len(pods[i].Spec.Containers) {
				t.Fatalf("ready %q inconsistent with %d containers", p.Ready, len(pods[i].Spec.Containers))
			}
			if p.Restarts < 0 {
				t.Fatalf("negative restarts %d", p.Restarts)
			}
		}

		in.own(pods, quantities)
		for i := range pods {
			if full, trimmed := IndexPodDeployment(&pods[i]), IndexPodDeployment(trimPod(t, &pods[i])); !reflect.DeepEqual(full, trimmed) {
				t.Fatalf("IndexPodDeployment differs on a trimmed pod: %q vs %q", full, trimmed)
			}
		}
		deps := in.deployments(quantities)
		for _, filter := range []Filter{
			{},
			{Namespaces: []string{"ns-0"}},
			{DeploymentSelector: labels.SelectorFromSet(labels.Set{"app": q0})},
			{Namespaces: []string{"ns-1"}, DeploymentSelector: labels.SelectorFromSet(labels.Set{"app": q1})},
		} {
			checkDeployments(t, deps, filter)
		}
	})
}

func checkDeployments(t *testing.T, deps []appsv1.Deployment, f Filter) {
	t.Helper()
	before := (&appsv1.DeploymentList{Items: deps}).DeepCopy().Items
	tDeps := make([]appsv1.Deployment, len(deps))
	matching := 0
	for i := range deps {
		tDeps[i] = *trimDeployment(t, &deps[i])
		if f.MatchesDeployment(&deps[i]) {
			matching++
		}
	}
	out, sum := BuildDeployments(deps, f)
	if !reflect.DeepEqual(before, deps) {
		t.Fatal("BuildDeployments modified its input")
	}
	if len(out) != matching || sum.Total != matching || phaseTotal(sum.Statuses) != sum.Total {
		t.Fatalf("%d of %d deployments match, but %d returned and summary is %+v", matching, len(deps), len(out), sum)
	}
	if len(sum.Statuses) != len(allDeploymentStatuses) {
		t.Fatalf("unexpected status keys: %v", sum.Statuses)
	}
	if !sort.SliceIsSorted(out, func(i, j int) bool {
		return out[i].Namespace < out[j].Namespace || out[i].Namespace == out[j].Namespace && out[i].Name < out[j].Name
	}) {
		t.Fatalf("deployments not sorted: %+v", out)
	}
	for _, d := range out {
		if !f.MatchesNamespace(d.Namespace) {
			t.Fatalf("deployment %s/%s outside namespaces %v", d.Namespace, d.Name, f.Namespaces)
		}
		if d.Images == nil || d.Conditions == nil {
			t.Fatalf("nil slice in %+v", d)
		}
	}
	tOut, tSum := BuildDeployments(tDeps, f)
	if !reflect.DeepEqual(out, tOut) || !reflect.DeepEqual(sum, tSum) {
		t.Fatalf("BuildDeployments differs on trimmed objects:\n full:    %+v %+v\n trimmed: %+v %+v", out, sum, tOut, tSum)
	}
}

func checkSnapshot(t *testing.T, s Snapshot) {
	t.Helper()
	sum := s.Summary
	nonNegative(t, "summary capacity", sum.Capacity)
	nonNegative(t, "summary allocatable", sum.Allocatable)
	nonNegative(t, "summary requested", sum.Requested)
	if sum.ReadyNodes+sum.NotReadyNodes != sum.Nodes || sum.Nodes != len(s.Nodes) {
		t.Fatalf("node counts inconsistent: %+v with %d nodes", sum, len(s.Nodes))
	}
	podsOnNodes := 0
	for _, n := range s.Nodes {
		withinCaps(t, n.Name+" capacity", n.Capacity)
		withinCaps(t, n.Name+" allocatable", n.Allocatable)
		nonNegative(t, n.Name+" requested", n.Requested)
		podsOnNodes += n.PodCount
		if phaseTotal(n.PodPhases) != n.PodCount {
			t.Fatalf("node %s phases %v don't add up to %d", n.Name, n.PodPhases, n.PodCount)
		}
	}
	if podsOnNodes+sum.UnscheduledPods != sum.Pods {
		t.Fatalf("pods on nodes (%d) + unscheduled (%d) != pods (%d)", podsOnNodes, sum.UnscheduledPods, sum.Pods)
	}
	if phaseTotal(sum.PodPhases) != sum.Pods {
		t.Fatalf("summary phases %v don't add up to %d", sum.PodPhases, sum.Pods)
	}
}

func nonNegative(t *testing.T, what string, r Resources) {
	t.Helper()
	if r.CPUMilli < 0 || r.MemoryBytes < 0 || r.Pods < 0 {
		t.Fatalf("%s negative: %+v", what, r)
	}
}

func withinCaps(t *testing.T, what string, r Resources) {
	t.Helper()
	nonNegative(t, what, r)
	if r.CPUMilli > MaxCPUMilli || r.MemoryBytes > MaxMemoryBytes || r.Pods > MaxPods {
		t.Fatalf("%s exceeds caps: %+v", what, r)
	}
}

func phaseTotal(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// fuzzInput turns fuzz bytes into a deterministic stream of small choices.
type fuzzInput struct {
	data []byte
	pos  int
}

func (in *fuzzInput) byte() byte {
	if in.pos >= len(in.data) {
		return 0
	}
	b := in.data[in.pos]
	in.pos++
	return b
}

// int32 covers the full range, including negative values.
func (in *fuzzInput) int32() int32 {
	return int32(in.byte())<<24 | int32(in.byte())<<16 | int32(in.byte())<<8 | int32(in.byte())
}

// replicas returns a small count half of the time, so that counts are often equal.
func (in *fuzzInput) replicas() int32 {
	if in.pick(2) == 0 {
		return int32(in.pick(4))
	}
	return in.int32()
}

func (in *fuzzInput) pick(n int) int { return int(in.byte()) % n }

// hugeExponent matches quantity strings with exponents of four or more digits. They are not
// parsed here: parsing happens in the API decoder, outside this package. Extreme exponents still
// reach the code under test through directQuantity, which bypasses the parser.
var hugeExponent = regexp.MustCompile(`[eE][+-]?\d{4,}`)

func (in *fuzzInput) quantity(qs []string) corev1.ResourceList {
	key := []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourcePods}[in.pick(3)]
	if in.pick(4) == 0 {
		return corev1.ResourceList{key: in.directQuantity()}
	}
	s := qs[in.pick(len(qs))]
	if hugeExponent.MatchString(s) {
		return nil
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return nil // the API server rejects unparsable quantities, so they can't reach us
	}
	return corev1.ResourceList{key: q}
}

// directQuantity builds unscaled * 10^-scale from the next 12 bytes, covering the full int64
// unscaled and int32 scale ranges.
func (in *fuzzInput) directQuantity() resource.Quantity {
	var unscaled int64
	for range 8 {
		unscaled = unscaled<<8 | int64(in.byte())
	}
	var scale int32
	for range 4 {
		scale = scale<<8 | int32(in.byte())
	}
	return *resource.NewDecimalQuantity(*inf.NewDec(unscaled, inf.Scale(scale)), resource.DecimalSI)
}

func (in *fuzzInput) cluster(qs []string) ([]corev1.Node, []corev1.Pod) {
	phases := []corev1.PodPhase{"", corev1.PodPending, corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed, corev1.PodUnknown}
	readiness := []corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionFalse, corev1.ConditionUnknown, ""}

	nodes := make([]corev1.Node, 1+in.pick(3))
	for i := range nodes {
		n := &nodes[i]
		n.Name = fmt.Sprintf("node-%d", i)
		n.Status.Capacity = in.quantity(qs)
		n.Status.Allocatable = in.quantity(qs)
		if st := readiness[in.pick(len(readiness))]; st != "" {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st}}
		}
	}

	pods := make([]corev1.Pod, in.pick(8))
	for i := range pods {
		p := &pods[i]
		p.ObjectMeta = metav1.ObjectMeta{Namespace: fmt.Sprintf("ns-%d", in.pick(2)), Name: fmt.Sprintf("pod-%d", i)}
		// Node choice includes "" (unscheduled) and a node that doesn't exist.
		switch c := in.pick(len(nodes) + 2); {
		case c < len(nodes):
			p.Spec.NodeName = nodes[c].Name
		case c == len(nodes):
			p.Spec.NodeName = "missing-node"
		}
		p.Status.Phase = phases[in.pick(len(phases))]
		for c := range 1 + in.pick(3) {
			name := fmt.Sprintf("c%d", c)
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{
				Name: name, Resources: corev1.ResourceRequirements{Requests: in.quantity(qs)},
			})
			restarts := in.int32()
			p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{
				Name: name, Ready: in.byte()%2 == 0, RestartCount: restarts,
			})
		}
		if in.pick(3) == 0 {
			p.Spec.InitContainers = []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{Requests: in.quantity(qs)}}}
		}
		if in.pick(4) == 0 {
			p.Spec.Overhead = in.quantity(qs)
		}
	}
	return nodes, pods
}

// own gives pods arbitrary owners and pod-template-hash labels built from strs.
func (in *fuzzInput) own(pods []corev1.Pod, strs []string) {
	for i := range pods {
		p := &pods[i]
		hash := strs[in.pick(len(strs))]
		if in.pick(4) != 0 {
			p.Labels = map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: hash, "app": "x"}
		}
		for range in.pick(3) {
			controller := in.pick(2) == 0
			p.OwnerReferences = append(p.OwnerReferences, metav1.OwnerReference{
				APIVersion: []string{"apps/v1", "apps/", "batch/v1", "v1", ""}[in.pick(5)],
				Kind:       []string{"ReplicaSet", "StatefulSet", "Job", ""}[in.pick(4)],
				Name:       []string{"web-" + hash, hash, "-" + hash, strs[in.pick(len(strs))]}[in.pick(4)],
				Controller: &controller,
			})
		}
	}
}

// deployments generates deployments whose counts, generations and conditions need not be
// consistent with each other. Names are unique.
func (in *fuzzInput) deployments(strs []string) []appsv1.Deployment {
	str := func() string { return strs[in.pick(len(strs))] }
	deps := make([]appsv1.Deployment, in.pick(6))
	for i := range deps {
		d := &deps[i]
		d.ObjectMeta = metav1.ObjectMeta{
			Namespace: fmt.Sprintf("ns-%d", in.pick(2)), Name: fmt.Sprintf("dep-%d-%d", in.byte(), i), Generation: int64(in.pick(3)),
			Annotations: map[string]string{corev1.LastAppliedConfigAnnotation: str()},
		}
		if in.pick(3) != 0 {
			d.Labels = map[string]string{"app": str()}
		}
		if in.pick(4) != 0 {
			d.Spec.Replicas = ptr(in.replicas())
		}
		d.Spec.Paused = in.pick(3) == 0
		d.Spec.Strategy.Type = appsv1.DeploymentStrategyType(str())
		d.Status = appsv1.DeploymentStatus{
			ObservedGeneration: int64(in.pick(3)), Replicas: in.replicas(), UpdatedReplicas: in.replicas(),
			ReadyReplicas: in.replicas(), AvailableReplicas: in.replicas(), UnavailableReplicas: in.replicas(),
		}
		for c := range in.pick(3) {
			d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers, corev1.Container{
				Name: fmt.Sprintf("c%d", c), Image: str(), Env: []corev1.EnvVar{{Name: "X", Value: str()}},
			})
		}
		// Condition types may repeat or be unknown.
		for range in.pick(4) {
			d.Status.Conditions = append(d.Status.Conditions, appsv1.DeploymentCondition{
				Type:   []appsv1.DeploymentConditionType{appsv1.DeploymentProgressing, appsv1.DeploymentAvailable, appsv1.DeploymentReplicaFailure, "Other"}[in.pick(4)],
				Status: []corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionFalse, corev1.ConditionUnknown, ""}[in.pick(4)],
				Reason: []string{reasonNewReplicaSetAvailable, "ProgressDeadlineExceeded", str()}[in.pick(3)], Message: str(),
			})
		}
	}
	return deps
}
