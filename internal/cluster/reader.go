package cluster

import (
	"context"
	"fmt"
	"sort"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// PodNodeNameIndex is the cache field index on Pod spec.nodeName. It must be registered with
// the manager's field indexer (see IndexPodNodeName) before the cache starts.
const PodNodeNameIndex = "spec.nodeName"

// IndexPodNodeName extracts the node name for the PodNodeNameIndex.
func IndexPodNodeName(obj client.Object) []string {
	p, ok := obj.(*corev1.Pod)
	if !ok || p.Spec.NodeName == "" {
		return nil
	}
	return []string{p.Spec.NodeName}
}

// Reader builds views from a (normally cache-backed) client.
type Reader struct {
	Client client.Reader
	Now    func() time.Time
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reads use client.UnsafeDisableDeepCopy: with a cache-backed client the returned objects share
// their maps and slices with the cache, which avoids copying every Pod on each call. Build,
// BuildDeployments, the Convert functions and anything else handed these objects must never modify them.

// Snapshot lists all nodes, pods and deployments and aggregates them. Node requests include pods from every
// namespace; the filter's namespaces only limit pod counts and phases.
func (r *Reader) Snapshot(ctx context.Context, f Filter) (Snapshot, error) {
	var nodes corev1.NodeList
	if err := r.Client.List(ctx, &nodes, client.UnsafeDisableDeepCopy); err != nil {
		return Snapshot{}, fmt.Errorf("listing nodes: %w", err)
	}
	var pods corev1.PodList
	if err := r.Client.List(ctx, &pods, client.UnsafeDisableDeepCopy); err != nil {
		return Snapshot{}, fmt.Errorf("listing pods: %w", err)
	}
	snap := Build(nodes.Items, pods.Items, f, r.now())
	deps, sum, err := r.listDeployments(ctx, f)
	if err != nil {
		return Snapshot{}, err
	}
	snap.Deployments, snap.Summary.Deployments = deps, sum
	return snap, nil
}

// Deployments returns the deployments that pass the filter, sorted by namespace and name.
func (r *Reader) Deployments(ctx context.Context, f Filter) ([]Deployment, error) {
	deps, _, err := r.listDeployments(ctx, f)
	return deps, err
}

func (r *Reader) listDeployments(ctx context.Context, f Filter) ([]Deployment, DeploymentSummary, error) {
	var list appsv1.DeploymentList
	if err := r.Client.List(ctx, &list, client.UnsafeDisableDeepCopy); err != nil {
		return nil, DeploymentSummary{}, fmt.Errorf("listing deployments: %w", err)
	}
	deps, sum := BuildDeployments(list.Items, f)
	return deps, sum, nil
}

// DeploymentDetail is a deployment plus the pods it manages.
type DeploymentDetail struct {
	Deployment
	Pods []Pod `json:"pods"`
}

// DeploymentDetail returns a deployment and its pods (see IndexPodDeployment), including
// unscheduled pods and, whatever the filter's node selector, pods on any node. It returns a
// NotFound API error when the deployment doesn't exist or is excluded by the filter.
func (r *Reader) DeploymentDetail(ctx context.Context, namespace, name string, f Filter) (DeploymentDetail, error) {
	var dep appsv1.Deployment
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &dep, client.UnsafeDisableDeepCopy); err != nil {
		return DeploymentDetail{}, err
	}
	if !f.MatchesDeployment(&dep) {
		return DeploymentDetail{}, errDeploymentFiltered(name)
	}
	var pods corev1.PodList
	if err := r.Client.List(ctx, &pods, client.InNamespace(namespace), client.MatchingFields{PodDeploymentIndex: name}, client.UnsafeDisableDeepCopy); err != nil {
		return DeploymentDetail{}, fmt.Errorf("listing pods of deployment %s/%s: %w", namespace, name, err)
	}
	out := DeploymentDetail{Deployment: ConvertDeployment(&dep), Pods: make([]Pod, 0, len(pods.Items))}
	for i := range pods.Items {
		out.Pods = append(out.Pods, ConvertPod(&pods.Items[i]))
	}
	sortPods(out.Pods)
	return out, nil
}

// NodeDetail is a node plus the pods scheduled on it.
type NodeDetail struct {
	Node
	Pods []Pod `json:"pods"`
}

// NodeDetail returns a node and its pods (namespace-filtered). It returns a NotFound API error
// when the node doesn't exist or is excluded by the filter's node selector.
func (r *Reader) NodeDetail(ctx context.Context, name string, f Filter) (NodeDetail, error) {
	var node corev1.Node
	if err := r.Client.Get(ctx, client.ObjectKey{Name: name}, &node, client.UnsafeDisableDeepCopy); err != nil {
		return NodeDetail{}, err
	}
	var pods corev1.PodList
	if err := r.Client.List(ctx, &pods, client.MatchingFields{PodNodeNameIndex: name}, client.UnsafeDisableDeepCopy); err != nil {
		return NodeDetail{}, fmt.Errorf("listing pods on node %q: %w", name, err)
	}
	snap := Build([]corev1.Node{node}, pods.Items, f, r.now())
	if len(snap.Nodes) == 0 {
		return NodeDetail{}, errNodeFiltered(name)
	}
	out := NodeDetail{Node: snap.Nodes[0], Pods: make([]Pod, 0, len(pods.Items))}
	for i := range pods.Items {
		if f.MatchesNamespace(pods.Items[i].Namespace) {
			out.Pods = append(out.Pods, ConvertPod(&pods.Items[i]))
		}
	}
	sortPods(out.Pods)
	return out, nil
}

// sortPods orders pods by namespace and name.
func sortPods(pods []Pod) {
	sort.Slice(pods, func(i, j int) bool {
		if pods[i].Namespace != pods[j].Namespace {
			return pods[i].Namespace < pods[j].Namespace
		}
		return pods[i].Name < pods[j].Name
	})
}
