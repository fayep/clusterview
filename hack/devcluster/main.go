// Command devcluster starts a throwaway kube-apiserver + etcd (envtest), installs the CRD,
// seeds fake Nodes, Pods, Deployments, Events and ClusterViews, and keeps mutating them so the UI
// has live data to show. It writes a kubeconfig the operator can be pointed at:
//
//	make dev   # runs this and the operator together
//
// There is no kubelet, so pod logs are unavailable in this mode; use kind for that. There is no
// deployment controller either: this command creates the Deployments' pods and sets their status.
package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "devcluster:", err)
		os.Exit(1)
	}
}

func run() error {
	kubeconfig := "bin/devcluster.kubeconfig"
	if len(os.Args) > 1 {
		kubeconfig = os.Args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("deploy", "crd")}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		return fmt.Errorf("starting envtest (is KUBEBUILDER_ASSETS set? use `make dev`): %w", err)
	}
	defer func() { _ = env.Stop() }()

	user, err := env.AddUser(envtest.User{Name: "dev", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		return fmt.Errorf("adding envtest user: %w", err)
	}
	kc, err := user.KubeConfig()
	if err != nil {
		return fmt.Errorf("building kubeconfig: %w", err)
	}
	if err := os.WriteFile(kubeconfig, kc, 0o600); err != nil {
		return fmt.Errorf("writing kubeconfig: %w", err)
	}

	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = cvv1.AddToScheme(scheme)
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating client: %w", err)
	}
	s := &seeder{c: c}
	if err := s.seed(ctx); err != nil {
		return fmt.Errorf("seeding fake cluster: %w", err)
	}
	fmt.Printf("devcluster ready; kubeconfig written to %s\n", kubeconfig)

	// Churn: flip pod phases, bump restarts, roll out a deployment, toggle a node's readiness,
	// emit events.
	t := time.NewTicker(4 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if err := s.churn(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "churn:", err)
			}
		}
	}
}

type seeder struct {
	c    client.Client
	pods []*corev1.Pod // pods without a Deployment
	deps map[string]*deployment
	tick int
}

var nodeSpecs = []struct {
	name, role, cpu, mem string
}{
	{"control-plane-1", "control-plane", "4", "8Gi"},
	{"worker-a1", "worker", "8", "32Gi"},
	{"worker-a2", "worker", "8", "32Gi"},
	{"worker-b1", "worker", "16", "64Gi"},
}

// workloads have no Deployment, only pods.
var workloads = []struct {
	ns, name string
	replicas int
	cpu, mem string
}{
	{"kube-system", "kube-proxy", 4, "50m", "64Mi"},
	{"shop", "postgres", 1, "1", "2Gi"},
	{"batch", "report-job", 2, "2", "4Gi"},
}

func (s *seeder) seed(ctx context.Context) error {
	for _, ns := range []string{"shop", "batch", "clusterview-system"} {
		if err := s.c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			return fmt.Errorf("creating namespace %s: %w", ns, err)
		}
	}
	for _, ns := range []string{"default", "kube-system", "shop", "batch", "clusterview-system"} {
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "default"}}
		if err := s.c.Create(ctx, sa); client.IgnoreAlreadyExists(err) != nil {
			return fmt.Errorf("creating service account %s/default: %w", ns, err)
		}
	}
	for i, ns := range nodeSpecs {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: ns.name, Labels: map[string]string{
			"node-role.kubernetes.io/" + ns.role: "", "kubernetes.io/arch": "arm64", "pool": map[bool]string{true: "b", false: "a"}[i == 3],
		}}}
		if ns.role == "control-plane" {
			n.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
		}
		if err := s.c.Create(ctx, n); err != nil {
			return fmt.Errorf("creating node %s: %w", n.Name, err)
		}
		rl := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(ns.cpu), corev1.ResourceMemory: resource.MustParse(ns.mem), corev1.ResourcePods: resource.MustParse("110")}
		alloc := rl.DeepCopy()
		alloc[corev1.ResourceCPU] = *resource.NewMilliQuantity(rl.Cpu().MilliValue()-200, resource.DecimalSI)
		n.Status = corev1.NodeStatus{
			Capacity: rl, Allocatable: alloc,
			Addresses:  []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("10.0.0.%d", 10+i)}},
			NodeInfo:   corev1.NodeSystemInfo{KubeletVersion: "v1.37.0", OSImage: "Debian GNU/Linux 12 (bookworm)", Architecture: "arm64"},
			Conditions: nodeConditions(true),
		}
		if err := s.c.Status().Update(ctx, n); err != nil {
			return fmt.Errorf("setting status of node %s: %w", n.Name, err)
		}
	}

	for _, w := range workloads {
		for r := range w.replicas {
			node := workerFor(w.name, r)
			if w.name == "kube-proxy" {
				node = nodeSpecs[r].name
			}
			p := newPod(w.ns, fmt.Sprintf("%s-%d", w.name, r), w.name, image(w.name, 0), node, w.cpu, w.mem)
			if err := s.createPod(ctx, p, corev1.PodRunning); err != nil {
				return err
			}
			s.pods = append(s.pods, p)
		}
	}
	if err := s.seedDeployments(ctx); err != nil {
		return err
	}

	for _, cv := range []*cvv1.ClusterView{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}, Spec: cvv1.ClusterViewSpec{RefreshInterval: &metav1.Duration{Duration: 30 * time.Second}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "shop"}, Spec: cvv1.ClusterViewSpec{Namespaces: []string{"shop"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "pool-a"}, Spec: cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "a"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "storefront"}, Spec: cvv1.ClusterViewSpec{
			Namespaces:         []string{"shop"},
			DeploymentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "storefront"}},
		}},
	} {
		if err := s.c.Create(ctx, cv); err != nil {
			return fmt.Errorf("creating ClusterView %s: %w", cv.Name, err)
		}
	}
	return nil
}

func (s *seeder) churn(ctx context.Context) error {
	s.tick++
	// A crash-looping checkout pod, which leaves its Deployment a replica short on even ticks.
	checkout := s.deps["checkout"]
	p := checkout.pods[len(checkout.pods)-1]
	if err := s.c.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
		return err
	}
	restarts := p.Status.ContainerStatuses[0].RestartCount + 1
	phase := corev1.PodRunning
	if s.tick%2 == 0 {
		p.Status = podStatus(p.Spec.Containers[0].Name, phase, restarts)
		p.Status.ContainerStatuses[0].Ready = false
		p.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	} else {
		p.Status = podStatus(p.Spec.Containers[0].Name, phase, restarts)
	}
	if err := s.c.Status().Update(ctx, p); err != nil {
		return err
	}
	if err := s.event(ctx, p.Namespace, "Pod", p.Name, "Warning", "BackOff", "Back-off restarting failed container"); err != nil {
		return err
	}
	if err := s.syncDeployment(ctx, checkout); err != nil {
		return err
	}

	// frontend rolls out a new version every rolloutEvery ticks, one pod per tick.
	if step := s.tick%rolloutEvery - rolloutStart; step >= 0 {
		if err := s.rolloutStep(ctx, s.deps["frontend"], step); err != nil {
			return err
		}
	}

	// Batch jobs alternate between Running and Succeeded/Failed.
	for i, bp := range s.pods {
		if bp.Namespace != "batch" {
			continue
		}
		if err := s.c.Get(ctx, client.ObjectKeyFromObject(bp), bp); err != nil {
			return err
		}
		phases := []corev1.PodPhase{corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed, corev1.PodPending}
		bp.Status = podStatus(bp.Spec.Containers[0].Name, phases[(s.tick+i)%len(phases)], 0)
		if err := s.c.Status().Update(ctx, bp); err != nil {
			return err
		}
	}

	// worker-b1 flaps NotReady every few ticks.
	if s.tick%5 == 0 || s.tick%5 == 2 {
		var n corev1.Node
		if err := s.c.Get(ctx, client.ObjectKey{Name: "worker-b1"}, &n); err != nil {
			return err
		}
		ready := s.tick%5 == 2
		n.Status.Conditions = nodeConditions(ready)
		if err := s.c.Status().Update(ctx, &n); err != nil {
			return err
		}
		reason := map[bool]string{true: "NodeReady", false: "NodeNotReady"}[ready]
		if err := s.event(ctx, "default", "Node", n.Name, "Normal", reason, fmt.Sprintf("Node %s status is now: %s", n.Name, reason)); err != nil {
			return err
		}
	}
	return nil
}

func (s *seeder) event(ctx context.Context, ns, kind, name, typ, reason, msg string) error {
	now := metav1.Now()
	src := corev1.EventSource{Component: "kubelet", Host: name}
	if kind == "Deployment" {
		src = corev1.EventSource{Component: "deployment-controller"}
	}
	return s.c.Create(ctx, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: ns, GenerateName: name + "."},
		InvolvedObject: corev1.ObjectReference{Kind: kind, Name: name, Namespace: map[bool]string{true: "", false: ns}[kind == "Node"]},
		Type:           typ, Reason: reason, Message: msg, Count: 1,
		FirstTimestamp: now, LastTimestamp: now,
		Source: src,
	})
}

// workerFor spreads a workload's pods over the worker nodes.
func workerFor(name string, replica int) string {
	return nodeSpecs[1+(replica+len(name))%3].name
}

func image(name string, minor int) string {
	return fmt.Sprintf("registry.example.com/%s:1.%d", name, minor)
}

// newPod returns a single-container pod. An empty node leaves it unscheduled.
func newPod(ns, name, container, img, node, cpu, mem string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{
			Name: container, Image: img,
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem),
			}},
		}}},
	}
}

// createPod creates the pod and gives it the status of a pod in that phase. Unscheduled pods
// keep the empty status the API server gives them.
func (s *seeder) createPod(ctx context.Context, p *corev1.Pod, phase corev1.PodPhase) error {
	if err := s.c.Create(ctx, p); err != nil {
		return fmt.Errorf("creating pod %s/%s: %w", p.Namespace, p.Name, err)
	}
	if p.Spec.NodeName == "" {
		return nil
	}
	p.Status = podStatus(p.Spec.Containers[0].Name, phase, 0)
	if err := s.c.Status().Update(ctx, p); err != nil {
		return fmt.Errorf("setting status of pod %s/%s: %w", p.Namespace, p.Name, err)
	}
	return nil
}

func nodeConditions(ready bool) []corev1.NodeCondition {
	now := metav1.Now()
	rs, reason := corev1.ConditionTrue, "KubeletReady"
	if !ready {
		rs, reason = corev1.ConditionUnknown, "NodeStatusUnknown"
	}
	return []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: rs, Reason: reason, Message: "kubelet status", LastTransitionTime: now, LastHeartbeatTime: now},
		{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientMemory", LastTransitionTime: now},
		{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasNoDiskPressure", LastTransitionTime: now},
		{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientPID", LastTransitionTime: now},
	}
}

func podStatus(container string, phase corev1.PodPhase, restarts int32) corev1.PodStatus {
	running := phase == corev1.PodRunning
	st := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	switch phase {
	case corev1.PodSucceeded:
		st = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}
	case corev1.PodFailed:
		st = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}
	case corev1.PodPending:
		st = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
	}
	return corev1.PodStatus{
		Phase: phase, PodIP: fmt.Sprintf("10.244.%d.%d", rand.IntN(4), 2+rand.IntN(250)),
		ContainerStatuses: []corev1.ContainerStatus{{Name: container, Ready: running, RestartCount: restarts, State: st}},
	}
}
