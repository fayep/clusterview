package cluster

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

func newReader(objs ...client.Object) *Reader {
	return &Reader{
		Client: fake.NewClientBuilder().WithObjects(objs...).
			WithIndex(&corev1.Pod{}, PodNodeNameIndex, IndexPodNodeName).
			WithIndex(&corev1.Pod{}, PodDeploymentIndex, IndexPodDeployment).
			Build(),
		Now: func() time.Time { return time.Unix(1700000000, 0) },
	}
}

// readerFixture has a deployment named web in each of two namespaces, a degraded deployment,
// and pods that are unscheduled, unowned, or owned by a deployment whose name starts with web.
func readerFixture() *Reader {
	return newReader(
		clustertest.Node("n1", true, map[string]string{"pool": "a"}),
		clustertest.Node("n2", true, map[string]string{"pool": "b"}),
		clustertest.Deployment("shop", "web", 3, 3, map[string]string{"app": "web"}),
		clustertest.Deployment("shop", "web-admin", 1, 0, map[string]string{"app": "admin"}),
		clustertest.Deployment("batch", "web", 1, 1, map[string]string{"app": "web"}),
		clustertest.DeploymentPod("shop", "web", "web-c", "n2", corev1.PodRunning, 2),
		clustertest.DeploymentPod("shop", "web", "web-a", "n1", corev1.PodRunning, 0),
		clustertest.DeploymentPod("shop", "web", "web-b", "", corev1.PodPending, 0),
		clustertest.DeploymentPod("shop", "web-admin", "web-admin-a", "n1", corev1.PodRunning, 0),
		clustertest.DeploymentPod("batch", "web", "web-z", "n1", corev1.PodRunning, 0),
		clustertest.Pod("shop", "standalone", "n1", corev1.PodRunning, 0),
	)
}

func deploymentKeys(ds []Deployment) []string {
	keys := make([]string, 0, len(ds))
	for _, d := range ds {
		keys = append(keys, d.Namespace+"/"+d.Name)
	}
	return keys
}

func TestReaderDeployments(t *testing.T) {
	ctx, r := context.Background(), readerFixture()
	web := labels.SelectorFromSet(labels.Set{"app": "web"})
	for _, tc := range []struct {
		name            string
		filter          Filter
		want            []string
		available, degr int
		pods            int
	}{
		{"no filter", Filter{}, []string{"batch/web", "shop/web", "shop/web-admin"}, 2, 1, 6},
		{"namespace", Filter{Namespaces: []string{"shop"}}, []string{"shop/web", "shop/web-admin"}, 1, 1, 5},
		{"selector", Filter{DeploymentSelector: web}, []string{"batch/web", "shop/web"}, 2, 0, 6},
		{"namespace and selector", Filter{Namespaces: []string{"shop"}, DeploymentSelector: web}, []string{"shop/web"}, 1, 0, 5},
		{"node selector", Filter{NodeSelector: labels.SelectorFromSet(labels.Set{"pool": "b"})}, []string{"batch/web", "shop/web", "shop/web-admin"}, 2, 1, 2},
		{"nothing matches", Filter{Namespaces: []string{"none"}}, []string{}, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, err := r.Deployments(ctx, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if deps == nil || !slices.Equal(deploymentKeys(deps), tc.want) {
				t.Errorf("Deployments = %v, want %v", deploymentKeys(deps), tc.want)
			}
			snap, err := r.Snapshot(ctx, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(snap.Deployments, deps) {
				t.Errorf("Snapshot.Deployments = %+v, want the same as Deployments: %+v", snap.Deployments, deps)
			}
			sum := snap.Summary.Deployments
			if sum.Total != len(tc.want) || len(sum.Statuses) != len(allDeploymentStatuses) ||
				sum.Statuses[DeploymentAvailable] != tc.available || sum.Statuses[DeploymentDegraded] != tc.degr {
				t.Errorf("summary = %+v, want total %d, %d available, %d degraded", sum, len(tc.want), tc.available, tc.degr)
			}
			if snap.Summary.Pods != tc.pods {
				t.Errorf("pods = %d, want %d", snap.Summary.Pods, tc.pods)
			}
		})
	}
}

func TestReaderDeploymentDetail(t *testing.T) {
	ctx, r := context.Background(), readerFixture()
	podNames := func(d DeploymentDetail) []string {
		names := []string{}
		for _, p := range d.Pods {
			names = append(names, p.Namespace+"/"+p.Name)
		}
		return names
	}

	// Includes the unscheduled pod and pods on nodes outside the node selector; excludes the
	// same-named deployment's pod in batch, web-admin's pod and the standalone pod.
	f := Filter{Namespaces: []string{"shop"}, NodeSelector: labels.SelectorFromSet(labels.Set{"pool": "b"})}
	d, err := r.DeploymentDetail(ctx, "shop", "web", f)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"shop/web-a", "shop/web-b", "shop/web-c"}; !slices.Equal(podNames(d), want) {
		t.Errorf("pods = %v, want %v", podNames(d), want)
	}
	if d.Namespace != "shop" || d.Name != "web" || d.Status != DeploymentAvailable || d.Replicas != 3 {
		t.Errorf("deployment = %+v", d.Deployment)
	}
	if d.Pods[1].NodeName != "" || d.Pods[1].Phase != "Pending" || d.Pods[2].Restarts != 2 {
		t.Errorf("pods = %+v", d.Pods)
	}

	d, err = r.DeploymentDetail(ctx, "batch", "web", Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"batch/web-z"}; !slices.Equal(podNames(d), want) {
		t.Errorf("batch pods = %v, want %v", podNames(d), want)
	}

	d, err = newReader(clustertest.Deployment("shop", "idle", 0, 0, nil)).DeploymentDetail(ctx, "shop", "idle", Filter{})
	if err != nil || d.Pods == nil || len(d.Pods) != 0 {
		t.Errorf("deployment without pods: pods = %#v, err = %v; want an empty, non-nil list", d.Pods, err)
	}

	for name, tc := range map[string]struct {
		ns, name string
		filter   Filter
	}{
		"missing":              {"shop", "nope", Filter{}},
		"other namespace":      {"batch", "web-admin", Filter{}},
		"namespace filter":     {"batch", "web", Filter{Namespaces: []string{"shop"}}},
		"deployment selector":  {"shop", "web", Filter{DeploymentSelector: labels.SelectorFromSet(labels.Set{"app": "admin"})}},
		"selector, no labels":  {"shop", "web", Filter{DeploymentSelector: labels.SelectorFromSet(labels.Set{"missing": "x"})}},
		"namespace overlooked": {"", "web", Filter{}},
	} {
		if _, err := r.DeploymentDetail(ctx, tc.ns, tc.name, tc.filter); !apierrors.IsNotFound(err) {
			t.Errorf("%s: err = %v, want NotFound", name, err)
		}
	}
}
