package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

// reconcileOnce runs one reconcile of the ClusterView "v" and returns the stored object.
func reconcileOnce(t *testing.T, r *ClusterViewReconciler, c client.Client) (reconcile.Result, *cvv1.ClusterView, error) {
	t.Helper()
	ctx := context.Background()
	key := types.NamespacedName{Name: "v"}
	res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	var got cvv1.ClusterView
	if gerr := c.Get(ctx, key, &got); gerr != nil {
		t.Fatal(gerr)
	}
	return res, &got, err
}

// An invalid spec must not leave the previous spec's summary in status marked as current, and
// must not rewrite status on every heartbeat while it stays invalid.
func TestReconcileInvalidSpecClearsSummary(t *testing.T) {
	ctx := context.Background()
	cv := &cvv1.ClusterView{
		ObjectMeta: metav1.ObjectMeta{Name: "v", Generation: 1},
		Spec:       cvv1.ClusterViewSpec{RefreshInterval: &metav1.Duration{Duration: time.Minute}},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(cv, clustertest.Node("n1", true, nil), clustertest.Pod("default", "p", "n1", corev1.PodRunning, 0)).
		WithStatusSubresource(&cvv1.ClusterView{}).
		Build()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := &ClusterViewReconciler{Client: c, Now: func() time.Time { return now }}

	_, got, err := reconcileOnce(t, r, c)
	if err != nil || got.Status.NodeCount != 1 || got.Status.PodCount != 1 || len(got.Status.Nodes) != 1 {
		t.Fatalf("valid spec: err=%v status=%+v", err, got.Status)
	}

	// The spec becomes invalid (generation 2).
	got.Spec.NodeSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "k", Operator: "Nope"}}}
	got.Generation = 2
	if err := c.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	res, got, err := reconcileOnce(t, r, c)
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("invalid spec: res=%+v err=%v, want no requeue and no error", res, err)
	}
	st := got.Status
	if st.NodeCount != 0 || st.ReadyNodes != 0 || st.PodCount != 0 || st.PodPhases != (cvv1.PodPhaseCounts{}) || len(st.Nodes) != 0 {
		t.Errorf("summary not cleared for invalid spec: %+v", st)
	}
	if st.ObservedGeneration != 2 {
		t.Errorf("observedGeneration = %d, want 2", st.ObservedGeneration)
	}
	cond := meta.FindStatusCondition(st.Conditions, cvv1.ConditionReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != ReasonInvalidSpec || cond.ObservedGeneration != 2 {
		t.Errorf("Ready condition = %+v", cond)
	}

	// Long after the refresh interval, with nothing changed: no heartbeat write.
	rv := got.ResourceVersion
	now = now.Add(time.Hour)
	_, got, err = reconcileOnce(t, r, c)
	if err != nil || got.ResourceVersion != rv {
		t.Errorf("status rewritten while the spec stays invalid (err=%v)", err)
	}
}

// A failure to build the snapshot is reported in status and returned for retry; the previous
// summary and observedGeneration stay as the last successfully computed values.
func TestReconcileSnapshotFailure(t *testing.T) {
	ctx := context.Background()
	cv := &cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: "v", Generation: 1}}
	failPods := false
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(cv, clustertest.Node("n1", true, nil), clustertest.Pod("default", "p", "n1", corev1.PodRunning, 0)).
		WithStatusSubresource(&cvv1.ClusterView{}).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*corev1.PodList); ok && failPods {
					return errors.New("cache unavailable")
				}
				return c.List(ctx, list, opts...)
			},
		}).
		Build()
	r := &ClusterViewReconciler{Client: c}

	if _, got, err := reconcileOnce(t, r, c); err != nil || got.Status.PodCount != 1 {
		t.Fatalf("healthy reconcile: err=%v status=%+v", err, got.Status)
	}

	failPods = true
	var latest cvv1.ClusterView
	if err := c.Get(ctx, types.NamespacedName{Name: "v"}, &latest); err != nil {
		t.Fatal(err)
	}
	latest.Generation = 2
	if err := c.Update(ctx, &latest); err != nil {
		t.Fatal(err)
	}
	_, got, err := reconcileOnce(t, r, c)
	if err == nil || !strings.Contains(err.Error(), "cache unavailable") {
		t.Fatalf("err = %v, want the snapshot error returned for retry", err)
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, cvv1.ConditionReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != ReasonSnapshotFailed || !strings.Contains(cond.Message, "cache unavailable") {
		t.Errorf("Ready condition = %+v, want False/SnapshotFailed", cond)
	}
	if got.Status.PodCount != 1 || got.Status.ObservedGeneration != 1 {
		t.Errorf("last good summary not kept: podCount=%d observedGeneration=%d", got.Status.PodCount, got.Status.ObservedGeneration)
	}

	// Once the cache recovers, the next reconcile reports Ready again.
	failPods = false
	_, got, err = reconcileOnce(t, r, c)
	cond = meta.FindStatusCondition(got.Status.Conditions, cvv1.ConditionReady)
	if err != nil || cond == nil || cond.Status != metav1.ConditionTrue || got.Status.ObservedGeneration != 2 {
		t.Errorf("after recovery: err=%v condition=%+v observedGeneration=%d", err, cond, got.Status.ObservedGeneration)
	}
}

func TestApplySnapshotBoundsNodes(t *testing.T) {
	n := cvv1.MaxStatusNodes + 2
	snap := cluster.Snapshot{Summary: cluster.Summary{Nodes: n, ReadyNodes: n}}
	for i := range n {
		snap.Nodes = append(snap.Nodes, cluster.Node{Name: fmt.Sprintf("node-%05d", i), Ready: true})
	}
	var st cvv1.ClusterViewStatus
	applySnapshot(&st, snap)
	if len(st.Nodes) != cvv1.MaxStatusNodes || st.NodesOmitted != 2 || st.NodeCount != int32(n) {
		t.Fatalf("nodes listed=%d omitted=%d count=%d", len(st.Nodes), st.NodesOmitted, st.NodeCount)
	}
	if st.Nodes[0].Name != "node-00000" || st.Nodes[len(st.Nodes)-1].Name != fmt.Sprintf("node-%05d", cvv1.MaxStatusNodes-1) {
		t.Errorf("not the first nodes by name: %s … %s", st.Nodes[0].Name, st.Nodes[len(st.Nodes)-1].Name)
	}

	// A later snapshot that fits resets the omitted count.
	applySnapshot(&st, cluster.Snapshot{Summary: cluster.Summary{Nodes: 1}, Nodes: []cluster.Node{{Name: "a"}}})
	if len(st.Nodes) != 1 || st.NodesOmitted != 0 {
		t.Errorf("after small snapshot: listed=%d omitted=%d", len(st.Nodes), st.NodesOmitted)
	}
}

func TestReconcileReportsOmittedNodes(t *testing.T) {
	objs := []client.Object{&cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: "v"}}}
	for i := range cvv1.MaxStatusNodes + 3 {
		objs = append(objs, clustertest.Node(fmt.Sprintf("node-%05d", i), true, nil))
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).WithStatusSubresource(&cvv1.ClusterView{}).Build()
	_, got, err := reconcileOnce(t, &ClusterViewReconciler{Client: c}, c)
	if err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, cvv1.ConditionReady)
	if got.Status.NodesOmitted != 3 || cond == nil || !strings.Contains(cond.Message, "3 omitted") {
		t.Errorf("nodesOmitted=%d condition=%+v", got.Status.NodesOmitted, cond)
	}
}

// The predicates must drop updates that can't change the summary and pass those that can.
func TestPredicatesFilterIrrelevantUpdates(t *testing.T) {
	pod := clustertest.Pod("ns", "p", "n1", corev1.PodRunning, 0)
	node := clustertest.Node("n1", true, map[string]string{"pool": "a"})
	dep := clustertest.Deployment("ns", "d", 3, 1, map[string]string{"tier": "web"})
	update := func(o, n client.Object) event.UpdateEvent { return event.UpdateEvent{ObjectOld: o, ObjectNew: n} }

	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"pod label change", podSummaryChanged.Update(update(pod, with(pod, func(p *corev1.Pod) { p.Labels = map[string]string{"x": "y"} }))), false},
		{"pod restart count", podSummaryChanged.Update(update(pod, with(pod, func(p *corev1.Pod) { p.Status.ContainerStatuses[0].RestartCount = 9 }))), false},
		{"pod phase change", podSummaryChanged.Update(update(pod, with(pod, func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }))), true},
		{"pod scheduled to a node", podSummaryChanged.Update(update(with(pod, func(p *corev1.Pod) { p.Spec.NodeName = "" }), pod)), true},
		{"pod create", podSummaryChanged.Create(event.CreateEvent{Object: pod}), true},
		{"pod delete", podSummaryChanged.Delete(event.DeleteEvent{Object: pod}), true},
		{"node heartbeat", nodeSummaryChanged.Update(update(node, with(node, func(n *corev1.Node) {
			n.Status.Conditions[0].LastHeartbeatTime = metav1.Now()
		}))), false},
		{"node annotation", nodeSummaryChanged.Update(update(node, with(node, func(n *corev1.Node) { n.Annotations = map[string]string{"a": "b"} }))), false},
		{"node readiness", nodeSummaryChanged.Update(update(node, with(node, func(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionFalse }))), true},
		{"node label (selector input)", nodeSummaryChanged.Update(update(node, with(node, func(n *corev1.Node) { n.Labels["pool"] = "b" }))), true},
		{"node create", nodeSummaryChanged.Create(event.CreateEvent{Object: node}), true},
		{"node delete", nodeSummaryChanged.Delete(event.DeleteEvent{Object: node}), true},
		{"deployment resync", deploymentSummaryChanged.Update(update(dep, dep)), false},
		{"deployment replica counts", deploymentSummaryChanged.Update(update(dep, with(dep, func(d *appsv1.Deployment) {
			d.Status.ReadyReplicas, d.Status.AvailableReplicas, d.Status.UnavailableReplicas = 2, 2, 1
		}))), false},
		{"deployment annotation", deploymentSummaryChanged.Update(update(dep, with(dep, func(d *appsv1.Deployment) { d.Annotations = map[string]string{"a": "b"} }))), false},
		{"deployment becomes available", deploymentSummaryChanged.Update(update(dep, with(dep, func(d *appsv1.Deployment) { d.Status.AvailableReplicas = 3 }))), true},
		{"deployment spec not yet observed", deploymentSummaryChanged.Update(update(dep, with(dep, func(d *appsv1.Deployment) { d.Generation++ }))), true},
		{"deployment label changed", deploymentSummaryChanged.Update(update(dep, with(dep, func(d *appsv1.Deployment) { d.Labels["tier"] = "db" }))), true},
		{"deployment label removed", deploymentSummaryChanged.Update(update(dep, with(dep, func(d *appsv1.Deployment) { d.Labels = nil }))), true},
		{"deployment create", deploymentSummaryChanged.Create(event.CreateEvent{Object: dep}), true},
		{"deployment delete", deploymentSummaryChanged.Delete(event.DeleteEvent{Object: dep}), true},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: passed=%v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// with returns a modified deep copy of obj.
func with[T client.Object](obj T, mutate func(T)) T {
	c := obj.DeepCopyObject().(T)
	mutate(c)
	return c
}
