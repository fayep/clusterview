// Package cluster turns Nodes and Pods into the aggregated views used by both the
// controller (ClusterView status) and the HTTP API. Everything here is a pure function of its
// inputs so it can be unit-tested without a cluster.
package cluster

import "time"

// Resources is a compact, JSON-friendly resource quantity set.
type Resources struct {
	CPUMilli    int64 `json:"cpuMilli"`
	MemoryBytes int64 `json:"memoryBytes"`
	Pods        int64 `json:"pods,omitempty"`
}

// NodeCondition mirrors corev1.NodeCondition with only the fields the UI needs.
type NodeCondition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// NodeStatus values.
const (
	NodeReady    = "Ready"
	NodeNotReady = "NotReady"
	NodeUnknown  = "Unknown"
)

// Node is the API representation of a node.
type Node struct {
	Name           string          `json:"name"`
	Status         string          `json:"status"` // Ready, NotReady or Unknown
	Ready          bool            `json:"ready"`
	Unschedulable  bool            `json:"unschedulable"`
	Roles          []string        `json:"roles"`
	InternalIP     string          `json:"internalIP,omitempty"`
	KubeletVersion string          `json:"kubeletVersion,omitempty"`
	OSImage        string          `json:"osImage,omitempty"`
	Architecture   string          `json:"architecture,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
	Conditions     []NodeCondition `json:"conditions"`
	Taints         []string        `json:"taints,omitempty"`

	Capacity    Resources `json:"capacity"`
	Allocatable Resources `json:"allocatable"`
	// Requested is the sum of container requests of non-terminated pods on the node
	// (all namespaces, regardless of filter, because it describes node pressure).
	Requested Resources `json:"requested"`

	PodCount  int            `json:"podCount"` // pods matching the namespace filter
	PodPhases map[string]int `json:"podPhases"`
}

// Container is a container within a pod.
type Container struct {
	Name     string `json:"name"`
	Image    string `json:"image"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
	State    string `json:"state"`            // running, waiting, terminated
	Reason   string `json:"reason,omitempty"` // e.g. CrashLoopBackOff
}

// Pod is the API representation of a pod.
type Pod struct {
	Namespace  string      `json:"namespace"`
	Name       string      `json:"name"`
	NodeName   string      `json:"nodeName,omitempty"`
	Phase      string      `json:"phase"`
	Reason     string      `json:"reason,omitempty"` // most relevant waiting/terminated reason
	Ready      string      `json:"ready"`            // "1/2"
	Restarts   int32       `json:"restarts"`
	PodIP      string      `json:"podIP,omitempty"`
	CreatedAt  time.Time   `json:"createdAt"`
	Deleting   bool        `json:"deleting,omitempty"`
	Containers []Container `json:"containers"`
}

// Summary is the cluster-wide aggregate.
type Summary struct {
	Nodes           int            `json:"nodes"`
	ReadyNodes      int            `json:"readyNodes"`
	NotReadyNodes   int            `json:"notReadyNodes"`
	Pods            int            `json:"pods"`
	UnscheduledPods int            `json:"unscheduledPods"`
	PodPhases       map[string]int `json:"podPhases"`
	Capacity        Resources      `json:"capacity"`
	Allocatable     Resources      `json:"allocatable"`
	Requested       Resources      `json:"requested"`
}

// Snapshot is the full aggregated state for a filter.
type Snapshot struct {
	GeneratedAt time.Time `json:"generatedAt"`
	Summary     Summary   `json:"summary"`
	Nodes       []Node    `json:"nodes"`
}
