package cluster

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

// Progressing conditions as the deployment controller writes them.
var (
	newRSCreated  = progressing(corev1.ConditionTrue, "NewReplicaSetCreated")
	rsUpdated     = progressing(corev1.ConditionTrue, "ReplicaSetUpdated")
	rolledOut     = progressing(corev1.ConditionTrue, "NewReplicaSetAvailable")
	pausedCond    = progressing(corev1.ConditionUnknown, "DeploymentPaused")
	resumedCond   = progressing(corev1.ConditionUnknown, "DeploymentResumed")
	timedOut      = progressing(corev1.ConditionFalse, "ProgressDeadlineExceeded")
	rsCreateError = progressing(corev1.ConditionFalse, "ReplicaSetCreateError")
)

func progressing(s corev1.ConditionStatus, reason string) *appsv1.DeploymentCondition {
	return &appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: s, Reason: reason}
}

// counts holds status.replicas, updatedReplicas and availableReplicas.
type counts struct{ total, updated, available int32 }

// deploymentWith returns a deployment whose current spec has been observed. A nil cond leaves
// out the Progressing condition.
func deploymentWith(replicas *int32, c counts, cond *appsv1.DeploymentCondition) *appsv1.Deployment {
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web", Generation: 4},
		Spec:       appsv1.DeploymentSpec{Replicas: replicas},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 4, Replicas: c.total, UpdatedReplicas: c.updated,
			ReadyReplicas: c.available, AvailableReplicas: c.available,
		},
	}
	if cond != nil {
		// Another condition first, so that looking only at the first one fails.
		d.Status.Conditions = []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, Reason: "MinimumReplicasUnavailable"}, *cond,
		}
	}
	return d
}

func TestDeploymentStatus(t *testing.T) {
	stale := func(d *appsv1.Deployment) { d.Status.ObservedGeneration = d.Generation - 1 }
	paused := func(d *appsv1.Deployment) { d.Spec.Paused = true }

	for _, tc := range []struct {
		name     string
		replicas *int32
		counts   counts
		cond     *appsv1.DeploymentCondition
		mutate   func(*appsv1.Deployment)
		want     string
	}{
		// Spec not observed yet: wins over every other rule.
		{"stale, otherwise available", ptr(int32(3)), counts{3, 3, 3}, rolledOut, stale, DeploymentProgressing},
		{"stale, previous rollout timed out", ptr(int32(3)), counts{4, 1, 3}, timedOut, stale, DeploymentProgressing},
		{"stale, scaled to zero", ptr(int32(0)), counts{0, 0, 0}, rolledOut, stale, DeploymentProgressing},
		{"stale, paused", ptr(int32(3)), counts{3, 3, 3}, pausedCond, func(d *appsv1.Deployment) { stale(d); paused(d) }, DeploymentProgressing},
		{"never observed", ptr(int32(1)), counts{}, nil, func(d *appsv1.Deployment) { d.Status = appsv1.DeploymentStatus{} }, DeploymentProgressing},
		{"observed generation ahead of cached spec", ptr(int32(3)), counts{3, 3, 3}, rolledOut, func(d *appsv1.Deployment) { d.Status.ObservedGeneration++ }, DeploymentAvailable},

		// Nil replicas means 1.
		{"nil replicas, available", nil, counts{1, 1, 1}, rolledOut, nil, DeploymentAvailable},
		{"nil replicas, none available", nil, counts{1, 1, 0}, rolledOut, nil, DeploymentDegraded},
		{"nil replicas, no pods yet", nil, counts{0, 0, 0}, newRSCreated, nil, DeploymentProgressing},

		// First rollout.
		{"first rollout, no pods created", ptr(int32(3)), counts{0, 0, 0}, newRSCreated, nil, DeploymentProgressing},
		{"first rollout, pods starting", ptr(int32(3)), counts{3, 3, 0}, newRSCreated, nil, DeploymentProgressing},
		{"first rollout, some available", ptr(int32(3)), counts{3, 3, 2}, rsUpdated, nil, DeploymentProgressing},
		{"first rollout, done", ptr(int32(3)), counts{3, 3, 3}, rolledOut, nil, DeploymentAvailable},

		// Rolling update.
		{"rolling, surge pod created", ptr(int32(3)), counts{4, 1, 3}, rsUpdated, nil, DeploymentProgressing},
		{"rolling, all updated but old pods remain", ptr(int32(3)), counts{4, 3, 4}, rsUpdated, nil, DeploymentProgressing},
		{"rolling, condition still from the last rollout", ptr(int32(3)), counts{4, 1, 3}, rolledOut, nil, DeploymentProgressing},
		{"rolling, last new pod not available", ptr(int32(3)), counts{3, 3, 2}, rsUpdated, nil, DeploymentProgressing},
		{"rolling, done, condition not updated yet", ptr(int32(3)), counts{3, 3, 3}, rsUpdated, nil, DeploymentAvailable},
		{"recreate, old pods gone, none new", ptr(int32(3)), counts{0, 0, 0}, rsUpdated, nil, DeploymentProgressing},

		// Progressing condition False.
		{"deadline exceeded, old pods serve", ptr(int32(3)), counts{4, 1, 3}, timedOut, nil, DeploymentStalled},
		{"deadline exceeded, none available", ptr(int32(3)), counts{3, 3, 0}, timedOut, nil, DeploymentStalled},
		{"deadline exceeded wins over available", ptr(int32(3)), counts{3, 3, 3}, timedOut, nil, DeploymentStalled},
		{"scaled to zero wins over deadline exceeded", ptr(int32(0)), counts{0, 0, 0}, timedOut, nil, DeploymentScaledToZero},
		{"paused wins over deadline exceeded", ptr(int32(3)), counts{4, 1, 3}, timedOut, paused, DeploymentPaused},
		{"paused after deadline exceeded, too few available", ptr(int32(3)), counts{4, 1, 2}, timedOut, paused, DeploymentDegraded},
		{"replica set creation failed, spec observed", ptr(int32(3)), counts{3, 0, 3}, rsCreateError, nil, DeploymentStalled},

		// Pods lost after the rollout completed.
		{"crash of one pod", ptr(int32(3)), counts{3, 3, 2}, rolledOut, nil, DeploymentDegraded},
		{"crash of all pods", ptr(int32(3)), counts{3, 3, 0}, rolledOut, nil, DeploymentDegraded},

		// Scaling a completed rollout. The controller keeps the NewReplicaSetAvailable reason.
		{"scale up, pods not created", ptr(int32(5)), counts{3, 3, 3}, rolledOut, nil, DeploymentProgressing},
		{"scale up, new pods starting", ptr(int32(5)), counts{5, 5, 3}, rolledOut, nil, DeploymentDegraded},
		{"scale up, done", ptr(int32(5)), counts{5, 5, 5}, rolledOut, nil, DeploymentAvailable},
		{"scale down, excess pods remain", ptr(int32(2)), counts{5, 5, 5}, rolledOut, nil, DeploymentAvailable},
		{"scale down, done", ptr(int32(2)), counts{2, 2, 2}, rolledOut, nil, DeploymentAvailable},
		{"scale to zero, pods remain", ptr(int32(0)), counts{3, 3, 3}, rolledOut, nil, DeploymentProgressing},
		{"scale to zero, done", ptr(int32(0)), counts{0, 0, 0}, rolledOut, nil, DeploymentScaledToZero},
		{"created with zero replicas, no conditions", ptr(int32(0)), counts{0, 0, 0}, nil, nil, DeploymentScaledToZero},

		// Paused.
		{"paused, healthy", ptr(int32(3)), counts{3, 3, 3}, pausedCond, paused, DeploymentPaused},
		{"paused, more available than wanted", ptr(int32(3)), counts{4, 1, 4}, pausedCond, paused, DeploymentPaused},
		{"paused, too few available", ptr(int32(3)), counts{3, 3, 2}, pausedCond, paused, DeploymentDegraded},
		{"paused mid-rollout, enough available", ptr(int32(3)), counts{4, 1, 3}, pausedCond, paused, DeploymentPaused},
		{"paused mid-rollout, too few available", ptr(int32(3)), counts{3, 1, 2}, pausedCond, paused, DeploymentDegraded},
		{"paused, condition not updated yet", ptr(int32(3)), counts{3, 3, 3}, rolledOut, paused, DeploymentPaused},
		{"paused, no progress deadline", ptr(int32(3)), counts{3, 3, 3}, nil, paused, DeploymentPaused},
		{"paused, zero replicas", ptr(int32(0)), counts{0, 0, 0}, pausedCond, paused, DeploymentScaledToZero},
		{"paused, scaling to zero", ptr(int32(0)), counts{2, 2, 2}, pausedCond, paused, DeploymentProgressing},
		{"resumed, pods starting", ptr(int32(3)), counts{3, 3, 2}, resumedCond, nil, DeploymentProgressing},

		// No conditions at all. The controller removes Progressing when there is no progress
		// deadline, so only the counts are left to go by.
		{"no conditions, available", ptr(int32(3)), counts{3, 3, 3}, nil, nil, DeploymentAvailable},
		{"no conditions, rolling", ptr(int32(3)), counts{4, 1, 3}, nil, nil, DeploymentProgressing},
		{"no conditions, unavailable", ptr(int32(3)), counts{3, 3, 1}, nil, nil, DeploymentDegraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := deploymentWith(tc.replicas, tc.counts, tc.cond)
			if tc.mutate != nil {
				tc.mutate(d)
			}
			if got := DeploymentStatus(d); got != tc.want {
				t.Errorf("DeploymentStatus = %s, want %s", got, tc.want)
			}
		})
	}
}

// When the controller can't create the new ReplicaSet (quota, admission webhook), it sets
// Progressing to False but returns before updating observedGeneration (getNewReplicaSet in
// pkg/controller/deployment/sync.go), so the failure normally shows with a stale generation.
func TestDeploymentStatusReplicaSetCreateError(t *testing.T) {
	d := deploymentWith(ptr(int32(3)), counts{3, 3, 3}, rsCreateError)
	d.Status.ObservedGeneration = d.Generation - 1
	if got := DeploymentStatus(d); got != DeploymentStalled {
		t.Errorf("DeploymentStatus = %s, want %s", got, DeploymentStalled)
	}
}

// After a completed rollout the controller stops estimating progress (isCompleteDeployment in
// syncRolloutStatus), so a deployment whose lost pods can't be recreated keeps Progressing=True
// and never exceeds its deadline. Only the counts and ReplicaFailure show the problem.
func TestDeploymentStatusPodsCannotBeRecreated(t *testing.T) {
	d := deploymentWith(ptr(int32(3)), counts{0, 0, 0}, rolledOut)
	d.Status.Conditions = append(d.Status.Conditions, appsv1.DeploymentCondition{
		Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate", Message: "exceeded quota",
	})
	if got := DeploymentStatus(d); !IsUnhealthyDeploymentStatus(got) {
		t.Errorf("DeploymentStatus = %s with 0/3 pods and ReplicaFailure=True, want an unhealthy status", got)
	}
}

func TestIsUnhealthyDeploymentStatus(t *testing.T) {
	for _, s := range allDeploymentStatuses {
		want := s == DeploymentDegraded || s == DeploymentStalled
		if got := IsUnhealthyDeploymentStatus(s); got != want {
			t.Errorf("IsUnhealthyDeploymentStatus(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestDeploymentFilterFromSpec(t *testing.T) {
	web := clustertest.Deployment("shop", "web", 1, 1, map[string]string{"app": "web", "tier": "front"})
	bare := clustertest.Deployment("shop", "bare", 1, 1, nil)
	other := clustertest.Deployment("batch", "web", 1, 1, map[string]string{"app": "web", "tier": "front"})
	all := []*appsv1.Deployment{web, bare, other}

	requirement := func(key string, op metav1.LabelSelectorOperator, values ...string) *metav1.LabelSelector {
		return &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: key, Operator: op, Values: values}}}
	}
	for _, tc := range []struct {
		name string
		spec cvv1.ClusterViewSpec
		want []string // namespace/name
	}{
		{"nil selector", cvv1.ClusterViewSpec{}, []string{"shop/web", "shop/bare", "batch/web"}},
		{"empty selector", cvv1.ClusterViewSpec{DeploymentSelector: &metav1.LabelSelector{}}, []string{"shop/web", "shop/bare", "batch/web"}},
		{"matchLabels", cvv1.ClusterViewSpec{DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}, []string{"shop/web", "batch/web"}},
		{"matchLabels, one of two differs", cvv1.ClusterViewSpec{DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web", "tier": "back"}}}, nil},
		{"In", cvv1.ClusterViewSpec{DeploymentSelector: requirement("tier", metav1.LabelSelectorOpIn, "front", "back")}, []string{"shop/web", "batch/web"}},
		{"NotIn matches a missing label", cvv1.ClusterViewSpec{DeploymentSelector: requirement("tier", metav1.LabelSelectorOpNotIn, "front")}, []string{"shop/bare"}},
		{"Exists", cvv1.ClusterViewSpec{DeploymentSelector: requirement("app", metav1.LabelSelectorOpExists)}, []string{"shop/web", "batch/web"}},
		{"DoesNotExist", cvv1.ClusterViewSpec{DeploymentSelector: requirement("app", metav1.LabelSelectorOpDoesNotExist)}, []string{"shop/bare"}},
		{"namespace only", cvv1.ClusterViewSpec{Namespaces: []string{"shop"}}, []string{"shop/web", "shop/bare"}},
		{"namespace and selector", cvv1.ClusterViewSpec{Namespaces: []string{"shop"}, DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}, []string{"shop/web"}},
		{"node selector has no effect", cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"no": "such-node"}}}, []string{"shop/web", "shop/bare", "batch/web"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := FilterFromSpec(tc.spec)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range all {
				if f.MatchesDeployment(d) {
					got = append(got, d.Namespace+"/"+d.Name)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("matched %v, want %v", got, tc.want)
			}
		})
	}

	for name, sel := range map[string]*metav1.LabelSelector{
		"unknown operator":  requirement("app", "Bogus", "x"),
		"In without values": requirement("app", metav1.LabelSelectorOpIn),
		"invalid key":       {MatchLabels: map[string]string{"not a key": "x"}},
	} {
		_, err := FilterFromSpec(cvv1.ClusterViewSpec{DeploymentSelector: sel})
		if err == nil || !strings.Contains(err.Error(), "deploymentSelector") {
			t.Errorf("%s: error = %v, want one naming deploymentSelector", name, err)
		}
	}
}

// The deployment selector must not change which nodes and pods are aggregated.
func TestDeploymentSelectorLeavesBuildUnchanged(t *testing.T) {
	f, err := FilterFromSpec(cvv1.ClusterViewSpec{DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"no": "match"}}})
	if err != nil {
		t.Fatal(err)
	}
	nodes := []corev1.Node{*clustertest.Node("n1", true, nil)}
	pods := []corev1.Pod{*clustertest.DeploymentPod("shop", "web", "web-1", "n1", corev1.PodRunning, 0)}
	now := time.Unix(0, 0)
	if got, want := Build(nodes, pods, f, now), Build(nodes, pods, Filter{}, now); !reflect.DeepEqual(got, want) {
		t.Errorf("Build with a deployment selector = %+v, want %+v", got, want)
	}
}

func TestBuildDeployments(t *testing.T) {
	stalled := clustertest.Deployment("shop", "stuck", 2, 0, nil)
	stalled.Status.Conditions[1] = *timedOut
	deps := []appsv1.Deployment{
		*clustertest.Deployment("shop", "web", 3, 3, nil),
		*stalled,
		*clustertest.Deployment("batch", "worker", 2, 1, nil),
		*clustertest.Deployment("shop", "api", 0, 0, nil),
		*clustertest.Deployment("batch", "web", 1, 1, nil),
	}
	before := (&appsv1.DeploymentList{Items: deps}).DeepCopy().Items

	got, sum := BuildDeployments(deps, Filter{})
	if !reflect.DeepEqual(deps, before) {
		t.Error("BuildDeployments modified its input")
	}
	var order []string
	for _, d := range got {
		order = append(order, d.Namespace+"/"+d.Name+"="+d.Status)
	}
	wantOrder := []string{"batch/web=Available", "batch/worker=Degraded", "shop/api=ScaledToZero", "shop/stuck=Stalled", "shop/web=Available"}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("deployments = %v, want %v", order, wantOrder)
	}
	wantSum := DeploymentSummary{Total: 5, Statuses: map[string]int{
		"Available": 2, "Progressing": 0, "Degraded": 1, "Stalled": 1, "Paused": 0, "ScaledToZero": 1,
	}}
	if !reflect.DeepEqual(sum, wantSum) {
		t.Errorf("summary = %+v, want %+v", sum, wantSum)
	}

	// Only deployments that pass the filter are counted.
	got, sum = BuildDeployments(deps, Filter{Namespaces: []string{"batch"}})
	if len(got) != 2 || sum.Total != 2 || sum.Statuses[DeploymentStalled] != 0 || sum.Statuses[DeploymentAvailable] != 1 {
		t.Errorf("filtered = %d deployments, %+v", len(got), sum)
	}

	// Without any, the list is empty but not nil and every status is still present.
	got, sum = BuildDeployments(nil, Filter{})
	if got == nil || len(got) != 0 || sum.Total != 0 || len(sum.Statuses) != len(allDeploymentStatuses) {
		t.Errorf("no deployments: %#v, %+v", got, sum)
	}
}

func TestConvertDeployment(t *testing.T) {
	created := metav1.NewTime(time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC))
	changed := metav1.NewTime(time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC))
	d := deploymentWith(ptr(int32(3)), counts{3, 3, 1}, rolledOut)
	d.CreationTimestamp, d.DeletionTimestamp = created, &changed
	d.Status.ReadyReplicas = 2
	d.Spec.Strategy.Type = appsv1.RecreateDeploymentStrategyType
	d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "z", Image: "app:2"}, {Name: "a", Image: "proxy:1"}}
	d.Status.Conditions = []appsv1.DeploymentCondition{{
		Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable", Message: "done", LastTransitionTime: changed,
	}}
	before := d.DeepCopy()
	want := Deployment{
		Namespace: "shop", Name: "web", Status: DeploymentDegraded,
		Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 2, AvailableReplicas: 1,
		Strategy: "Recreate", Images: []string{"app:2", "proxy:1"}, CreatedAt: created.Time, Deleting: true,
		Conditions: []DeploymentCondition{{Type: "Progressing", Status: "True", Reason: "NewReplicaSetAvailable", Message: "done", LastTransitionTime: changed.Time}},
	}
	if got := ConvertDeployment(d); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if !reflect.DeepEqual(d, before) {
		t.Error("ConvertDeployment modified its input")
	}

	// The zero value: replicas default to 1, and slices are empty rather than null in JSON.
	got := ConvertDeployment(&appsv1.Deployment{})
	if got.Replicas != 1 || got.Images == nil || got.Conditions == nil || got.Deleting {
		t.Errorf("zero deployment = %#v", got)
	}
}

func TestIndexPodDeployment(t *testing.T) {
	const hash = "5d4f8c7b9"
	for _, tc := range []struct {
		name   string
		hash   string
		owners []metav1.OwnerReference
		want   []string
	}{
		{"deployment pod", hash, owner("apps/v1", "ReplicaSet", "web-"+hash, true), []string{"web"}},
		{"name with dashes", hash, owner("apps/v1", "ReplicaSet", "web-api-v2-"+hash, true), []string{"web-api-v2"}},
		{"name containing the hash", hash, owner("apps/v1", "ReplicaSet", "web-"+hash+"-"+hash, true), []string{"web-" + hash}},
		{"other apps version", hash, owner("apps/v1beta2", "ReplicaSet", "web-"+hash, true), []string{"web"}},
		{"second owner is the controller", hash, append(owner("v1", "ConfigMap", "x", false), owner("apps/v1", "ReplicaSet", "web-"+hash, true)...), []string{"web"}},
		{"no hash label", "", owner("apps/v1", "ReplicaSet", "web-"+hash, true), nil},
		{"no owner", hash, nil, nil},
		{"standalone ReplicaSet", "", owner("apps/v1", "ReplicaSet", "web", true), nil},
		{"standalone ReplicaSet, hash label set by hand", hash, owner("apps/v1", "ReplicaSet", "web", true), nil},
		{"StatefulSet", hash, owner("apps/v1", "StatefulSet", "web-"+hash, true), nil},
		{"Job", hash, owner("batch/v1", "Job", "web-"+hash, true), nil},
		{"ReplicaSet kind in another group", hash, owner("apps.example.com/v1", "ReplicaSet", "web-"+hash, true), nil},
		{"ReplicaSet kind in the core group", hash, owner("v1", "ReplicaSet", "web-"+hash, true), nil},
		{"owner is not the controller", hash, owner("apps/v1", "ReplicaSet", "web-"+hash, false), nil},
		{"hash mismatch", "other", owner("apps/v1", "ReplicaSet", "web-"+hash, true), nil},
		{"hash not separated by a dash", hash, owner("apps/v1", "ReplicaSet", "web"+hash, true), nil},
		{"nothing before the hash", hash, owner("apps/v1", "ReplicaSet", "-"+hash, true), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "p", OwnerReferences: tc.owners}}
			if tc.hash != "" {
				p.Labels = map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: tc.hash}
			}
			if got := IndexPodDeployment(p); !slices.Equal(got, tc.want) {
				t.Errorf("full pod: got %v, want %v", got, tc.want)
			}
			if got := IndexPodDeployment(trimPod(t, p)); !slices.Equal(got, tc.want) {
				t.Errorf("trimmed pod: got %v, want %v", got, tc.want)
			}
		})
	}

	for _, obj := range []client.Object{&corev1.Node{}, &appsv1.ReplicaSet{}, clustertest.Deployment("shop", "web", 1, 1, nil)} {
		if got := IndexPodDeployment(obj); got != nil {
			t.Errorf("%T: got %v, want nil", obj, got)
		}
	}
}

// owner returns a one-element owner list. A non-controller owner has a nil Controller field.
func owner(apiVersion, kind, name string, controller bool) []metav1.OwnerReference {
	o := metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: name, UID: "uid"}
	if controller {
		o.Controller = &controller
	}
	return []metav1.OwnerReference{o}
}
