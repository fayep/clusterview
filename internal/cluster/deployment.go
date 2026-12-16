package cluster

import (
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Deployment status values, as returned by DeploymentStatus.
const (
	DeploymentAvailable    = "Available"
	DeploymentProgressing  = "Progressing"
	DeploymentDegraded     = "Degraded"
	DeploymentStalled      = "Stalled"
	DeploymentPaused       = "Paused"
	DeploymentScaledToZero = "ScaledToZero"
)

// allDeploymentStatuses lists deployment statuses in display order.
var allDeploymentStatuses = []string{
	DeploymentAvailable, DeploymentProgressing, DeploymentDegraded,
	DeploymentStalled, DeploymentPaused, DeploymentScaledToZero,
}

// reasonNewReplicaSetAvailable is the Progressing condition's reason once a rollout has
// completed. The deployment controller keeps it until the next rollout, even if replicas later
// become unavailable.
const reasonNewReplicaSetAvailable = "NewReplicaSetAvailable"

// reasonReplicaSetCreateError is the Progressing condition's reason when the new ReplicaSet
// can't be created, e.g. because an admission webhook rejects it.
const reasonReplicaSetCreateError = "ReplicaSetCreateError"

// MatchesDeployment reports whether the deployment passes both the namespace filter and the
// deployment selector. The node selector doesn't apply to deployments.
func (f Filter) MatchesDeployment(d *appsv1.Deployment) bool {
	return f.MatchesNamespace(d.Namespace) &&
		(f.DeploymentSelector == nil || f.DeploymentSelector.Matches(labels.Set(d.Labels)))
}

// DeploymentStatus summarizes a deployment's rollout and availability. The first match wins:
//
//   - Stalled: the new ReplicaSet can't be created. The deployment controller reports this
//     without updating observedGeneration.
//   - Progressing: the deployment controller hasn't observed the current spec yet.
//   - ScaledToZero: no replicas are wanted or counted (Progressing while some are counted).
//   - Paused: the rollout is paused and enough replicas are available (Degraded if not).
//   - Stalled: the Progressing condition is False (e.g. ProgressDeadlineExceeded).
//   - Degraded: the rollout had completed, but replacement or additional pods can't be created
//     (e.g. a quota).
//   - Progressing: replicas are still being updated, or old ones removed.
//   - Available: all wanted replicas are updated and available.
//   - Progressing: the rollout's replicas exist but haven't all become available yet.
//   - Degraded: fewer replicas are available than wanted, and the rollout had completed or the
//     deployment has no Progressing condition (no progress deadline). This includes new
//     replicas starting after a scale-up.
//
// Replica counts come from the deployment's status, which leaves out terminating pods.
func DeploymentStatus(d *appsv1.Deployment) string {
	want, st := desiredReplicas(d), &d.Status
	progressing := deploymentCondition(d, appsv1.DeploymentProgressing)
	failing := progressing != nil && progressing.Status == corev1.ConditionFalse
	rolledOut := progressing != nil && progressing.Reason == reasonNewReplicaSetAvailable
	createFailure := deploymentCondition(d, appsv1.DeploymentReplicaFailure)
	switch {
	case failing && progressing.Reason == reasonReplicaSetCreateError:
		return DeploymentStalled
	case st.ObservedGeneration < d.Generation:
		return DeploymentProgressing
	case want == 0 && st.Replicas == 0:
		return DeploymentScaledToZero
	case want == 0:
		return DeploymentProgressing
	case d.Spec.Paused && st.AvailableReplicas >= want:
		return DeploymentPaused
	case d.Spec.Paused:
		return DeploymentDegraded
	case failing:
		return DeploymentStalled
	case rolledOut && st.AvailableReplicas < want && createFailure != nil && createFailure.Status == corev1.ConditionTrue:
		return DeploymentDegraded
	case st.UpdatedReplicas < want || st.Replicas > st.UpdatedReplicas:
		return DeploymentProgressing
	case st.AvailableReplicas >= want:
		return DeploymentAvailable
	case progressing != nil && !rolledOut:
		return DeploymentProgressing
	default:
		return DeploymentDegraded
	}
}

// IsUnhealthyDeploymentStatus reports whether a DeploymentStatus value needs attention.
func IsUnhealthyDeploymentStatus(status string) bool {
	return status == DeploymentDegraded || status == DeploymentStalled
}

// desiredReplicas returns spec.replicas, which defaults to 1 when unset.
func desiredReplicas(d *appsv1.Deployment) int32 {
	if d.Spec.Replicas == nil {
		return 1
	}
	return *d.Spec.Replicas
}

func deploymentCondition(d *appsv1.Deployment, t appsv1.DeploymentConditionType) *appsv1.DeploymentCondition {
	for i := range d.Status.Conditions {
		if d.Status.Conditions[i].Type == t {
			return &d.Status.Conditions[i]
		}
	}
	return nil
}

// BuildDeployments converts the deployments that pass the filter, sorted by namespace and name,
// and counts them by status. Like Build, it never modifies its input.
func BuildDeployments(deps []appsv1.Deployment, f Filter) ([]Deployment, DeploymentSummary) {
	out := make([]Deployment, 0, len(deps))
	sum := DeploymentSummary{Statuses: make(map[string]int, len(allDeploymentStatuses))}
	for _, s := range allDeploymentStatuses {
		sum.Statuses[s] = 0
	}
	for i := range deps {
		if !f.MatchesDeployment(&deps[i]) {
			continue
		}
		d := ConvertDeployment(&deps[i])
		sum.Total++
		sum.Statuses[d.Status]++
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, sum
}

// ConvertDeployment maps an appsv1.Deployment to the API type.
func ConvertDeployment(d *appsv1.Deployment) Deployment {
	out := Deployment{
		Namespace:         d.Namespace,
		Name:              d.Name,
		Status:            DeploymentStatus(d),
		Replicas:          desiredReplicas(d),
		UpdatedReplicas:   d.Status.UpdatedReplicas,
		ReadyReplicas:     d.Status.ReadyReplicas,
		AvailableReplicas: d.Status.AvailableReplicas,
		Strategy:          string(d.Spec.Strategy.Type),
		Images:            make([]string, 0, len(d.Spec.Template.Spec.Containers)),
		CreatedAt:         d.CreationTimestamp.Time,
		Deleting:          d.DeletionTimestamp != nil,
		Conditions:        make([]DeploymentCondition, 0, len(d.Status.Conditions)),
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		out.Images = append(out.Images, c.Image)
	}
	for _, c := range d.Status.Conditions {
		out.Conditions = append(out.Conditions, DeploymentCondition{
			Type:               string(c.Type),
			Status:             string(c.Status),
			Reason:             c.Reason,
			Message:            c.Message,
			LastTransitionTime: c.LastTransitionTime.Time,
		})
	}
	return out
}

// PodDeploymentIndex is the cache field index on the name of the Deployment that manages a Pod;
// list with client.InNamespace as well. It must be registered with the manager's field indexer
// (see IndexPodDeployment) before the cache starts.
const PodDeploymentIndex = "clusterview.deployment"

// IndexPodDeployment extracts the deployment name for the PodDeploymentIndex.
//
// The name comes from the pod's controlling ReplicaSet, which the deployment controller names
// <deployment>-<pod-template-hash>. Pods of ReplicaSets not named that way are not indexed
// under their deployment; this includes deployments whose name is so long (over about 240
// characters) that the controller shortens it.
// That the Deployment exists is not checked.
func IndexPodDeployment(obj client.Object) []string {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return nil
	}
	hash := p.Labels[appsv1.DefaultDeploymentUniqueLabelKey]
	owner := metav1.GetControllerOfNoCopy(p)
	if hash == "" || owner == nil || owner.Kind != "ReplicaSet" || !strings.HasPrefix(owner.APIVersion, appsv1.GroupName+"/") {
		return nil
	}
	name, ok := strings.CutSuffix(owner.Name, "-"+hash)
	if !ok || name == "" {
		return nil
	}
	return []string{name}
}
