package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

// viewClient returns a fake client holding a ClusterView "v" with the given spec, plus objs.
func viewClient(t *testing.T, spec cvv1.ClusterViewSpec, objs ...client.Object) client.Client {
	t.Helper()
	cv := &cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: "v", Generation: 1}, Spec: spec}
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cv).WithObjects(objs...).
		WithStatusSubresource(&cvv1.ClusterView{}).Build()
}

func stalled(d *appsv1.Deployment) {
	for i := range d.Status.Conditions {
		if d.Status.Conditions[i].Type == appsv1.DeploymentProgressing {
			d.Status.Conditions[i].Status = corev1.ConditionFalse
			d.Status.Conditions[i].Reason = "ProgressDeadlineExceeded"
		}
	}
}

func TestReconcileDeploymentStatus(t *testing.T) {
	c := viewClient(t, cvv1.ClusterViewSpec{},
		clustertest.Deployment("b", "degraded", 3, 1, nil),
		clustertest.Deployment("a", "ok-1", 2, 2, nil),
		clustertest.Deployment("a", "ok-2", 1, 1, nil),
		with(clustertest.Deployment("a", "stalled", 2, 1, nil), stalled),
		with(clustertest.Deployment("a", "rolling", 2, 2, nil), func(d *appsv1.Deployment) { d.Generation++ }),
		with(clustertest.Deployment("a", "paused", 2, 2, nil), func(d *appsv1.Deployment) { d.Spec.Paused = true }),
		clustertest.Deployment("a", "zero", 0, 0, nil),
		clustertest.DeploymentPod("a", "ok-1", "ok-1-x", "", corev1.PodRunning, 0),
	)
	_, got, err := reconcileOnce(t, &ClusterViewReconciler{Client: c}, c)
	if err != nil {
		t.Fatal(err)
	}
	st := got.Status
	if want := (cvv1.DeploymentStatusCounts{Available: 2, Progressing: 1, Degraded: 1, Stalled: 1, Paused: 1, ScaledToZero: 1}); st.DeploymentCount != 7 || st.DeploymentStatuses != want {
		t.Errorf("count=%d statuses=%+v, want 7 and %+v", st.DeploymentCount, st.DeploymentStatuses, want)
	}
	if want := []cvv1.UnhealthyDeployment{
		{Namespace: "a", Name: "stalled", Status: cluster.DeploymentStalled},
		{Namespace: "b", Name: "degraded", Status: cluster.DeploymentDegraded},
	}; !slices.Equal(st.UnhealthyDeployments, want) || st.UnhealthyDeploymentsOmitted != 0 {
		t.Errorf("unhealthy=%+v omitted=%d, want %+v and 0", st.UnhealthyDeployments, st.UnhealthyDeploymentsOmitted, want)
	}
	if st.PodCount != 1 {
		t.Errorf("podCount = %d, want 1", st.PodCount)
	}
	cond := meta.FindStatusCondition(st.Conditions, cvv1.ConditionReady)
	if cond == nil || cond.Message != "Observing 0 nodes, 1 pods and 7 deployments" {
		t.Errorf("Ready condition = %+v", cond)
	}
}

func TestReconcileBoundsUnhealthyDeployments(t *testing.T) {
	// "a-ok" sorts first and must not take up a place in the list.
	objs := []client.Object{clustertest.Deployment("ns", "a-ok", 1, 1, nil)}
	for i := range cvv1.MaxStatusUnhealthyDeployments + 3 {
		objs = append(objs, clustertest.Deployment("ns", fmt.Sprintf("d-%03d", i), 1, 0, nil))
	}
	c := viewClient(t, cvv1.ClusterViewSpec{}, objs...)
	r := &ClusterViewReconciler{Client: c}
	_, got, err := reconcileOnce(t, r, c)
	if err != nil {
		t.Fatal(err)
	}
	st := got.Status
	if len(st.UnhealthyDeployments) != cvv1.MaxStatusUnhealthyDeployments || st.UnhealthyDeploymentsOmitted != 3 ||
		st.DeploymentStatuses.Degraded != cvv1.MaxStatusUnhealthyDeployments+3 {
		t.Fatalf("listed=%d omitted=%d statuses=%+v", len(st.UnhealthyDeployments), st.UnhealthyDeploymentsOmitted, st.DeploymentStatuses)
	}
	first, last := st.UnhealthyDeployments[0].Name, st.UnhealthyDeployments[len(st.UnhealthyDeployments)-1].Name
	if first != "d-000" || last != fmt.Sprintf("d-%03d", cvv1.MaxStatusUnhealthyDeployments-1) {
		t.Errorf("not the first unhealthy deployments by name: %s … %s", first, last)
	}
	if cond := meta.FindStatusCondition(st.Conditions, cvv1.ConditionReady); cond == nil || !strings.Contains(cond.Message, "3 omitted") {
		t.Errorf("Ready condition = %+v", cond)
	}

	// Exactly at the limit, nothing is omitted.
	for _, o := range objs[len(objs)-3:] {
		if err := c.Delete(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	if _, got, err = reconcileOnce(t, r, c); err != nil {
		t.Fatal(err)
	}
	if n, omitted := len(got.Status.UnhealthyDeployments), got.Status.UnhealthyDeploymentsOmitted; n != cvv1.MaxStatusUnhealthyDeployments || omitted != 0 {
		t.Errorf("at the limit: listed=%d omitted=%d", n, omitted)
	}
}

func TestReconcileDeploymentFilters(t *testing.T) {
	web, db := map[string]string{"tier": "web"}, map[string]string{"tier": "db"}
	selectWeb := &metav1.LabelSelector{MatchLabels: web}
	for _, tc := range []struct {
		name  string
		spec  cvv1.ClusterViewSpec
		want  []string // every deployment is unhealthy, so the list shows which are selected
		nodes int32
	}{
		{"no filter", cvv1.ClusterViewSpec{}, []string{"a/db", "a/web", "b/web"}, 1},
		{"namespace", cvv1.ClusterViewSpec{Namespaces: []string{"a"}}, []string{"a/db", "a/web"}, 1},
		{"selector", cvv1.ClusterViewSpec{DeploymentSelector: selectWeb}, []string{"a/web", "b/web"}, 1},
		{"namespace and selector", cvv1.ClusterViewSpec{Namespaces: []string{"a"}, DeploymentSelector: selectWeb}, []string{"a/web"}, 1},
		{"empty selector", cvv1.ClusterViewSpec{DeploymentSelector: &metav1.LabelSelector{}}, []string{"a/db", "a/web", "b/web"}, 1},
		{"node selector matching no node", cvv1.ClusterViewSpec{NodeSelector: selectWeb}, []string{"a/db", "a/web", "b/web"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := viewClient(t, tc.spec, clustertest.Node("n1", true, nil),
				clustertest.Deployment("a", "web", 1, 0, web),
				clustertest.Deployment("a", "db", 1, 0, db),
				clustertest.Deployment("b", "web", 1, 0, web))
			_, got, err := reconcileOnce(t, &ClusterViewReconciler{Client: c}, c)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, d := range got.Status.UnhealthyDeployments {
				names = append(names, d.Namespace+"/"+d.Name)
			}
			if !slices.Equal(names, tc.want) || int(got.Status.DeploymentCount) != len(tc.want) {
				t.Errorf("selected %v (count %d), want %v", names, got.Status.DeploymentCount, tc.want)
			}
			if got.Status.NodeCount != tc.nodes {
				t.Errorf("nodeCount = %d, want %d", got.Status.NodeCount, tc.nodes)
			}
		})
	}
}

func TestReconcileInvalidDeploymentSelectorClearsSummary(t *testing.T) {
	objs := []client.Object{clustertest.Node("n1", true, nil)}
	for i := range cvv1.MaxStatusUnhealthyDeployments + 1 {
		objs = append(objs, clustertest.Deployment("ns", fmt.Sprintf("d-%03d", i), 1, 0, nil))
	}
	c := viewClient(t, cvv1.ClusterViewSpec{}, objs...)
	r := &ClusterViewReconciler{Client: c}
	_, got, err := reconcileOnce(t, r, c)
	if err != nil || got.Status.DeploymentCount == 0 || got.Status.UnhealthyDeploymentsOmitted != 1 {
		t.Fatalf("valid spec: err=%v status=%+v", err, got.Status)
	}

	got.Spec.DeploymentSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "k", Operator: "Nope"}}}
	got.Generation = 2
	if err := c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	res, got, err := reconcileOnce(t, r, c)
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("res=%+v err=%v, want no requeue and no error", res, err)
	}
	st := got.Status
	if st.DeploymentCount != 0 || st.DeploymentStatuses != (cvv1.DeploymentStatusCounts{}) ||
		len(st.UnhealthyDeployments) != 0 || st.UnhealthyDeploymentsOmitted != 0 || st.NodeCount != 0 {
		t.Errorf("summary not cleared: %+v", st)
	}
	cond := meta.FindStatusCondition(st.Conditions, cvv1.ConditionReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != ReasonInvalidSpec || !strings.Contains(cond.Message, "deploymentSelector") {
		t.Errorf("Ready condition = %+v", cond)
	}
}

func TestReconcileWritesDeploymentChangesOnly(t *testing.T) {
	ctx := context.Background()
	dep := clustertest.Deployment("ns", "d", 3, 1, nil)
	c := viewClient(t, cvv1.ClusterViewSpec{RefreshInterval: &metav1.Duration{Duration: time.Minute}}, dep)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := &ClusterViewReconciler{Client: c, Now: func() time.Time { return now }}
	_, got, err := reconcileOnce(t, r, c)
	if err != nil || got.Status.DeploymentStatuses.Degraded != 1 {
		t.Fatalf("err=%v status=%+v", err, got.Status)
	}
	rv := got.ResourceVersion

	setAvailable := func(n int32) {
		t.Helper()
		if err := c.Get(ctx, client.ObjectKeyFromObject(dep), dep); err != nil {
			t.Fatal(err)
		}
		dep.Status.ReadyReplicas, dep.Status.AvailableReplicas = n, n
		if err := c.Status().Update(ctx, dep); err != nil {
			t.Fatal(err)
		}
	}

	// Still Degraded: nothing in the summary changes.
	setAvailable(2)
	now = now.Add(time.Second)
	if _, got, err = reconcileOnce(t, r, c); err != nil || got.ResourceVersion != rv {
		t.Errorf("status rewritten although the summary didn't change (err=%v)", err)
	}

	setAvailable(3)
	now = now.Add(time.Second)
	_, got, err = reconcileOnce(t, r, c)
	if err != nil || got.ResourceVersion == rv || got.Status.DeploymentStatuses != (cvv1.DeploymentStatusCounts{Available: 1}) || len(got.Status.UnhealthyDeployments) != 0 {
		t.Errorf("change not written: err=%v status=%+v", err, got.Status)
	}
}

// Deployment events map to every view covering the namespace, including those whose
// deploymentSelector doesn't match the deployment's labels.
func TestViewsForNamespaced(t *testing.T) {
	var objs []client.Object
	for name, spec := range map[string]cvv1.ClusterViewSpec{
		"all":            {},
		"a":              {Namespaces: []string{"a"}},
		"a-and-b":        {Namespaces: []string{"b", "a"}},
		"b":              {Namespaces: []string{"b"}},
		"a-other-labels": {Namespaces: []string{"a"}, DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "db"}}},
	} {
		objs = append(objs, &cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
	}
	r := &ClusterViewReconciler{Client: fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()}
	var names []string
	for _, req := range r.viewsForNamespaced(context.Background(), clustertest.Deployment("a", "web", 1, 1, map[string]string{"tier": "web"})) {
		names = append(names, req.Name)
	}
	slices.Sort(names)
	if want := []string{"a", "a-and-b", "a-other-labels", "all"}; !slices.Equal(names, want) {
		t.Errorf("mapped to %v, want %v", names, want)
	}
}
