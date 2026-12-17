// Command clusterview runs the ClusterView operator and its HTTP API/UI in one process,
// sharing a single informer cache.
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/controller"
	"github.com/fayep/clusterview/internal/server"
	"github.com/fayep/clusterview/internal/version"
	"github.com/fayep/clusterview/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		apiAddr, metricsAddr, probeAddr string
		leaderElect, enableLogs         bool
		leaderElectionNamespace         string
		liveInterval                    time.Duration
		showVersion                     bool
	)
	flag.StringVar(&apiAddr, "api-bind-address", ":8080", "Address for the HTTP API and UI.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8082", "Address for Prometheus metrics. \"0\" disables.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address for health probes.")
	flag.BoolVar(&leaderElect, "leader-elect", true, "Enable leader election so only one replica reconciles.")
	flag.StringVar(&leaderElectionNamespace, "leader-election-namespace", "", "Namespace for the leader election Lease (defaults to the pod namespace).")
	flag.BoolVar(&enableLogs, "enable-pod-logs", true, "Serve pod logs through the API.")
	flag.DurationVar(&liveInterval, "live-update-interval", time.Second, "Minimum interval between live-update notifications to the UI.")
	flag.BoolVar(&showVersion, "version", false, "Print version information and exit.")
	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if showVersion {
		fmt.Println(version.Get())
		return nil
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))
	log := ctrl.Log.WithName("setup")

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(cvv1.AddToScheme(scheme))

	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("loading kubeconfig: %w", err)
	}
	cfg.UserAgent = version.UserAgent()

	// Exposes clusterview_build_info{version,commit,goversion} with value 1.
	buildInfo := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "clusterview_build_info",
		Help: "Build information of the running clusterview operator.",
	}, []string{"version", "commit", "goversion"})
	vi := version.Get()
	buildInfo.WithLabelValues(vi.Version, vi.Commit, vi.GoVersion).Set(1)
	ctrlmetrics.Registry.MustRegister(buildInfo)

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "clusterview.example.com",
		LeaderElectionNamespace: leaderElectionNamespace,
		// The lease is released on shutdown; a new replica can take over without waiting for it
		// to expire. The manager must not do leader-only work after its context is cancelled.
		LeaderElectionReleaseOnCancel: true,
		Cache: cache.Options{
			// Cached objects have no managedFields; nothing reading from the cache may rely on them.
			DefaultTransform: cache.TransformStripManagedFields(),
			// Pods, Nodes and Deployments are cached with only the fields ClusterView reads (see
			// cluster.TrimPod, TrimNode and TrimDeployment); these replace the default transform for those types.
			ByObject: map[client.Object]cache.ByObject{
				&corev1.Pod{}:        {Transform: cluster.TrimPod},
				&corev1.Node{}:       {Transform: cluster.TrimNode},
				&appsv1.Deployment{}: {Transform: cluster.TrimDeployment},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	ctx := ctrl.SetupSignalHandler()
	if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, cluster.PodNodeNameIndex, cluster.IndexPodNodeName); err != nil {
		return fmt.Errorf("indexing pods by node: %w", err)
	}
	if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, cluster.PodDeploymentIndex, cluster.IndexPodDeployment); err != nil {
		return fmt.Errorf("indexing pods by deployment: %w", err)
	}

	// /readyz waits for the informers registered when it's called. Registering every cached type
	// before the manager starts keeps the pod unready until all of them have synced, including
	// when the operator isn't allowed to list one.
	for _, obj := range []client.Object{&corev1.Node{}, &corev1.Pod{}, &appsv1.Deployment{}, &cvv1.ClusterView{}} {
		if _, err := mgr.GetCache().GetInformer(ctx, obj); err != nil {
			return fmt.Errorf("registering informer for %T: %w", obj, err)
		}
	}

	if err := (&controller.ClusterViewReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up controller: %w", err)
	}

	static, err := fs.Sub(web.Static, "static")
	if err != nil {
		return fmt.Errorf("loading embedded UI: %w", err)
	}
	srvOpts := server.Options{
		Addr:               apiAddr,
		Cache:              mgr.GetCache(),
		Client:             mgr.GetClient(),
		APIReader:          mgr.GetAPIReader(),
		Static:             static,
		LiveUpdateInterval: liveInterval,
		Log:                ctrl.Log.WithName("api"),
	}
	if enableLogs {
		cs, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return fmt.Errorf("creating clientset: %w", err)
		}
		srvOpts.Clientset = cs
	}
	if err := mgr.Add(server.New(srvOpts)); err != nil {
		return fmt.Errorf("adding API server: %w", err)
	}

	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return fmt.Errorf("adding healthz check: %w", err)
	}
	// /readyz fails until the informer cache has synced.
	if err := mgr.AddReadyzCheck("cache-sync", func(req *http.Request) error {
		c, cancel := context.WithTimeout(req.Context(), time.Second)
		defer cancel()
		if !mgr.GetCache().WaitForCacheSync(c) {
			return fmt.Errorf("informer cache not synced")
		}
		return nil
	}); err != nil {
		return fmt.Errorf("adding readyz check: %w", err)
	}

	log.Info("starting manager", "version", vi.Version, "commit", vi.Commit, "api", apiAddr, "leaderElection", leaderElect)
	return mgr.Start(ctx)
}
