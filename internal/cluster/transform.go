package cluster

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TrimPod, TrimNode and TrimDeployment are informer cache transforms
// (cache.Options.ByObject[...].Transform). They keep only the fields that this package, the
// controller's predicates and map functions, and the Pod indexes read, so the cache holds a
// fraction of each object. Anything that starts reading another Pod, Node or Deployment field
// from the cache must add it here, or it will be empty. TestTrimPreservesEverythingRead checks
// this for every field currently read.
//
// Objects of any other type are returned unchanged.

// TrimPod returns a copy of a *corev1.Pod holding only the fields ClusterView reads.
func TrimPod(obj any) (any, error) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return obj, nil
	}
	out := &corev1.Pod{
		TypeMeta:   p.TypeMeta,
		ObjectMeta: trimMeta(&p.ObjectMeta, false),
		Spec: corev1.PodSpec{
			NodeName:       p.Spec.NodeName,
			Overhead:       p.Spec.Overhead,
			Containers:     trimContainers(p.Spec.Containers, true),
			InitContainers: trimContainers(p.Spec.InitContainers, false),
		},
		Status: corev1.PodStatus{
			Phase:  p.Status.Phase,
			Reason: p.Status.Reason,
			PodIP:  p.Status.PodIP,
		},
	}
	// IndexPodDeployment needs the controlling owner and the pod template hash.
	if c := metav1.GetControllerOfNoCopy(p); c != nil {
		out.OwnerReferences = []metav1.OwnerReference{{APIVersion: c.APIVersion, Kind: c.Kind, Name: c.Name, Controller: c.Controller}}
	}
	if hash := p.Labels[appsv1.DefaultDeploymentUniqueLabelKey]; hash != "" {
		out.Labels = map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: hash}
	}
	if len(p.Status.ContainerStatuses) > 0 {
		out.Status.ContainerStatuses = make([]corev1.ContainerStatus, len(p.Status.ContainerStatuses))
		for i, cs := range p.Status.ContainerStatuses {
			out.Status.ContainerStatuses[i] = corev1.ContainerStatus{
				Name:         cs.Name,
				Ready:        cs.Ready,
				RestartCount: cs.RestartCount,
				State:        cs.State,
			}
		}
	}
	return out, nil
}

// trimContainers keeps each container's name and resource requests, plus the image if
// withImage is set (init container images are never shown).
func trimContainers(cs []corev1.Container, withImage bool) []corev1.Container {
	if len(cs) == 0 {
		return nil
	}
	out := make([]corev1.Container, len(cs))
	for i, c := range cs {
		out[i] = corev1.Container{Name: c.Name, Resources: corev1.ResourceRequirements{Requests: c.Resources.Requests}}
		if withImage {
			out[i].Image = c.Image
		}
	}
	return out
}

// TrimNode returns a copy of a *corev1.Node holding only the fields ClusterView reads. In
// particular it drops status.images, which lists every image on the node and is often the
// largest part of a Node object.
func TrimNode(obj any) (any, error) {
	n, ok := obj.(*corev1.Node)
	if !ok {
		return obj, nil
	}
	return &corev1.Node{
		TypeMeta:   n.TypeMeta,
		ObjectMeta: trimMeta(&n.ObjectMeta, true),
		Spec: corev1.NodeSpec{
			Unschedulable: n.Spec.Unschedulable,
			Taints:        n.Spec.Taints,
		},
		Status: corev1.NodeStatus{
			Capacity:    n.Status.Capacity,
			Allocatable: n.Status.Allocatable,
			Conditions:  n.Status.Conditions,
			Addresses:   n.Status.Addresses,
			NodeInfo: corev1.NodeSystemInfo{
				KubeletVersion: n.Status.NodeInfo.KubeletVersion,
				OSImage:        n.Status.NodeInfo.OSImage,
				Architecture:   n.Status.NodeInfo.Architecture,
			},
		},
	}, nil
}

// TrimDeployment returns a copy of an *appsv1.Deployment holding only the fields ClusterView
// reads. Annotations and the pod template's env are never kept: both can hold secrets (the
// last-applied-configuration annotation repeats the whole spec).
func TrimDeployment(obj any) (any, error) {
	d, ok := obj.(*appsv1.Deployment)
	if !ok {
		return obj, nil
	}
	out := &appsv1.Deployment{
		TypeMeta:   d.TypeMeta,
		ObjectMeta: trimMeta(&d.ObjectMeta, true),
		Spec: appsv1.DeploymentSpec{
			Replicas: d.Spec.Replicas,
			Paused:   d.Spec.Paused,
			Strategy: appsv1.DeploymentStrategy{Type: d.Spec.Strategy.Type},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: d.Status.ObservedGeneration,
			Replicas:           d.Status.Replicas,
			UpdatedReplicas:    d.Status.UpdatedReplicas,
			ReadyReplicas:      d.Status.ReadyReplicas,
			AvailableReplicas:  d.Status.AvailableReplicas,
			Conditions:         d.Status.Conditions,
		},
	}
	if cs := d.Spec.Template.Spec.Containers; len(cs) > 0 {
		out.Spec.Template.Spec.Containers = make([]corev1.Container, len(cs))
		for i, c := range cs {
			out.Spec.Template.Spec.Containers[i] = corev1.Container{Name: c.Name, Image: c.Image}
		}
	}
	return out, nil
}

// trimMeta keeps identity, versioning and lifecycle metadata (which the cache and informers
// rely on), plus labels if withLabels is set. Annotations, owner references, finalizers and
// managed fields are dropped.
func trimMeta(m *metav1.ObjectMeta, withLabels bool) metav1.ObjectMeta {
	out := metav1.ObjectMeta{
		Name:                       m.Name,
		Namespace:                  m.Namespace,
		UID:                        m.UID,
		ResourceVersion:            m.ResourceVersion,
		Generation:                 m.Generation,
		CreationTimestamp:          m.CreationTimestamp,
		DeletionTimestamp:          m.DeletionTimestamp,
		DeletionGracePeriodSeconds: m.DeletionGracePeriodSeconds,
	}
	if withLabels {
		out.Labels = m.Labels
	}
	return out
}
