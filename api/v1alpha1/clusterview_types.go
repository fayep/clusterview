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

	// MaxStatusUnhealthyDeployments is the most deployments listed in
	// status.unhealthyDeployments. Keep in sync with the MaxItems marker on UnhealthyDeployments.
	MaxStatusUnhealthyDeployments = 100
)

// ClusterViewSpec configures what the operator observes.
// +kubebuilder:validation:XValidation:rule="!has(self.refreshInterval) || duration(self.refreshInterval) >= duration('5s')",message="refreshInterval must be at least 5s"
type ClusterViewSpec struct {
	// Namespaces restricts pod and deployment aggregation to these namespaces. Empty means all namespaces.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	Namespaces []string `json:"namespaces,omitempty"`

	// NodeSelector restricts which nodes (and therefore which scheduled pods) are counted.
	// Empty or nil selects all nodes.
	// +optional
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`

	// DeploymentSelector restricts which deployments are counted, by their labels. It applies in
	// addition to Namespaces. Empty or nil selects all deployments. It doesn't affect which
	// pods are counted, and NodeSelector doesn't affect deployments.
	// +optional
	DeploymentSelector *metav1.LabelSelector `json:"deploymentSelector,omitempty"`

	// RefreshInterval is the maximum time between status refreshes. The status is also
	// refreshed immediately whenever a relevant Node, Pod or Deployment changes; this interval acts as a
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

// DeploymentStatusCounts counts deployments by status.
type DeploymentStatusCounts struct {
	// Available: all wanted replicas are updated and available.
	Available int32 `json:"available"`
	// Progressing: a rollout, or scaling to zero, is under way.
	Progressing int32 `json:"progressing"`
	// Degraded: fewer replicas are available than wanted, outside a rollout. Includes replicas
	// starting after a scale-up.
	Degraded int32 `json:"degraded"`
	// Stalled: the rollout failed, e.g. it exceeded its progress deadline.
	Stalled int32 `json:"stalled"`
	// Paused: the rollout is paused, with enough replicas available.
	Paused int32 `json:"paused"`
	// ScaledToZero: no replicas are wanted.
	ScaledToZero int32 `json:"scaledToZero"`
}

// UnhealthyDeployment identifies a deployment that needs attention.
type UnhealthyDeployment struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Status is Degraded or Stalled.
	Status string `json:"status"`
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

	// DeploymentCount counts the selected deployments.
	// +optional
	DeploymentCount int32 `json:"deploymentCount"`

	// +optional
	DeploymentStatuses DeploymentStatusCounts `json:"deploymentStatuses"`

	// UnhealthyDeployments lists the selected deployments that are Degraded or Stalled, sorted by
	// namespace and name. At most MaxStatusUnhealthyDeployments are listed; see
	// UnhealthyDeploymentsOmitted.
	// +optional
	// +listType=map
	// +listMapKey=namespace
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=100
	UnhealthyDeployments []UnhealthyDeployment `json:"unhealthyDeployments,omitempty"`

	// UnhealthyDeploymentsOmitted counts unhealthy deployments not listed in UnhealthyDeployments
	// because of the MaxStatusUnhealthyDeployments limit.
	// +optional
	UnhealthyDeploymentsOmitted int32 `json:"unhealthyDeploymentsOmitted,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ClusterView is a cluster-scoped request to aggregate Node, Pod and Deployment state into status.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=cv
// +kubebuilder:printcolumn:name="Nodes",type=integer,JSONPath=`.status.nodeCount`
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=`.status.readyNodes`
// +kubebuilder:printcolumn:name="Pods",type=integer,JSONPath=`.status.podCount`
// +kubebuilder:printcolumn:name="Running",type=integer,JSONPath=`.status.podPhases.running`
// +kubebuilder:printcolumn:name="Pending",type=integer,JSONPath=`.status.podPhases.pending`
// +kubebuilder:printcolumn:name="Failed",type=integer,JSONPath=`.status.podPhases.failed`
// +kubebuilder:printcolumn:name="Deployments",type=integer,JSONPath=`.status.deploymentCount`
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
