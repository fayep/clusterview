package cluster

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	cvv1 "github.com/example/clusterview/api/v1alpha1"
)

// Filter selects which nodes and pods are aggregated. The zero value selects everything.
type Filter struct {
	// Namespaces limits pods to these namespaces. Empty means all.
	Namespaces []string
	// NodeSelector limits nodes. Nil means all.
	NodeSelector labels.Selector
}

// FilterFromSpec converts a ClusterView spec into a Filter.
func FilterFromSpec(spec cvv1.ClusterViewSpec) (Filter, error) {
	f := Filter{Namespaces: spec.Namespaces}
	if spec.NodeSelector != nil {
		sel, err := metav1.LabelSelectorAsSelector(spec.NodeSelector)
		if err != nil {
			return Filter{}, fmt.Errorf("invalid nodeSelector: %w", err)
		}
		f.NodeSelector = sel
	}
	return f, nil
}

// MatchesNamespace reports whether pods in ns pass the namespace filter.
func (f Filter) MatchesNamespace(ns string) bool {
	return len(f.Namespaces) == 0 || slices.Contains(f.Namespaces, ns)
}

// MatchesNode reports whether the node passes the node selector.
func (f Filter) MatchesNode(n *corev1.Node) bool {
	return f.NodeSelector == nil || f.NodeSelector.Empty() || f.NodeSelector.Matches(labels.Set(n.Labels))
}

// AllPhases lists pod phases in display order.
var AllPhases = []corev1.PodPhase{corev1.PodPending, corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed, corev1.PodUnknown}

func newPhaseMap() map[string]int {
	m := make(map[string]int, len(AllPhases))
	for _, p := range AllPhases {
		m[string(p)] = 0
	}
	return m
}

// Build aggregates nodes and pods into a Snapshot. Pods are not attached to nodes in the
// snapshot (use PodsForNode for that) to keep the cluster-wide payload small.
func Build(nodes []corev1.Node, pods []corev1.Pod, f Filter, now time.Time) Snapshot {
	snap := Snapshot{
		GeneratedAt: now,
		Summary:     Summary{PodPhases: newPhaseMap()},
		Nodes:       make([]Node, 0, len(nodes)),
	}

	index := make(map[string]int, len(nodes)) // node name -> position in snap.Nodes
	for i := range nodes {
		n := &nodes[i]
		if !f.MatchesNode(n) {
			continue
		}
		index[n.Name] = len(snap.Nodes)
		snap.Nodes = append(snap.Nodes, ConvertNode(n))
	}

	for i := range pods {
		p := &pods[i]
		var node *Node
		if p.Spec.NodeName != "" {
			pos, ok := index[p.Spec.NodeName]
			if !ok {
				continue // scheduled on a node outside the selector (or one we haven't seen yet)
			}
			node = &snap.Nodes[pos]
			if !isTerminated(p) {
				node.Requested = node.Requested.add(podRequests(p))
			}
		}
		if !f.MatchesNamespace(p.Namespace) {
			continue
		}
		phase := phaseOf(p)
		snap.Summary.Pods++
		snap.Summary.PodPhases[phase]++
		if node == nil {
			snap.Summary.UnscheduledPods++
			continue
		}
		node.PodCount++
		node.PodPhases[phase]++
	}

	for i := range snap.Nodes {
		n := &snap.Nodes[i]
		snap.Summary.Nodes++
		if n.Ready {
			snap.Summary.ReadyNodes++
		} else {
			snap.Summary.NotReadyNodes++
		}
		snap.Summary.Capacity = snap.Summary.Capacity.add(n.Capacity)
		snap.Summary.Allocatable = snap.Summary.Allocatable.add(n.Allocatable)
		snap.Summary.Requested = snap.Summary.Requested.add(n.Requested)
	}
	sort.Slice(snap.Nodes, func(i, j int) bool { return snap.Nodes[i].Name < snap.Nodes[j].Name })
	return snap
}

// ConvertNode maps a corev1.Node to the API type (without pod-derived fields).
func ConvertNode(n *corev1.Node) Node {
	out := Node{
		Name:           n.Name,
		Status:         NodeUnknown,
		Unschedulable:  n.Spec.Unschedulable,
		Roles:          nodeRoles(n),
		KubeletVersion: n.Status.NodeInfo.KubeletVersion,
		OSImage:        n.Status.NodeInfo.OSImage,
		Architecture:   n.Status.NodeInfo.Architecture,
		CreatedAt:      n.CreationTimestamp.Time,
		Conditions:     make([]NodeCondition, 0, len(n.Status.Conditions)),
		Capacity:       fromResourceList(n.Status.Capacity),
		Allocatable:    fromResourceList(n.Status.Allocatable),
		PodPhases:      newPhaseMap(),
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			out.InternalIP = a.Address
			break
		}
	}
	for _, c := range n.Status.Conditions {
		out.Conditions = append(out.Conditions, NodeCondition{
			Type:               string(c.Type),
			Status:             string(c.Status),
			Reason:             c.Reason,
			Message:            c.Message,
			LastTransitionTime: c.LastTransitionTime.Time,
		})
		if c.Type == corev1.NodeReady {
			switch c.Status {
			case corev1.ConditionTrue:
				out.Status, out.Ready = NodeReady, true
			case corev1.ConditionFalse:
				out.Status = NodeNotReady
			}
		}
	}
	for _, t := range n.Spec.Taints {
		s := t.Key
		if t.Value != "" {
			s += "=" + t.Value
		}
		out.Taints = append(out.Taints, s+":"+string(t.Effect))
	}
	return out
}

// IsNodeReady reports whether the node's Ready condition is True.
func IsNodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func nodeRoles(n *corev1.Node) []string {
	const prefix = "node-role.kubernetes.io/"
	roles := []string{}
	for k := range n.Labels {
		if r, ok := strings.CutPrefix(k, prefix); ok && r != "" {
			roles = append(roles, r)
		}
	}
	sort.Strings(roles)
	return roles
}

// ConvertPod maps a corev1.Pod to the API type.
func ConvertPod(p *corev1.Pod) Pod {
	out := Pod{
		Namespace:  p.Namespace,
		Name:       p.Name,
		NodeName:   p.Spec.NodeName,
		Phase:      phaseOf(p),
		Reason:     p.Status.Reason,
		PodIP:      p.Status.PodIP,
		CreatedAt:  p.CreationTimestamp.Time,
		Deleting:   p.DeletionTimestamp != nil,
		Containers: make([]Container, 0, len(p.Spec.Containers)),
	}
	statuses := make(map[string]corev1.ContainerStatus, len(p.Status.ContainerStatuses))
	for _, cs := range p.Status.ContainerStatuses {
		statuses[cs.Name] = cs
	}
	ready := 0
	for _, c := range p.Spec.Containers {
		ct := Container{Name: c.Name, Image: c.Image, State: "waiting"}
		if cs, ok := statuses[c.Name]; ok {
			ct.Ready = cs.Ready
			ct.Restarts = cs.RestartCount
			switch {
			case cs.State.Running != nil:
				ct.State = "running"
			case cs.State.Terminated != nil:
				ct.State, ct.Reason = "terminated", cs.State.Terminated.Reason
			case cs.State.Waiting != nil:
				ct.Reason = cs.State.Waiting.Reason
			}
		}
		if ct.Ready {
			ready++
		}
		out.Restarts += ct.Restarts
		// Surface the most actionable container reason (e.g. CrashLoopBackOff) at pod level.
		if ct.Reason != "" && ct.Reason != "Completed" && out.Reason == "" {
			out.Reason = ct.Reason
		}
		out.Containers = append(out.Containers, ct)
	}
	out.Ready = fmt.Sprintf("%d/%d", ready, len(p.Spec.Containers))
	return out
}

func phaseOf(p *corev1.Pod) string {
	if p.Status.Phase == "" {
		return string(corev1.PodPending)
	}
	return string(p.Status.Phase)
}

func isTerminated(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// podRequests approximates the scheduler's view of a pod's requests:
// max(sum(containers), max(initContainers)) + overhead. Sidecar (restartable init) container
// semantics are intentionally ignored for simplicity.
func podRequests(p *corev1.Pod) Resources {
	var sum, initMax Resources
	for _, c := range p.Spec.Containers {
		sum = sum.add(fromResourceList(c.Resources.Requests))
	}
	for _, c := range p.Spec.InitContainers {
		r := fromResourceList(c.Resources.Requests)
		initMax.CPUMilli = max(initMax.CPUMilli, r.CPUMilli)
		initMax.MemoryBytes = max(initMax.MemoryBytes, r.MemoryBytes)
	}
	out := Resources{
		CPUMilli:    max(sum.CPUMilli, initMax.CPUMilli),
		MemoryBytes: max(sum.MemoryBytes, initMax.MemoryBytes),
	}
	return out.add(fromResourceList(p.Spec.Overhead))
}

func fromResourceList(rl corev1.ResourceList) Resources {
	var r Resources
	if q, ok := rl[corev1.ResourceCPU]; ok {
		r.CPUMilli = q.MilliValue()
	}
	if q, ok := rl[corev1.ResourceMemory]; ok {
		r.MemoryBytes = q.Value()
	}
	if q, ok := rl[corev1.ResourcePods]; ok {
		r.Pods = q.Value()
	}
	return r
}

func (r Resources) add(o Resources) Resources {
	return Resources{CPUMilli: r.CPUMilli + o.CPUMilli, MemoryBytes: r.MemoryBytes + o.MemoryBytes, Pods: r.Pods + o.Pods}
}
