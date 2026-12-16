package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The frontend rollout starts at tick rolloutStart of every rolloutEvery and takes one tick per
// replica plus one, so rolloutEvery-rolloutStart must be greater than its replica count.
const (
	rolloutEvery = 12
	rolloutStart = 8
)

// deploymentSpecs describe the seeded Deployments. Every replica gets a running pod, except
// those of stalled ones, which stay unscheduled.
var deploymentSpecs = []deployment{
	{ns: "kube-system", name: "coredns", team: "platform", replicas: 2, cpu: "100m", mem: "70Mi"},
	{ns: "kube-system", name: "metrics-server", team: "platform", replicas: 1, cpu: "100m", mem: "200Mi"},
	{ns: "shop", name: "frontend", team: "storefront", replicas: 3, cpu: "250m", mem: "256Mi"},
	{ns: "shop", name: "checkout", team: "storefront", replicas: 2, cpu: "500m", mem: "512Mi"},
	{ns: "shop", name: "recommendations", team: "ml", replicas: 1, cpu: "250m", mem: "512Mi", paused: true},
	{ns: "shop", name: "gpu-inference", team: "ml", replicas: 1, cpu: "4", mem: "16Gi", stalled: true},
	{ns: "shop", name: "promo-banner", team: "storefront", replicas: 0, cpu: "50m", mem: "64Mi"},
}

type deployment struct {
	ns, name, team  string
	replicas        int32
	cpu, mem        string
	paused, stalled bool

	obj   *appsv1.Deployment
	pods  []*corev1.Pod // oldest first
	minor int           // minor version of the image
}

// templateHash stands in for the pod-template-hash the deployment controller would compute: it
// is stable for an image and different for another one.
func (d *deployment) templateHash() string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(image(d.name, d.minor)))
	return utilrand.SafeEncodeString(fmt.Sprint(h.Sum32()))
}

func (d *deployment) replicaSet() string { return d.name + "-" + d.templateHash() }

// newPod returns a pod as the deployment's current ReplicaSet would create it. The ReplicaSet
// object itself doesn't exist.
func (d *deployment) newPod(node string) *corev1.Pod {
	rs := d.replicaSet()
	p := newPod(d.ns, rs+"-"+utilrand.String(5), d.name, image(d.name, d.minor), node, d.cpu, d.mem)
	p.Labels = map[string]string{"app": d.name, appsv1.DefaultDeploymentUniqueLabelKey: d.templateHash()}
	isController := true
	p.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: appsv1.SchemeGroupVersion.String(), Kind: "ReplicaSet", Name: rs, UID: uuid.NewUUID(), Controller: &isController,
	}}
	return p
}

func (s *seeder) seedDeployments(ctx context.Context) error {
	s.deps = make(map[string]*deployment, len(deploymentSpecs))
	for _, d := range deploymentSpecs {
		d.obj = &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: d.ns, Name: d.name, Labels: map[string]string{"app": d.name, "team": d.team}},
			Spec: appsv1.DeploymentSpec{
				Replicas: &d.replicas,
				Paused:   d.paused,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": d.name}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": d.name}},
					Spec:       newPod("", "", d.name, image(d.name, 0), "", d.cpu, d.mem).Spec,
				},
			},
		}
		if err := s.c.Create(ctx, d.obj); err != nil {
			return fmt.Errorf("creating deployment %s/%s: %w", d.ns, d.name, err)
		}
		for r := range d.replicas {
			node := workerFor(d.name, int(r))
			if d.stalled {
				node = ""
			}
			p := d.newPod(node)
			if err := s.createPod(ctx, p, corev1.PodRunning); err != nil {
				return err
			}
			d.pods = append(d.pods, p)
		}
		if err := s.syncDeployment(ctx, &d); err != nil {
			return err
		}
		s.deps[d.name] = &d
		if d.replicas == 0 {
			continue
		}
		if err := s.event(ctx, d.ns, "Deployment", d.name, "Normal", "ScalingReplicaSet",
			fmt.Sprintf("Scaled up replica set %s from 0 to %d", d.replicaSet(), d.replicas)); err != nil {
			return err
		}
	}
	return nil
}

// rolloutStep advances a rolling update (maxSurge 1, maxUnavailable 0) by one pod. Step 0
// changes the image and starts the first new pod. Each later step makes the newest pod ready,
// deletes the oldest one and starts the next, until every pod is new; steps after that do
// nothing.
func (s *seeder) rolloutStep(ctx context.Context, d *deployment, step int) error {
	if step > int(d.replicas) {
		return nil
	}
	if step == 0 {
		if err := s.c.Get(ctx, client.ObjectKeyFromObject(d.obj), d.obj); err != nil {
			return err
		}
		d.minor++
		d.obj.Spec.Template.Spec.Containers[0].Image = image(d.name, d.minor)
		if err := s.c.Update(ctx, d.obj); err != nil {
			return fmt.Errorf("updating deployment %s/%s: %w", d.ns, d.name, err)
		}
		if err := s.event(ctx, d.ns, "Deployment", d.name, "Normal", "ScalingReplicaSet",
			fmt.Sprintf("Scaled up replica set %s from 0 to 1", d.replicaSet())); err != nil {
			return err
		}
	} else {
		started := d.pods[len(d.pods)-1]
		started.Status = podStatus(d.name, corev1.PodRunning, 0)
		if err := s.c.Status().Update(ctx, started); err != nil {
			return fmt.Errorf("setting status of pod %s/%s: %w", started.Namespace, started.Name, err)
		}
		// Without a kubelet, only a zero grace period removes a scheduled pod.
		if err := s.c.Delete(ctx, d.pods[0], client.GracePeriodSeconds(0)); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("deleting pod %s/%s: %w", d.ns, d.pods[0].Name, err)
		}
		d.pods = slices.Delete(d.pods, 0, 1)
	}
	if step < int(d.replicas) {
		p := d.newPod(workerFor(d.name, step))
		if err := s.createPod(ctx, p, corev1.PodPending); err != nil {
			return err
		}
		d.pods = append(d.pods, p)
	}
	return s.syncDeployment(ctx, d)
}

// syncDeployment sets the deployment's status from its pods, as the deployment controller would.
func (s *seeder) syncDeployment(ctx context.Context, d *deployment) error {
	if err := s.c.Get(ctx, client.ObjectKeyFromObject(d.obj), d.obj); err != nil {
		return err
	}
	st := appsv1.DeploymentStatus{ObservedGeneration: d.obj.Generation, Replicas: int32(len(d.pods))}
	for _, p := range d.pods {
		if p.Labels[appsv1.DefaultDeploymentUniqueLabelKey] == d.templateHash() {
			st.UpdatedReplicas++
		}
		if cs := p.Status.ContainerStatuses; len(cs) > 0 && cs[0].Ready {
			st.ReadyReplicas++
		}
	}
	st.AvailableReplicas = st.ReadyReplicas
	st.UnavailableReplicas = max(d.replicas, st.Replicas) - st.AvailableReplicas

	available := appsv1.DeploymentCondition{
		Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue,
		Reason: "MinimumReplicasAvailable", Message: "Deployment has minimum availability.",
	}
	if st.AvailableReplicas < d.replicas {
		available.Status = corev1.ConditionFalse
		available.Reason, available.Message = "MinimumReplicasUnavailable", "Deployment does not have minimum availability."
	}
	progressing := appsv1.DeploymentCondition{
		Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue,
		Reason: "NewReplicaSetAvailable", Message: fmt.Sprintf("ReplicaSet %q has successfully progressed.", d.replicaSet()),
	}
	switch {
	case d.paused:
		progressing.Status = corev1.ConditionUnknown
		progressing.Reason, progressing.Message = "DeploymentPaused", "Deployment is paused"
	case d.stalled:
		progressing.Status = corev1.ConditionFalse
		progressing.Reason = "ProgressDeadlineExceeded"
		progressing.Message = fmt.Sprintf("ReplicaSet %q has timed out progressing.", d.replicaSet())
	case st.UpdatedReplicas < d.replicas || st.Replicas > st.UpdatedReplicas:
		progressing.Reason = "ReplicaSetUpdated"
		progressing.Message = fmt.Sprintf("ReplicaSet %q is progressing.", d.replicaSet())
	}
	now := metav1.Now()
	for _, c := range []appsv1.DeploymentCondition{available, progressing} {
		c.LastUpdateTime, c.LastTransitionTime = now, now
		for _, old := range d.obj.Status.Conditions {
			if old.Type == c.Type && old.Status == c.Status {
				c.LastTransitionTime = old.LastTransitionTime
			}
		}
		st.Conditions = append(st.Conditions, c)
	}

	d.obj.Status = st
	if err := s.c.Status().Update(ctx, d.obj); err != nil {
		return fmt.Errorf("setting status of deployment %s/%s: %w", d.ns, d.name, err)
	}
	return nil
}
