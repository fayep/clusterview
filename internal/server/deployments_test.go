package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

// deploymentFixtures complements fixtures with deployments, their pods and events, and views
// that filter them.
func deploymentFixtures() []client.Object {
	front := &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "front"}}
	view := func(name string, spec cvv1.ClusterViewSpec) client.Object {
		return &cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}
	}
	deploymentEvent := func(ns, name, deployment, reason string, sec int64) client.Object {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: ns, Name: name},
			InvolvedObject: corev1.ObjectReference{Kind: "Deployment", Namespace: ns, Name: deployment},
			Reason:         reason, Type: "Normal",
			LastTimestamp: metav1.NewTime(time.Unix(sec, 0)),
		}
	}
	return []client.Object{
		clustertest.Deployment("default", "web", 2, 1, map[string]string{"tier": "front"}),
		clustertest.Deployment("default", "api", 1, 1, map[string]string{"tier": "back"}),
		clustertest.Deployment("kube-system", "web", 1, 1, map[string]string{"tier": "front"}),
		clustertest.DeploymentPod("default", "web", "web-1", "n2", corev1.PodRunning, 2),
		clustertest.DeploymentPod("default", "web", "web-2", "", corev1.PodPending, 0),
		clustertest.DeploymentPod("default", "api", "api-1", "n1", corev1.PodRunning, 0),
		clustertest.DeploymentPod("kube-system", "web", "web-3", "n1", corev1.PodRunning, 0),

		view("kube-system-only", cvv1.ClusterViewSpec{Namespaces: []string{"kube-system"}}),
		view("front", cvv1.ClusterViewSpec{DeploymentSelector: front}),
		view("front-in-default", cvv1.ClusterViewSpec{Namespaces: []string{"default"}, DeploymentSelector: front}),
		view("no-deployments", cvv1.ClusterViewSpec{Namespaces: []string{"empty"}}),
		view("broken-deployments", cvv1.ClusterViewSpec{DeploymentSelector: &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "x", Operator: "Bogus"}},
		}}),

		deploymentEvent("default", "d1", "web", "ScalingReplicaSet", 100),
		deploymentEvent("default", "d2", "web", "DeploymentRollback", 200),
		deploymentEvent("default", "d3", "api", "ScalingReplicaSet", 300),
		deploymentEvent("kube-system", "d4", "web", "ScalingReplicaSet", 400),
	}
}

func newDeploymentServer(t testing.TB) http.Handler {
	t.Helper()
	return newTestServer(t, append(fixtures(), deploymentFixtures()...)...)
}

func TestDeployments(t *testing.T) {
	h := newDeploymentServer(t)
	for _, tc := range []struct {
		name, query string
		want        []string // namespace/name, in response order
	}{
		{"no view", "", []string{"default/api", "default/web", "kube-system/web"}},
		{"namespaces", "?view=default-only", []string{"default/api", "default/web"}},
		{"deploymentSelector", "?view=front", []string{"default/web", "kube-system/web"}},
		{"namespaces and deploymentSelector", "?view=front-in-default", []string{"default/web"}},
		{"nodeSelector is ignored", "?view=pool-a", []string{"default/api", "default/web", "kube-system/web"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(t, h, "/api/deployments"+tc.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			var got []string
			for _, d := range decode[[]cluster.Deployment](t, rec) {
				got = append(got, d.Namespace+"/"+d.Name)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("deployments = %v, want %v", got, tc.want)
			}

			// /api/cluster counts the same deployments, without listing them.
			rec = get(t, h, "/api/cluster"+tc.query)
			if n := decode[cluster.Snapshot](t, rec).Summary.Deployments.Total; n != len(tc.want) {
				t.Errorf("/api/cluster: summary.deployments.total = %d, want %d", n, len(tc.want))
			}
			if _, ok := decode[map[string]any](t, rec)["deployments"]; ok {
				t.Error("/api/cluster lists deployments at the top level, want only summary.deployments")
			}
		})
	}
}

func TestDeploymentsEmptyIsArray(t *testing.T) {
	for name, body := range map[string]string{
		"no deployments": get(t, newTestServer(t), "/api/deployments").Body.String(),
		"all filtered":   get(t, newDeploymentServer(t), "/api/deployments?view=no-deployments").Body.String(),
	} {
		if strings.TrimSpace(body) != "[]" {
			t.Errorf("%s: body %q, want []", name, body)
		}
	}
}

func TestClusterDeploymentSummary(t *testing.T) {
	h := newDeploymentServer(t)
	sum := decode[cluster.Snapshot](t, get(t, h, "/api/cluster")).Summary.Deployments
	if sum.Total != 3 || sum.Statuses[cluster.DeploymentAvailable] != 2 || sum.Statuses[cluster.DeploymentDegraded] != 1 {
		t.Errorf("summary = %+v, want 3 in total: 2 Available, 1 Degraded", sum)
	}
	if n, ok := sum.Statuses[cluster.DeploymentStalled]; !ok || n != 0 {
		t.Errorf("statuses = %v, want a zero entry for Stalled", sum.Statuses)
	}
}

func TestDeployment(t *testing.T) {
	h := newDeploymentServer(t)

	// pool-a's node selector excludes n2, where web-1 runs; the detail must not change.
	for _, path := range []string{
		"/api/namespaces/default/deployments/web",
		"/api/namespaces/default/deployments/web?view=front-in-default",
		"/api/namespaces/default/deployments/web?view=pool-a",
	} {
		rec := get(t, h, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, rec.Code, rec.Body)
		}
		d := decode[cluster.DeploymentDetail](t, rec)
		if d.Namespace != "default" || d.Name != "web" || d.Status != cluster.DeploymentDegraded || d.Replicas != 2 || d.AvailableReplicas != 1 {
			t.Errorf("%s: deployment = %+v", path, d.Deployment)
		}
		if len(d.Pods) != 2 {
			t.Fatalf("%s: pods = %+v, want web-1 and web-2", path, d.Pods)
		}
		if p := d.Pods[0]; p.Name != "web-1" || p.NodeName != "n2" || p.Restarts != 2 {
			t.Errorf("%s: first pod = %+v", path, p)
		}
		if p := d.Pods[1]; p.Name != "web-2" || p.NodeName != "" || p.Phase != string(corev1.PodPending) {
			t.Errorf("%s: second pod = %+v, want the unscheduled web-2", path, p)
		}
	}
}

func TestDeploymentEvents(t *testing.T) {
	h := newDeploymentServer(t)

	evs := decode[[]event](t, get(t, h, "/api/namespaces/default/deployments/web/events"))
	if len(evs) != 2 || evs[0].Reason != "DeploymentRollback" || evs[1].Reason != "ScalingReplicaSet" {
		t.Errorf("events = %+v, want default/web's 2, newest first", evs)
	}
	// The pod named web in the same namespace has its own events.
	evs = decode[[]event](t, get(t, h, "/api/namespaces/default/pods/web/events"))
	if len(evs) != 1 || evs[0].Reason != "BackOff" {
		t.Errorf("pod events = %+v", evs)
	}
	if body := get(t, h, "/api/namespaces/default/deployments/none/events").Body.String(); strings.TrimSpace(body) != "[]" {
		t.Errorf("no events: body %q, want []", body)
	}
}

func TestDeploymentErrors(t *testing.T) {
	h := newDeploymentServer(t)
	for path, want := range map[string]struct {
		code     int
		contains string
	}{
		"/api/deployments?view=broken-deployments":                        {http.StatusBadRequest, "invalid deploymentSelector"},
		"/api/cluster?view=broken-deployments":                            {http.StatusBadRequest, "invalid deploymentSelector"},
		"/api/deployments?view=missing":                                   {http.StatusNotFound, "not found"},
		"/api/deployments?view=Bad_Name":                                  {http.StatusBadRequest, "invalid ClusterView name"},
		"/api/namespaces/default/deployments/nope":                        {http.StatusNotFound, "not found"},
		"/api/namespaces/kube-system/deployments/api":                     {http.StatusNotFound, "not found"}, // exists in default only
		"/api/namespaces/default/deployments/web?view=kube-system-only":   {http.StatusNotFound, "not found"},
		"/api/namespaces/default/deployments/api?view=front":              {http.StatusNotFound, "not found"},
		"/api/namespaces/default/deployments/web?view=broken-deployments": {http.StatusBadRequest, "invalid deploymentSelector"},
		"/api/namespaces/default/deployments/web?view=missing":            {http.StatusNotFound, "not found"},
		"/api/namespaces/default/deployments/Bad_Name":                    {http.StatusBadRequest, "invalid deployment name"},
		"/api/namespaces/a.b/deployments/web":                             {http.StatusBadRequest, "invalid namespace"},
		"/api/namespaces/default/deployments/Bad_Name/events":             {http.StatusBadRequest, "invalid deployment name"},
		"/api/namespaces/a.b/deployments/web/events":                      {http.StatusBadRequest, "invalid namespace"},
		"/api/namespaces/default/deployments/web.v2":                      {http.StatusNotFound, "not found"}, // a valid name: subdomains are allowed
	} {
		rec := get(t, h, path)
		if rec.Code != want.code {
			t.Errorf("%s: status %d, want %d (%s)", path, rec.Code, want.code, rec.Body)
			continue
		}
		if msg := decode[map[string]string](t, rec)["error"]; !strings.Contains(msg, want.contains) {
			t.Errorf("%s: error %q doesn't contain %q", path, msg, want.contains)
		}
	}
}
