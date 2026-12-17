package cluster

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

// realisticPod is a typical Deployment pod as returned by the API server: two containers
// (app + sidecar), an init container, env, volumes, probes, annotations, owner references and
// managed fields.
func realisticPod(t testing.TB) *corev1.Pod {
	t.Helper()
	data, err := os.ReadFile("testdata/pod.json")
	if err != nil {
		t.Fatal(err)
	}
	var p corev1.Pod
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// fakeEnvValue is the env value used throughout testdata/deployment.json, including inside its
// last-applied-configuration annotation. No trimmed object may contain it.
const fakeEnvValue = "fake-env-value-for-tests"

// realisticDeployment is a typical kubectl-applied Deployment as returned by the API server: two
// containers and an init container with env, probes and volumes, plus the
// last-applied-configuration annotation and managed fields. It manages realisticPod.
func realisticDeployment(t testing.TB) *appsv1.Deployment {
	t.Helper()
	data, err := os.ReadFile("testdata/deployment.json")
	if err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

// realisticNode is a typical cloud worker node: labels and annotations from the cloud provider
// and CNI, all kubelet conditions, and the image list the kubelet reports.
func realisticNode(name string) *corev1.Node {
	now := metav1.NewTime(time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC))
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, UID: types.UID("uid-" + name), ResourceVersion: "4821", CreationTimestamp: now,
			Labels: map[string]string{
				"kubernetes.io/hostname": name, "kubernetes.io/os": "linux", "kubernetes.io/arch": "amd64",
				"beta.kubernetes.io/instance-type": "s-4vcpu-8gb", "node.kubernetes.io/instance-type": "s-4vcpu-8gb",
				"topology.kubernetes.io/region": "nyc1", "topology.kubernetes.io/zone": "nyc1-a",
				"doks.digitalocean.com/node-pool": "pool-general", "node-role.kubernetes.io/worker": "",
			},
			Annotations: map[string]string{
				"alpha.kubernetes.io/provided-node-ip":                   "10.116.0.5",
				"csi.volume.kubernetes.io/nodeid":                        `{"dobs.csi.digitalocean.com":"482193771"}`,
				"io.cilium.network.ipv4-cilium-host":                     "10.244.3.1",
				"io.cilium.network.ipv4-health-ip":                       "10.244.3.208",
				"node.alpha.kubernetes.io/ttl":                           "0",
				"volumes.kubernetes.io/controller-managed-attach-detach": "true",
			},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubelet", Operation: metav1.ManagedFieldsOperationUpdate, FieldsType: "FieldsV1",
				FieldsV1: metav1.NewFieldsV1(`{"f:status":{"f:conditions":{},"f:images":{},"f:nodeInfo":{},"f:allocatable":{},"f:capacity":{}}}`)}},
		},
		Spec: corev1.NodeSpec{
			PodCIDR: "10.244.3.0/25", PodCIDRs: []string{"10.244.3.0/25"}, ProviderID: "digitalocean://482193771",
			Taints: []corev1.Taint{{Key: "dedicated", Value: "payments", Effect: corev1.TaintEffectPreferNoSchedule}},
		},
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8148184Ki"),
				corev1.ResourcePods: resource.MustParse("110"), corev1.ResourceEphemeralStorage: resource.MustParse("165089200Ki")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("3900m"), corev1.ResourceMemory: resource.MustParse("6694Mi"),
				corev1.ResourcePods: resource.MustParse("110"), corev1.ResourceEphemeralStorage: resource.MustParse("152146206469")},
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: name}, {Type: corev1.NodeInternalIP, Address: "10.116.0.5"},
				{Type: corev1.NodeExternalIP, Address: "203.0.113.10"}},
			DaemonEndpoints: corev1.NodeDaemonEndpoints{KubeletEndpoint: corev1.DaemonEndpoint{Port: 10250}},
			NodeInfo: corev1.NodeSystemInfo{MachineID: "7f3c0a9b1d2e4f60", SystemUUID: "7f3c0a9b-1d2e-4f60-8a1b-2c3d4e5f6a7b", BootID: "0b1c2d3e-4f5a-6b7c-8d9e-0f1a2b3c4d5e",
				KernelVersion: "6.12.113+deb13-amd64", OSImage: "Debian GNU/Linux 13 (trixie)", ContainerRuntimeVersion: "containerd://2.3.6",
				KubeletVersion: "v1.37.2", OperatingSystem: "linux", Architecture: "amd64"},
			VolumesInUse:    []corev1.UniqueVolumeName{"kubernetes.io/csi/dobs.csi.digitalocean.com^1f2e3d4c-5b6a-7980-a1b2-c3d4e5f6a7b8"},
			VolumesAttached: []corev1.AttachedVolume{{Name: "kubernetes.io/csi/dobs.csi.digitalocean.com^1f2e3d4c-5b6a-7980-a1b2-c3d4e5f6a7b8", DevicePath: ""}},
		},
	}
	for _, c := range []struct {
		t      corev1.NodeConditionType
		s      corev1.ConditionStatus
		reason string
	}{
		{corev1.NodeNetworkUnavailable, corev1.ConditionFalse, "CiliumIsUp"},
		{corev1.NodeMemoryPressure, corev1.ConditionFalse, "KubeletHasSufficientMemory"},
		{corev1.NodeDiskPressure, corev1.ConditionFalse, "KubeletHasNoDiskPressure"},
		{corev1.NodePIDPressure, corev1.ConditionFalse, "KubeletHasSufficientPID"},
		{corev1.NodeReady, corev1.ConditionTrue, "KubeletReady"},
		{"doks.kubernetes.io/CiliumAgentReady", corev1.ConditionTrue, "EndpointOK"},
	} {
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: c.t, Status: c.s, Reason: c.reason,
			Message: "kubelet is posting ready status", LastHeartbeatTime: now, LastTransitionTime: now})
	}
	for i := range 40 { // kubelets report up to 50 images by default
		n.Status.Images = append(n.Status.Images, corev1.ContainerImage{
			Names: []string{
				fmt.Sprintf("registry.example.com/team-%d/service-%d@sha256:%064x", i%7, i, i*7919),
				fmt.Sprintf("registry.example.com/team-%d/service-%d:1.%d.%d", i%7, i, i%13, i%5),
			},
			SizeBytes: int64(40_000_000 + i*1_234_567),
		})
	}
	return n
}

// podVariants covers the pod states ConvertPod and Build distinguish.
func podVariants(t testing.TB) []*corev1.Pod {
	base := realisticPod(t)
	deleting := base.DeepCopy()
	deleting.Name += "-deleting"
	ts := metav1.NewTime(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	deleting.DeletionTimestamp, deleting.DeletionGracePeriodSeconds = &ts, ptr(int64(30))

	pending := base.DeepCopy()
	pending.Name += "-pending"
	pending.Spec.NodeName = ""
	pending.Status = corev1.PodStatus{Phase: corev1.PodPending, Reason: "Unschedulable"}

	crash := base.DeepCopy()
	crash.Name += "-crash"
	crash.Status.ContainerStatuses[0].Ready = false
	crash.Status.ContainerStatuses[0].RestartCount = 17
	crash.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 5m0s"}}

	failed := base.DeepCopy()
	failed.Name += "-failed"
	failed.Status.Phase = corev1.PodFailed
	failed.Status.Reason = "Evicted"
	failed.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 2}}

	sidecar := base.DeepCopy()
	sidecar.Name += "-sidecar"
	sidecar.Namespace = "kube-system"
	always := corev1.ContainerRestartPolicyAlways
	sidecar.Spec.InitContainers[0].RestartPolicy = &always
	sidecar.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")}
	sidecar.Status.ContainerStatuses = nil

	return []*corev1.Pod{base, deleting, pending, crash, failed, sidecar}
}

// deploymentVariants covers every status and the spec and metadata states ConvertDeployment reads.
func deploymentVariants(t testing.TB) []*appsv1.Deployment {
	variant := func(suffix string, mutate func(*appsv1.Deployment)) *appsv1.Deployment {
		d := realisticDeployment(t)
		d.Name += suffix
		mutate(d)
		return d
	}
	ts := metav1.NewTime(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	return []*appsv1.Deployment{
		variant("", func(*appsv1.Deployment) {}),
		variant("-stale", func(d *appsv1.Deployment) { d.Generation++ }),
		variant("-rolling", func(d *appsv1.Deployment) { d.Status.Replicas, d.Status.UpdatedReplicas = 4, 1 }),
		variant("-degraded", func(d *appsv1.Deployment) { d.Status.ReadyReplicas, d.Status.AvailableReplicas = 2, 1 }),
		variant("-stalled", func(d *appsv1.Deployment) {
			d.Status.Conditions[1].Status, d.Status.Conditions[1].Reason = corev1.ConditionFalse, "ProgressDeadlineExceeded"
		}),
		variant("-paused", func(d *appsv1.Deployment) { d.Spec.Paused = true }),
		variant("-zero", func(d *appsv1.Deployment) {
			d.Spec.Replicas, d.Status = ptr(int32(0)), appsv1.DeploymentStatus{ObservedGeneration: d.Generation}
		}),
		variant("-default-replicas", func(d *appsv1.Deployment) { d.Spec.Replicas = nil }),
		variant("-deleting", func(d *appsv1.Deployment) { d.DeletionTimestamp = &ts }),
		variant("-recreate", func(d *appsv1.Deployment) {
			d.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
			d.Namespace, d.Labels = "kube-system", nil
		}),
	}
}

func trimDeployment(t testing.TB, d *appsv1.Deployment) *appsv1.Deployment {
	t.Helper()
	out, err := TrimDeployment(d.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	return out.(*appsv1.Deployment)
}

func ptr[T any](v T) *T { return &v }

func trimPod(t testing.TB, p *corev1.Pod) *corev1.Pod {
	t.Helper()
	out, err := TrimPod(p.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	return out.(*corev1.Pod)
}

func trimNode(t testing.TB, n *corev1.Node) *corev1.Node {
	t.Helper()
	out, err := TrimNode(n.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	return out.(*corev1.Node)
}

// TestTrimPreservesEverythingRead checks that every value ClusterView derives from cached Pods,
// Nodes and Deployments is identical with and without TrimPod/TrimNode/TrimDeployment.
func TestTrimPreservesEverythingRead(t *testing.T) {
	pods := podVariants(t)
	nodeA, nodeB := realisticNode("pool-general-7f3k2"), realisticNode("pool-general-9x1q8")
	nodeB.Labels["doks.digitalocean.com/node-pool"] = "pool-batch"
	nodeB.Status.Conditions[4].Status = corev1.ConditionFalse
	nodes := []corev1.Node{*nodeA, *nodeB}

	var tPods []corev1.Pod
	var fullPods []corev1.Pod
	for _, p := range pods {
		tp := trimPod(t, p)
		fullPods, tPods = append(fullPods, *p), append(tPods, *tp)

		equal(t, p.Name+": ConvertPod", ConvertPod(p), ConvertPod(tp))
		equal(t, p.Name+": IndexPodNodeName", IndexPodNodeName(p), IndexPodNodeName(tp))
		equal(t, p.Name+": IndexPodDeployment", []string{"checkout"}, IndexPodDeployment(tp))
		equal(t, p.Name+": podRequests", podRequests(p), podRequests(tp))
		equal(t, p.Name+": predicate fields", []any{p.Namespace, p.Name, p.Status.Phase, p.Spec.NodeName},
			[]any{tp.Namespace, tp.Name, tp.Status.Phase, tp.Spec.NodeName})
		equal(t, p.Name+": cache identity", []any{p.UID, p.ResourceVersion, p.DeletionTimestamp},
			[]any{tp.UID, tp.ResourceVersion, tp.DeletionTimestamp})
	}
	var tNodes []corev1.Node
	for i := range nodes {
		tn := trimNode(t, &nodes[i])
		tNodes = append(tNodes, *tn)
		equal(t, nodes[i].Name+": ConvertNode", ConvertNode(&nodes[i]), ConvertNode(tn))
		equal(t, nodes[i].Name+": IsNodeReady", IsNodeReady(&nodes[i]), IsNodeReady(tn))
		equal(t, nodes[i].Name+": labels (node selector, predicate)", nodes[i].Labels, tn.Labels)
	}
	var deps, tDeps []appsv1.Deployment
	seen := map[string]bool{}
	for _, d := range deploymentVariants(t) {
		td := trimDeployment(t, d)
		deps, tDeps = append(deps, *d), append(tDeps, *td)
		seen[DeploymentStatus(d)] = true
		equal(t, d.Name+": ConvertDeployment", ConvertDeployment(d), ConvertDeployment(td))
		equal(t, d.Name+": labels (deployment selector)", d.Labels, td.Labels)
		equal(t, d.Name+": cache identity", []any{d.Namespace, d.Name, d.UID, d.ResourceVersion, d.Generation, d.DeletionTimestamp},
			[]any{td.Namespace, td.Name, td.UID, td.ResourceVersion, td.Generation, td.DeletionTimestamp})
	}
	if len(seen) != len(allDeploymentStatuses) {
		t.Errorf("deployment variants only cover statuses %v", seen)
	}

	now := time.Unix(0, 0)
	for name, f := range map[string]Filter{
		"no filter":           {},
		"namespace":           {Namespaces: []string{"shop"}},
		"node selector":       {NodeSelector: labels.SelectorFromSet(labels.Set{"doks.digitalocean.com/node-pool": "pool-general"})},
		"deployment selector": {DeploymentSelector: labels.SelectorFromSet(labels.Set{"team": "payments"})},
	} {
		equal(t, "Build/"+name, Build(nodes, fullPods, f, now), Build(tNodes, tPods, f, now))
		list, sum := BuildDeployments(deps, f)
		tList, tSum := BuildDeployments(tDeps, f)
		equal(t, "BuildDeployments/"+name, list, tList)
		equal(t, "BuildDeployments summary/"+name, sum, tSum)
	}
}

func equal(t *testing.T, what string, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%s differs after trimming:\n full:    %#v\n trimmed: %#v", what, want, got)
	}
}

func TestTrimDropsUnreadFields(t *testing.T) {
	p := trimPod(t, realisticPod(t))
	if p.Annotations != nil || len(p.Labels) != 1 || p.ManagedFields != nil || len(p.OwnerReferences) != 1 || p.OwnerReferences[0].UID != "" ||
		p.Spec.Volumes != nil || p.Spec.Containers[0].Env != nil || p.Spec.Containers[0].LivenessProbe != nil ||
		p.Status.Conditions != nil || p.Status.ContainerStatuses[0].ImageID != "" {
		t.Errorf("pod kept unread fields: %+v", p)
	}
	n := trimNode(t, realisticNode("n"))
	if n.Status.Images != nil || n.Annotations != nil || n.ManagedFields != nil || n.Status.VolumesAttached != nil {
		t.Errorf("node kept unread fields: %+v", n)
	}

	full := realisticDeployment(t)
	d := trimDeployment(t, full)
	if d.Annotations != nil {
		t.Errorf("deployment kept annotations: %v", d.Annotations)
	}
	if len(d.Spec.Template.Annotations) != 0 || len(d.Spec.Template.Spec.InitContainers) != 0 || len(d.Spec.Template.Spec.Volumes) != 0 ||
		d.ManagedFields != nil || d.Spec.Selector != nil {
		t.Errorf("deployment kept unread fields: %+v", d)
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Env != nil || c.EnvFrom != nil {
			t.Errorf("container %s kept env: %v %v", c.Name, c.Env, c.EnvFrom)
		}
		equal(t, "container "+c.Name, corev1.Container{Name: c.Name, Image: c.Image}, c)
	}
	// Whatever field it might hide in, the env value must be gone.
	if !strings.Contains(full.Annotations[corev1.LastAppliedConfigAnnotation], fakeEnvValue) || !strings.Contains(mustJSON(t, full.Spec), fakeEnvValue) {
		t.Fatal("testdata/deployment.json no longer has the fake env value in both its spec and last-applied-configuration")
	}
	if s := mustJSON(t, d); strings.Contains(s, fakeEnvValue) {
		t.Errorf("trimmed deployment still contains an env value: %s", s)
	}
}

func mustJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The transforms may share maps and slices with their input, but must not modify it.
func TestTrimDeploymentLeavesInputUnchanged(t *testing.T) {
	d := realisticDeployment(t)
	if _, err := TrimDeployment(d); err != nil {
		t.Fatal(err)
	}
	equal(t, "input", realisticDeployment(t), d)
}

func TestTrimPassesOtherTypesThrough(t *testing.T) {
	tomb := toolscache.DeletedFinalStateUnknown{Key: "ns/x"}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x", Annotations: map[string]string{"a": "b"}}}
	transforms := map[string]toolscache.TransformFunc{"TrimPod": TrimPod, "TrimNode": TrimNode, "TrimDeployment": TrimDeployment}
	for _, obj := range []any{tomb, cm, &appsv1.ReplicaSet{Spec: appsv1.ReplicaSetSpec{MinReadySeconds: 5}}} {
		for name, tr := range transforms {
			got, err := tr(obj)
			if err != nil || !reflect.DeepEqual(got, obj) {
				t.Errorf("%s changed %T: %v %v", name, obj, got, err)
			}
		}
	}
	// Each transform leaves the types of the others alone.
	for _, tc := range []struct {
		obj  any
		skip string
	}{{realisticPod(t), "TrimPod"}, {realisticNode("n"), "TrimNode"}, {realisticDeployment(t), "TrimDeployment"}} {
		for name, tr := range transforms {
			if name == tc.skip {
				continue
			}
			if got, err := tr(tc.obj); err != nil || got != tc.obj {
				t.Errorf("%s changed %T (err %v)", name, tc.obj, err)
			}
		}
	}
}

// BenchmarkCachedBytesPerObject estimates the heap each cached Pod, Node and Deployment costs, as
// stored by an informer (a client-go indexer with the Pod indexes the operator registers), with
// no transform, with only managed fields stripped, and with TrimPod/TrimNode/TrimDeployment. Run with:
//
//	go test ./internal/cluster -run '^$' -bench CachedBytesPerObject -benchtime 3x
func BenchmarkCachedBytesPerObject(b *testing.B) {
	const count = 5000
	// Objects are decoded from JSON one by one, as an informer does, so each has its own strings
	// (a DeepCopy would share string bytes between copies and understate the cost).
	podJSON, err := json.Marshal(realisticPod(b))
	if err != nil {
		b.Fatal(err)
	}
	nodeJSON, err := json.Marshal(realisticNode("pool-general-7f3k2"))
	if err != nil {
		b.Fatal(err)
	}
	depJSON, err := json.Marshal(realisticDeployment(b))
	if err != nil {
		b.Fatal(err)
	}
	strip := cache.TransformStripManagedFields()
	transforms := []struct {
		name            string
		pod, node, depl toolscache.TransformFunc
	}{
		{"none", nil, nil, nil},
		{"strip-managed-fields", strip, strip, strip},
		{"trim", TrimPod, TrimNode, TrimDeployment},
	}
	for _, tr := range transforms {
		b.Run("pod/"+tr.name, func(b *testing.B) {
			b.ReportMetric(measure(b, count, func(i int) any {
				p := &corev1.Pod{}
				if err := json.Unmarshal(podJSON, p); err != nil {
					b.Fatal(err)
				}
				p.Name, p.UID = fmt.Sprintf("%s-%d", p.Name, i), types.UID(fmt.Sprintf("uid-%d", i))
				return apply(b, tr.pod, p)
			}), "bytes/pod")
		})
		b.Run("node/"+tr.name, func(b *testing.B) {
			b.ReportMetric(measure(b, count, func(i int) any {
				n := &corev1.Node{}
				if err := json.Unmarshal(nodeJSON, n); err != nil {
					b.Fatal(err)
				}
				n.Name, n.UID = fmt.Sprintf("%s-%d", n.Name, i), types.UID(fmt.Sprintf("uid-%d", i))
				return apply(b, tr.node, n)
			}), "bytes/node")
		})
		b.Run("deployment/"+tr.name, func(b *testing.B) {
			b.ReportMetric(measure(b, count, func(i int) any {
				d := &appsv1.Deployment{}
				if err := json.Unmarshal(depJSON, d); err != nil {
					b.Fatal(err)
				}
				d.Name, d.UID = fmt.Sprintf("%s-%d", d.Name, i), types.UID(fmt.Sprintf("uid-%d", i))
				return apply(b, tr.depl, d)
			}), "bytes/deployment")
		})
	}
}

func apply(b *testing.B, tr toolscache.TransformFunc, obj any) any {
	if tr == nil {
		return obj
	}
	out, err := tr(obj)
	if err != nil {
		b.Fatal(err)
	}
	return out
}

// measure returns the average heap growth per object after storing count objects in an
// indexer, averaged over b.N runs.
func measure(b *testing.B, count int, newObj func(int) any) float64 {
	var total float64
	for range b.N {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		idx := toolscache.NewIndexer(toolscache.MetaNamespaceKeyFunc, toolscache.Indexers{
			PodNodeNameIndex: func(obj any) ([]string, error) {
				if p, ok := obj.(*corev1.Pod); ok && p.Spec.NodeName != "" {
					return []string{p.Spec.NodeName}, nil
				}
				return nil, nil
			},
			PodDeploymentIndex: func(obj any) ([]string, error) {
				if p, ok := obj.(*corev1.Pod); ok {
					return IndexPodDeployment(p), nil
				}
				return nil, nil
			},
		})
		for i := range count {
			if err := idx.Add(newObj(i)); err != nil {
				b.Fatal(err)
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		total += float64(after.HeapAlloc-before.HeapAlloc) / float64(count)
		runtime.KeepAlive(idx)
	}
	return total / float64(b.N)
}
