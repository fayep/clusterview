package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	cvv1 "github.com/example/clusterview/api/v1alpha1"
	"github.com/example/clusterview/internal/cluster/clustertest"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := cvv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestReconcileWritesOnlyOnChangeOrHeartbeat checks the status-write policy with a fake client
// and a controllable clock. The envtest suite covers watches and real API semantics.
func TestReconcileWritesOnlyOnChangeOrHeartbeat(t *testing.T) {
	ctx := context.Background()
	cv := &cvv1.ClusterView{
		ObjectMeta: metav1.ObjectMeta{Name: "all", Generation: 1},
		Spec:       cvv1.ClusterViewSpec{RefreshInterval: &metav1.Duration{Duration: time.Minute}},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(cv, clustertest.Node("n1", true, nil), clustertest.Pod("default", "p", "n1", corev1.PodRunning, 0)).
		WithStatusSubresource(&cvv1.ClusterView{}).
		Build()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := &ClusterViewReconciler{Client: c, Now: func() time.Time { return now }}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "all"}}

	reconcileAndGet := func() (reconcile.Result, *cvv1.ClusterView) {
		t.Helper()
		res, err := r.Reconcile(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		var got cvv1.ClusterView
		if err := c.Get(ctx, req.NamespacedName, &got); err != nil {
			t.Fatal(err)
		}
		return res, &got
	}

	res, got := reconcileAndGet()
	if got.Status.NodeCount != 1 || got.Status.PodPhases.Running != 1 || got.Status.ObservedGeneration != 1 {
		t.Fatalf("status = %+v", got.Status)
	}
	if !meta.IsStatusConditionTrue(got.Status.Conditions, cvv1.ConditionReady) {
		t.Errorf("Ready condition not true: %+v", got.Status.Conditions)
	}
	if res.RequeueAfter != time.Minute {
		t.Errorf("requeueAfter = %v, want 1m", res.RequeueAfter)
	}
	rv := got.ResourceVersion

	// Nothing changed, interval not elapsed: no write, requeue for the remaining time.
	now = now.Add(20 * time.Second)
	res, got = reconcileAndGet()
	if got.ResourceVersion != rv {
		t.Error("status was rewritten although nothing changed")
	}
	if res.RequeueAfter != 40*time.Second {
		t.Errorf("requeueAfter = %v, want 40s", res.RequeueAfter)
	}

	// A relevant change is written immediately.
	if err := c.Create(ctx, clustertest.Pod("default", "q", "n1", corev1.PodPending, 0)); err != nil {
		t.Fatal(err)
	}
	_, got = reconcileAndGet()
	if got.Status.PodPhases.Pending != 1 || got.ResourceVersion == rv {
		t.Errorf("change not written: %+v", got.Status.PodPhases)
	}
	rv = got.ResourceVersion

	// Heartbeat: interval elapsed without changes -> lastSyncTime refreshed.
	now = now.Add(2 * time.Minute)
	_, got = reconcileAndGet()
	if got.ResourceVersion == rv || !got.Status.LastSyncTime.Time.Equal(now) {
		t.Errorf("heartbeat not written: lastSyncTime=%v now=%v", got.Status.LastSyncTime, now)
	}
}

func TestReconcileInvalidSpec(t *testing.T) {
	ctx := context.Background()
	cv := &cvv1.ClusterView{
		ObjectMeta: metav1.ObjectMeta{Name: "bad"},
		Spec: cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "k", Operator: "Nope"}},
		}},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cv).WithStatusSubresource(cv).Build()
	r := &ClusterViewReconciler{Client: c}

	res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "bad"}})
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("res=%+v err=%v, want no error and no requeue", res, err)
	}
	var got cvv1.ClusterView
	if err := c.Get(ctx, client.ObjectKey{Name: "bad"}, &got); err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, cvv1.ConditionReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != ReasonInvalidSpec {
		t.Errorf("condition = %+v", cond)
	}
}

func TestReconcileNotFound(t *testing.T) {
	r := &ClusterViewReconciler{Client: fake.NewClientBuilder().WithScheme(testScheme(t)).Build()}
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "gone"}}); err != nil {
		t.Errorf("unexpected error for deleted object: %v", err)
	}
}
