// Package cluster turns Nodes, Pods and Deployments into the aggregated views used by both the
// controller (ClusterView status) and the HTTP API. Build and the Convert functions are pure;
// Reader does the listing.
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
	// Requested is the sum of container requests of non-terminated pods on the node, from all
	// namespaces regardless of the filter.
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

// DeploymentCondition mirrors appsv1.DeploymentCondition with only the fields the UI needs.
type DeploymentCondition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// Deployment is the API representation of a Deployment.
type Deployment struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Status    string `json:"status"` // see DeploymentStatus

	Replicas          int32 `json:"replicas"` // wanted (spec.replicas)
	UpdatedReplicas   int32 `json:"updatedReplicas"`
	ReadyReplicas     int32 `json:"readyReplicas"`
	AvailableReplicas int32 `json:"availableReplicas"`

	Strategy   string                `json:"strategy,omitempty"`
	Images     []string              `json:"images"` // one per container, in spec order
	CreatedAt  time.Time             `json:"createdAt"`
	Deleting   bool                  `json:"deleting,omitempty"`
	Conditions []DeploymentCondition `json:"conditions"`
}

// DeploymentSummary counts deployments.
type DeploymentSummary struct {
	Total    int            `json:"total"`
	Statuses map[string]int `json:"statuses"` // has a key for every DeploymentStatus value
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

	Deployments DeploymentSummary `json:"deployments"`
}

// Snapshot is the full aggregated state for a filter.
type Snapshot struct {
	GeneratedAt time.Time `json:"generatedAt"`
	Summary     Summary   `json:"summary"`
	Nodes       []Node    `json:"nodes"`
	// Deployments is left out of the JSON; the HTTP API serves the list separately.
	Deployments []Deployment `json:"-"`
}
