package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

// k8sClient talks directly to the envtest API server (not through the manager's cache).
// Nil when envtest isn't running.
var k8sClient client.Client

// reconciles counts the controller's reconciles per ClusterView name in the envtest suite.
var reconciles = &reconcileCounter{counts: map[string]int{}}

type reconcileCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *reconcileCounter) wrap(inner reconcile.Reconciler) reconcile.Reconciler {
	return reconcile.Func(func(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
		c.mu.Lock()
		c.counts[req.Name]++
		c.mu.Unlock()
		return inner.Reconcile(ctx, req)
	})
}

func (c *reconcileCounter) get(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[name]
}

// TestMain starts a real kube-apiserver + etcd (envtest) with the controller running against
// it. Skipped with -short or when KUBEBUILDER_ASSETS is unset (set REQUIRE_ENVTEST=1, as CI
// does, to turn the latter into a failure).
func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" || isShort() {
		if os.Getenv("REQUIRE_ENVTEST") != "" {
			fmt.Fprintln(os.Stderr, "REQUIRE_ENVTEST is set but KUBEBUILDER_ASSETS is empty; run `make test`")
			return 1
		}
		return m.Run() // envtest tests skip themselves
	}
	ctrl.SetLogger(zap.New(zap.UseDevMode(true), zap.WriteTo(os.Stderr)))

	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "deploy", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting envtest:", err)
		return 1
	}
	defer func() { _ = env.Stop() }()

	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = cvv1.AddToScheme(scheme)

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"},
		// The same trimming as cmd/main.go, so the controller sees only the fields it gets in production.
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&corev1.Pod{}:        {Transform: cluster.TrimPod},
			&corev1.Node{}:       {Transform: cluster.TrimNode},
			&appsv1.Deployment{}: {Transform: cluster.TrimDeployment},
		}},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r := &ClusterViewReconciler{Client: mgr.GetClient()}
	if err := r.setup(mgr, reconciles.wrap(r)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := mgr.Start(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "manager:", err)
		}
	}()
	return m.Run()
}

func isShort() bool {
	for _, a := range os.Args {
		if strings.HasPrefix(a, "-test.short") && !strings.HasSuffix(a, "=false") {
			return true
		}
	}
	return false
}

func requireEnvtest(t *testing.T) {
	t.Helper()
	if k8sClient == nil {
		t.Skip("envtest not available (set KUBEBUILDER_ASSETS or run `make test`)")
	}
}

// eventually polls cond until it returns nil or the timeout expires.
func eventually(t *testing.T, cond func() error) {
	t.Helper()
	const timeout = 10 * time.Second
	deadline := time.Now().Add(timeout)
	var err error
	for time.Now().Before(deadline) {
		if err = cond(); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v: %v", timeout, err)
}

func createNode(ctx context.Context, t *testing.T, name string, ready bool, labels map[string]string) {
	t.Helper()
	n := clustertest.Node(name, ready, labels)
	status := n.Status
	if err := k8sClient.Create(ctx, n); err != nil {
		t.Fatal(err)
	}
	n.Status = status
	if err := k8sClient.Status().Update(ctx, n); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), n) })
}

func setNodeReady(ctx context.Context, t *testing.T, name string, ready bool) {
	t.Helper()
	var n corev1.Node
	if err := k8sClient.Get(ctx, client.ObjectKey{Name: name}, &n); err != nil {
		t.Fatal(err)
	}
	n.Status.Conditions = clustertest.Node(name, ready, nil).Status.Conditions
	if err := k8sClient.Status().Update(ctx, &n); err != nil {
		t.Fatal(err)
	}
}

func createNamespace(ctx context.Context, t *testing.T, name string) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := k8sClient.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	// No controller-manager runs in envtest, so create the SA the admission plugin expects.
	if err := k8sClient.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: name, Name: "default"}}); err != nil {
		t.Fatal(err)
	}
}

func createPod(ctx context.Context, t *testing.T, ns, name, node string, phase corev1.PodPhase) *corev1.Pod {
	t.Helper()
	p := clustertest.Pod(ns, name, node, phase, 0)
	status := p.Status
	if err := k8sClient.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Status = status
	if err := k8sClient.Status().Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func createView(ctx context.Context, t *testing.T, name string, spec cvv1.ClusterViewSpec) {
	t.Helper()
	cv := &cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}
	if err := k8sClient.Create(ctx, cv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), cv) })
}

func viewStatus(ctx context.Context, name string) (cvv1.ClusterViewStatus, error) {
	var cv cvv1.ClusterView
	err := k8sClient.Get(ctx, client.ObjectKey{Name: name}, &cv)
	return cv.Status, err
}

// TestEnvtestControllerReactsToWatches verifies the controller updates status from Node/Pod
// watch events alone: refreshInterval is 1h, so nothing here can be explained by the resync.
func TestEnvtestControllerReactsToWatches(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	hour := &metav1.Duration{Duration: time.Hour}

	createNamespace(ctx, t, "team-a")
	createNamespace(ctx, t, "team-b")
	createNode(ctx, t, "node-1", true, map[string]string{"pool": "web"})
	createNode(ctx, t, "node-2", false, map[string]string{"pool": "batch"})
	createPod(ctx, t, "team-a", "a1", "node-1", corev1.PodRunning)
	pa2 := createPod(ctx, t, "team-a", "a2", "node-2", corev1.PodPending)
	createPod(ctx, t, "team-b", "b1", "node-1", corev1.PodRunning)

	createView(ctx, t, "everything", cvv1.ClusterViewSpec{RefreshInterval: hour})
	createView(ctx, t, "team-a", cvv1.ClusterViewSpec{Namespaces: []string{"team-a"}, RefreshInterval: hour})
	createView(ctx, t, "web-pool", cvv1.ClusterViewSpec{
		NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "web"}}, RefreshInterval: hour,
	})

	t.Run("initial aggregation", func(t *testing.T) {
		eventually(t, func() error {
			st, err := viewStatus(ctx, "everything")
			if err != nil {
				return err
			}
			if st.NodeCount != 2 || st.ReadyNodes != 1 || st.NotReadyNodes != 1 || st.PodCount != 3 ||
				st.PodPhases.Running != 2 || st.PodPhases.Pending != 1 || len(st.Nodes) != 2 {
				return fmt.Errorf("status = %+v", st)
			}
			if !meta.IsStatusConditionTrue(st.Conditions, cvv1.ConditionReady) || st.LastSyncTime == nil {
				return fmt.Errorf("conditions = %+v", st.Conditions)
			}
			return nil
		})
		eventually(t, func() error {
			st, err := viewStatus(ctx, "team-a")
			if err != nil || st.PodCount != 2 {
				return fmt.Errorf("team-a: %+v %w", st, err)
			}
			st, err = viewStatus(ctx, "web-pool")
			if err != nil || st.NodeCount != 1 || st.PodCount != 2 {
				return fmt.Errorf("web-pool: %+v %w", st, err)
			}
			return nil
		})
	})

	t.Run("pod phase change", func(t *testing.T) {
		pa2.Status.Phase = corev1.PodFailed
		if err := k8sClient.Status().Update(ctx, pa2); err != nil {
			t.Fatal(err)
		}
		eventually(t, func() error {
			st, err := viewStatus(ctx, "team-a")
			if err != nil || st.PodPhases.Failed != 1 || st.PodPhases.Pending != 0 {
				return fmt.Errorf("team-a phases: %+v %w", st.PodPhases, err)
			}
			return nil
		})
	})

	t.Run("node becomes ready", func(t *testing.T) {
		setNodeReady(ctx, t, "node-2", true)
		eventually(t, func() error {
			st, err := viewStatus(ctx, "everything")
			if err != nil || st.ReadyNodes != 2 || st.NotReadyNodes != 0 {
				return fmt.Errorf("ready=%d notReady=%d err=%w", st.ReadyNodes, st.NotReadyNodes, err)
			}
			return nil
		})
	})

	t.Run("pod deletion", func(t *testing.T) {
		if err := k8sClient.Delete(ctx, pa2, client.GracePeriodSeconds(0)); err != nil {
			t.Fatal(err)
		}
		eventually(t, func() error {
			st, err := viewStatus(ctx, "team-a")
			if err != nil || st.PodCount != 1 {
				return fmt.Errorf("team-a pods = %d err=%w", st.PodCount, err)
			}
			return nil
		})
	})
}

func TestEnvtestInvalidSpec(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	createView(ctx, t, "bad-selector", cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "k", Operator: "In"}}, // In requires values
	}})
	eventually(t, func() error {
		st, err := viewStatus(ctx, "bad-selector")
		if err != nil {
			return err
		}
		c := meta.FindStatusCondition(st.Conditions, cvv1.ConditionReady)
		if c == nil || c.Status != metav1.ConditionFalse || c.Reason != ReasonInvalidSpec {
			return fmt.Errorf("condition = %+v", c)
		}
		return nil
	})

	// Terminal until the spec changes: no requeue loop, even though no refreshInterval was set.
	time.Sleep(2 * time.Second)
	settled := reconciles.get("bad-selector")
	time.Sleep(3 * time.Second)
	if got := reconciles.get("bad-selector"); got != settled {
		t.Errorf("invalid spec reconciled %d more time(s) with nothing changing", got-settled)
	}
}

func TestEnvtestCRDValidation(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	for _, d := range []string{"1s", "banana"} {
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": cvv1.GroupVersion.String(), "kind": "ClusterView",
			"metadata": map[string]any{"name": "invalid-interval"},
			"spec":     map[string]any{"refreshInterval": d},
		}}
		if err := k8sClient.Create(ctx, u); err == nil {
			_ = k8sClient.Delete(ctx, u)
			t.Errorf("refreshInterval %q was accepted", d)
		}
	}

	// Defaulting: refreshInterval is set to 30s by the API server.
	createView(ctx, t, "defaulted", cvv1.ClusterViewSpec{})
	var cv cvv1.ClusterView
	if err := k8sClient.Get(ctx, client.ObjectKey{Name: "defaulted"}, &cv); err != nil {
		t.Fatal(err)
	}
	if cv.Spec.RefreshInterval == nil || cv.Spec.RefreshInterval.Duration != 30*time.Second {
		t.Errorf("refreshInterval = %v, want default 30s", cv.Spec.RefreshInterval)
	}
}

// TestEnvtestReconcileQuiescence checks against a real API server that the controller's own
// status writes don't re-trigger it, that pod updates the summary doesn't read are filtered
// out, and that relevant ones still get through. refreshInterval is 1h, so no resync interferes.
func TestEnvtestReconcileQuiescence(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	createNamespace(ctx, t, "quiet")
	pod := createPod(ctx, t, "quiet", "q1", "", corev1.PodPending)
	createView(ctx, t, "quiet", cvv1.ClusterViewSpec{
		Namespaces: []string{"quiet"}, RefreshInterval: &metav1.Duration{Duration: time.Hour},
	})
	eventually(t, func() error {
		st, err := viewStatus(ctx, "quiet")
		if err != nil || !meta.IsStatusConditionTrue(st.Conditions, cvv1.ConditionReady) || st.PodCount != 1 {
			return fmt.Errorf("status %+v err=%w", st, err)
		}
		return nil
	})

	time.Sleep(2 * time.Second) // let the reconcile that wrote status settle
	settled := reconciles.get("quiet")
	time.Sleep(4 * time.Second)
	if got := reconciles.get("quiet"); got != settled {
		t.Fatalf("reconciles went from %d to %d with nothing changing: status writes re-trigger the controller", settled, got)
	}

	// A label change doesn't affect the summary and must be filtered out.
	pod.Labels = map[string]string{"touched": "yes"}
	if err := k8sClient.Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if got := reconciles.get("quiet"); got != settled {
		t.Errorf("a pod label change triggered %d reconcile(s)", got-settled)
	}

	// A phase change does affect it and must get through.
	pod.Status.Phase = corev1.PodRunning
	if err := k8sClient.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		st, err := viewStatus(ctx, "quiet")
		if err != nil || st.PodPhases.Running != 1 || reconciles.get("quiet") == settled {
			return fmt.Errorf("running=%d reconciles=%d err=%w", st.PodPhases.Running, reconciles.get("quiet"), err)
		}
		return nil
	})
}

// createDeployment creates d and then sets its status, which nothing else does in envtest.
func createDeployment(ctx context.Context, t *testing.T, d *appsv1.Deployment) {
	t.Helper()
	status := d.Status
	if err := k8sClient.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	setDeploymentStatus(ctx, t, d, status)
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), d) })
}

// setDeploymentStatus writes status to d as observed for d's current generation.
func setDeploymentStatus(ctx context.Context, t *testing.T, d *appsv1.Deployment, status appsv1.DeploymentStatus) {
	t.Helper()
	status.ObservedGeneration = d.Generation
	d.Status = status
	if err := k8sClient.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
}

// TestEnvtestDeploymentWatch verifies that Deployment events alone update status, and that
// replica counts moving within one status don't reconcile. refreshInterval is 1h, so nothing
// here can be explained by the resync.
func TestEnvtestDeploymentWatch(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	const view = "deployments"
	createNamespace(ctx, t, "deploy-a")
	createNamespace(ctx, t, "deploy-b")
	createView(ctx, t, view, cvv1.ClusterViewSpec{
		Namespaces:         []string{"deploy-a"},
		DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "web"}},
		RefreshInterval:    &metav1.Duration{Duration: time.Hour},
	})

	// waitFor waits for the view to report exactly these deployment fields.
	waitFor := func(t *testing.T, count int32, statuses cvv1.DeploymentStatusCounts, unhealthy ...cvv1.UnhealthyDeployment) {
		t.Helper()
		eventually(t, func() error {
			st, err := viewStatus(ctx, view)
			if err != nil {
				return err
			}
			if !meta.IsStatusConditionTrue(st.Conditions, cvv1.ConditionReady) || st.DeploymentCount != count ||
				st.DeploymentStatuses != statuses || !slices.Equal(st.UnhealthyDeployments, unhealthy) {
				return fmt.Errorf("count=%d statuses=%+v unhealthy=%+v conditions=%+v",
					st.DeploymentCount, st.DeploymentStatuses, st.UnhealthyDeployments, st.Conditions)
			}
			return nil
		})
	}
	// assertQuiet checks that change causes no reconcile of the view.
	assertQuiet := func(t *testing.T, what string, change func()) {
		t.Helper()
		time.Sleep(2 * time.Second) // let earlier events settle
		settled := reconciles.get(view)
		change()
		time.Sleep(3 * time.Second)
		if got := reconciles.get(view); got != settled {
			t.Errorf("%s triggered %d reconcile(s)", what, got-settled)
		}
	}
	waitFor(t, 0, cvv1.DeploymentStatusCounts{})

	web := clustertest.Deployment("deploy-a", "web", 3, 3, map[string]string{"tier": "web"})
	// Each subtest continues from the state the previous one left.
	t.Run("creation", func(t *testing.T) {
		createDeployment(ctx, t, clustertest.Deployment("deploy-a", "db", 1, 0, map[string]string{"tier": "db"}))
		if err := k8sClient.Create(ctx, web); err != nil {
			t.Fatal(err)
		}
		// Its spec hasn't been observed by a deployment controller yet.
		waitFor(t, 1, cvv1.DeploymentStatusCounts{Progressing: 1})
	})

	t.Run("status change", func(t *testing.T) {
		setDeploymentStatus(ctx, t, web, clustertest.Deployment("", "", 3, 3, nil).Status)
		waitFor(t, 1, cvv1.DeploymentStatusCounts{Available: 1})
		setDeploymentStatus(ctx, t, web, clustertest.Deployment("", "", 3, 1, nil).Status)
		waitFor(t, 1, cvv1.DeploymentStatusCounts{Degraded: 1},
			cvv1.UnhealthyDeployment{Namespace: "deploy-a", Name: "web", Status: cluster.DeploymentDegraded})
	})

	t.Run("replica count churn", func(t *testing.T) {
		assertQuiet(t, "replica counts changing while Degraded", func() {
			for _, available := range []int32{2, 0, 1, 2} {
				setDeploymentStatus(ctx, t, web, clustertest.Deployment("", "", 3, available, nil).Status)
			}
		})
	})

	t.Run("other namespace", func(t *testing.T) {
		assertQuiet(t, "a deployment outside the view's namespaces", func() {
			createDeployment(ctx, t, clustertest.Deployment("deploy-b", "web", 1, 1, map[string]string{"tier": "web"}))
		})
	})

	t.Run("label change", func(t *testing.T) {
		web.Labels = map[string]string{"tier": "db"}
		if err := k8sClient.Update(ctx, web); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 0, cvv1.DeploymentStatusCounts{})

		web.Labels = map[string]string{"tier": "web"}
		if err := k8sClient.Update(ctx, web); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 1, cvv1.DeploymentStatusCounts{Degraded: 1},
			cvv1.UnhealthyDeployment{Namespace: "deploy-a", Name: "web", Status: cluster.DeploymentDegraded})
	})

	t.Run("deletion", func(t *testing.T) {
		if err := k8sClient.Delete(ctx, web); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 0, cvv1.DeploymentStatusCounts{})
	})
}
