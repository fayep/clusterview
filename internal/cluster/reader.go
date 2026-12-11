package cluster

import (
	"context"
	"fmt"
	"sort"
	"time"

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

// Snapshot lists all nodes and pods and aggregates them. Pods are listed cluster-wide (rather
// than per namespace) because node requests must include every pod; the namespace filter is
// applied during aggregation. With a cache-backed client this is an in-memory operation.
func (r *Reader) Snapshot(ctx context.Context, f Filter) (Snapshot, error) {
	var nodes corev1.NodeList
	if err := r.Client.List(ctx, &nodes); err != nil {
		return Snapshot{}, fmt.Errorf("listing nodes: %w", err)
	}
	var pods corev1.PodList
	if err := r.Client.List(ctx, &pods); err != nil {
		return Snapshot{}, fmt.Errorf("listing pods: %w", err)
	}
	return Build(nodes.Items, pods.Items, f, r.now()), nil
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
	if err := r.Client.Get(ctx, client.ObjectKey{Name: name}, &node); err != nil {
		return NodeDetail{}, err
	}
	var pods corev1.PodList
	if err := r.Client.List(ctx, &pods, client.MatchingFields{PodNodeNameIndex: name}); err != nil {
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
	sort.Slice(out.Pods, func(i, j int) bool {
		if out.Pods[i].Namespace != out.Pods[j].Namespace {
			return out.Pods[i].Namespace < out.Pods[j].Namespace
		}
		return out.Pods[i].Name < out.Pods[j].Name
	})
	return out, nil
}
