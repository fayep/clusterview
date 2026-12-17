package cluster

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
)

// Filter selects which nodes, pods and deployments are aggregated. The zero value selects everything.
type Filter struct {
	// Namespaces limits pods and deployments to these namespaces. Empty means all.
	Namespaces []string
	// NodeSelector limits nodes. Nil means all.
	NodeSelector labels.Selector
	// DeploymentSelector limits deployments, in addition to Namespaces. Nil means all.
	DeploymentSelector labels.Selector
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
	if spec.DeploymentSelector != nil {
		sel, err := metav1.LabelSelectorAsSelector(spec.DeploymentSelector)
		if err != nil {
			return Filter{}, fmt.Errorf("invalid deploymentSelector: %w", err)
		}
		f.DeploymentSelector = sel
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

// allPhases lists pod phases in display order.
var allPhases = []corev1.PodPhase{corev1.PodPending, corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed, corev1.PodUnknown}

func newPhaseMap() map[string]int {
	m := make(map[string]int, len(allPhases))
	for _, p := range allPhases {
		m[string(p)] = 0
	}
	return m
}

// Build aggregates nodes and pods into a Snapshot, without its deployment fields (see
// BuildDeployments). The snapshot does not list pods; use Reader.NodeDetail for the pods on a node. Build never modifies nodes or pods, which may be
// shared with the informer cache (see Reader).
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
		// Restart counts come from the kubelet; saturate rather than wrap when summing them.
		out.Restarts = int32(min(int64(out.Restarts)+int64(max(ct.Restarts, 0)), math.MaxInt32))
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
// max(sum(containers), max(initContainers)) + overhead. Sidecar (restartable init) containers
// are treated as ordinary init containers, which under-counts pods that use them.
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
		r.CPUMilli = capped(q, MaxCPUMilli, 1000, q.MilliValue)
	}
	if q, ok := rl[corev1.ResourceMemory]; ok {
		r.MemoryBytes = capped(q, MaxMemoryBytes, 1, q.Value)
	}
	if q, ok := rl[corev1.ResourcePods]; ok {
		r.Pods = capped(q, MaxPods, 1, q.Value)
	}
	return r
}

// Caps applied to every individual quantity (a node's capacity or allocatable, or a single
// container's request). Larger values are reported as the cap. Sums of capped values still
// saturate at math.MaxInt64 (see add).
const (
	MaxCPUMilli    int64 = 65_536 * 1000 // 65,536 cores
	MaxMemoryBytes int64 = 1 << 50       // 1 PiB
	MaxPods        int64 = 65_536
)

// Decimal exponents accepted by capped. Values above 10^maxDecimalExponent are reported as the
// cap; positive values below 10^minDecimalExponent as one unit (Kubernetes rounds tiny
// quantities up to its smallest unit too).
const (
	maxDecimalExponent = 30
	minDecimalExponent = -18
)

// capped returns conv() limited to [0, limit], where limit is in conv's unit and perUnit
// converts the quantity's base unit to that unit. Before converting, q's decimal exponent is
// checked with constant-time accessors; only quantities within the exponent bounds reach
// AsApproximateFloat64 and conv. Use only operations whose cost is independent of q's exponent
// before that check. The limits must stay far below math.MaxInt64 so that conv() cannot
// overflow when the float approximation is under the limit.
func capped(q resource.Quantity, limit, perUnit int64, conv func() int64) int64 {
	if q.Sign() <= 0 {
		return 0
	}
	switch e := decimalExponent(q); {
	case e > maxDecimalExponent:
		return limit
	case e < minDecimalExponent:
		return min(1, limit)
	}
	if q.AsApproximateFloat64()*float64(perUnit) >= float64(limit) {
		return limit
	}
	return min(max(conv(), 0), limit)
}

// decimalExponent approximates floor(log10(|q|)) to within ±1, in time independent of q's scale.
func decimalExponent(q resource.Quantity) int64 {
	d := q.AsDec() // q is a copy; AsDec may change its internal representation
	digits := int64(float64(d.UnscaledBig().BitLen()) * math.Log10(2))
	return digits - int64(d.Scale())
}

// add sums resources, saturating at math.MaxInt64. Inputs must be non-negative (as produced by
// capped).
func (r Resources) add(o Resources) Resources {
	return Resources{
		CPUMilli:    satAdd(r.CPUMilli, o.CPUMilli),
		MemoryBytes: satAdd(r.MemoryBytes, o.MemoryBytes),
		Pods:        satAdd(r.Pods, o.Pods),
	}
}

func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
