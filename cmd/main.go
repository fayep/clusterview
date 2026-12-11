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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	cvv1 "github.com/example/clusterview/api/v1alpha1"
	"github.com/example/clusterview/internal/cluster"
	"github.com/example/clusterview/internal/controller"
	"github.com/example/clusterview/internal/server"
	"github.com/example/clusterview/internal/version"
	"github.com/example/clusterview/web"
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

	// clusterview_build_info{version,commit} 1, the conventional way to expose the running version.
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
		// Release the lease on shutdown so a new replica takes over immediately on rollout.
		LeaderElectionReleaseOnCancel: true,
		Cache: cache.Options{
			// managedFields are a large share of each object's size and unused here.
			DefaultTransform: cache.TransformStripManagedFields(),
		},
	})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	ctx := ctrl.SetupSignalHandler()
	if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, cluster.PodNodeNameIndex, cluster.IndexPodNodeName); err != nil {
		return fmt.Errorf("indexing pods by node: %w", err)
	}

	if err := (&controller.ClusterViewReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up controller: %w", err)
	}

	static, err := fs.Sub(web.Static, "static")
	if err != nil {
		return err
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
		return err
	}
	// Ready once the informer cache has synced, so the Service doesn't route to a pod that
	// would serve an empty cluster.
	if err := mgr.AddReadyzCheck("cache-sync", func(req *http.Request) error {
		c, cancel := context.WithTimeout(req.Context(), time.Second)
		defer cancel()
		if !mgr.GetCache().WaitForCacheSync(c) {
			return fmt.Errorf("informer cache not synced")
		}
		return nil
	}); err != nil {
		return err
	}

	log.Info("starting manager", "version", vi.Version, "commit", vi.Commit, "api", apiAddr, "leaderElection", leaderElect)
	return mgr.Start(ctx)
}
