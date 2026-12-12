package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// DefaultRefreshInterval is used when spec.refreshInterval is unset.
	DefaultRefreshInterval = 30 * time.Second
	// MinRefreshInterval is the lower bound enforced by the controller (and by CEL validation).
	MinRefreshInterval = 5 * time.Second

	// ConditionReady reports whether the last aggregation succeeded.
	ConditionReady = "Ready"

	// MaxStatusNodes is the most entries status.nodes holds (Kubernetes' tested node limit).
	// Larger clusters list the first MaxStatusNodes by name and report the rest in
	// status.nodesOmitted. Keep in sync with the MaxItems marker on Nodes.
	MaxStatusNodes = 5000
)

// ClusterViewSpec configures what the operator observes.
// +kubebuilder:validation:XValidation:rule="!has(self.refreshInterval) || duration(self.refreshInterval) >= duration('5s')",message="refreshInterval must be at least 5s"
type ClusterViewSpec struct {
	// Namespaces restricts pod aggregation to these namespaces. Empty means all namespaces.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	Namespaces []string `json:"namespaces,omitempty"`

	// NodeSelector restricts which nodes (and therefore which scheduled pods) are counted.
	// Empty or nil selects all nodes.
	// +optional
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`

	// RefreshInterval is the maximum time between status refreshes. The status is also
	// refreshed immediately whenever a relevant Node or Pod changes; this interval acts as a
	// periodic resync and heartbeat for status.lastSyncTime. Minimum 5s.
	// +optional
	// +kubebuilder:default="30s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$`
	RefreshInterval *metav1.Duration `json:"refreshInterval,omitempty"`
}

// RefreshIntervalOrDefault returns the effective refresh interval, clamped to the minimum.
func (s ClusterViewSpec) RefreshIntervalOrDefault() time.Duration {
	if s.RefreshInterval == nil || s.RefreshInterval.Duration <= 0 {
		return DefaultRefreshInterval
	}
	return max(s.RefreshInterval.Duration, MinRefreshInterval)
}

// PodPhaseCounts counts pods by phase.
type PodPhaseCounts struct {
	Pending   int32 `json:"pending"`
	Running   int32 `json:"running"`
	Succeeded int32 `json:"succeeded"`
	Failed    int32 `json:"failed"`
	Unknown   int32 `json:"unknown"`
}

// NodeSummary is the per-node part of the aggregated status.
type NodeSummary struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
	// +optional
	PodCount int32 `json:"podCount"`
}

// ClusterViewStatus is the aggregated cluster summary written by the controller.
type ClusterViewStatus struct {
	// ObservedGeneration is the spec generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// LastSyncTime is when the status was last written.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// +optional
	NodeCount int32 `json:"nodeCount"`
	// +optional
	ReadyNodes int32 `json:"readyNodes"`
	// +optional
	NotReadyNodes int32 `json:"notReadyNodes"`

	// PodCount counts pods in the selected namespaces that are scheduled on a selected node,
	// plus unscheduled pods (which have no node to filter on).
	// +optional
	PodCount int32 `json:"podCount"`

	// UnscheduledPods counts selected pods without spec.nodeName.
	// +optional
	UnscheduledPods int32 `json:"unscheduledPods"`

	// +optional
	PodPhases PodPhaseCounts `json:"podPhases"`

	// Nodes lists the selected nodes with their readiness and pod count, sorted by name. At most
	// MaxStatusNodes are listed; see NodesOmitted.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=5000
	Nodes []NodeSummary `json:"nodes,omitempty"`

	// NodesOmitted counts selected nodes not listed in Nodes because of the MaxStatusNodes
	// limit. They are still included in the counts above.
	// +optional
	NodesOmitted int32 `json:"nodesOmitted,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ClusterView is a cluster-scoped request to aggregate Node and Pod state into status.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=cv
// +kubebuilder:printcolumn:name="Nodes",type=integer,JSONPath=`.status.nodeCount`
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=`.status.readyNodes`
// +kubebuilder:printcolumn:name="Pods",type=integer,JSONPath=`.status.podCount`
// +kubebuilder:printcolumn:name="Running",type=integer,JSONPath=`.status.podPhases.running`
// +kubebuilder:printcolumn:name="Pending",type=integer,JSONPath=`.status.podPhases.pending`
// +kubebuilder:printcolumn:name="Failed",type=integer,JSONPath=`.status.podPhases.failed`
// +kubebuilder:printcolumn:name="Last Sync",type=date,JSONPath=`.status.lastSyncTime`
type ClusterView struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ClusterViewSpec   `json:"spec,omitempty"`
	Status ClusterViewStatus `json:"status,omitempty"`
}

// ClusterViewList contains a list of ClusterView.
// +kubebuilder:object:root=true
type ClusterViewList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterView `json:"items"`
}
