// Package controller contains the ClusterView reconciler.
package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
)

// Condition reasons.
const (
	ReasonAggregated     = "Aggregated"
	ReasonInvalidSpec    = "InvalidSpec"
	ReasonSnapshotFailed = "SnapshotFailed"
)

// ClusterViewReconciler aggregates Nodes, Pods and Deployments into ClusterView status.
//
// It is level-triggered: every reconcile recomputes the full summary from the informer cache,
// so it doesn't matter which watch event (or how many coalesced events) triggered it.
type ClusterViewReconciler struct {
	client.Client
	// Now is injectable for tests.
	Now func() time.Time
}

// These markers generate deploy/rbac/role.yaml, which grants only what they list: any new API
// access needs a marker. The HTTP API's permissions (pods/log, events) are in internal/server.
//
// +kubebuilder:rbac:groups=clusterview.example.com,resources=clusterviews,verbs=list;watch
// +kubebuilder:rbac:groups=clusterview.example.com,resources=clusterviews/status,verbs=update
// +kubebuilder:rbac:groups="",resources=nodes,verbs=list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=list;watch

// Reconcile computes the summary for one ClusterView and writes it to status when it changed
// or when the refresh interval has elapsed since the last write.
func (r *ClusterViewReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := logf.FromContext(ctx)

	var cv cvv1.ClusterView
	if err := r.Get(ctx, req.NamespacedName, &cv); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if !cv.DeletionTimestamp.IsZero() {
		return reconcile.Result{}, nil // nothing external to clean up, so no finalizer
	}

	now := r.now()
	interval := cv.Spec.RefreshIntervalOrDefault()

	filter, err := cluster.FilterFromSpec(cv.Spec)
	if err != nil {
		// The summary can't be computed for this generation, so none is reported: the counts
		// are cleared rather than left over from the previous spec. Terminal until the spec
		// changes (which triggers a new reconcile), so no requeue and no heartbeat writes.
		desired := cv.Status.DeepCopy()
		clearSummary(desired)
		desired.ObservedGeneration = cv.Generation
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type: cvv1.ConditionReady, Status: metav1.ConditionFalse, ObservedGeneration: cv.Generation,
			Reason: ReasonInvalidSpec, Message: err.Error(),
		})
		_, err := r.writeStatus(ctx, &cv, desired, now, 0)
		return conflictAsRequeue(ctx, reconcile.Result{}, err)
	}

	snap, err := (&cluster.Reader{Client: r.Client, Now: r.Now}).Snapshot(ctx, filter)
	if err != nil {
		// Report the failure in status (best effort) and return the error so the request is
		// retried with backoff. The previous summary and observedGeneration are kept: they are
		// still the last successfully computed values, and Ready=False marks them as such.
		desired := cv.Status.DeepCopy()
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type: cvv1.ConditionReady, Status: metav1.ConditionFalse, ObservedGeneration: cv.Generation,
			Reason: ReasonSnapshotFailed, Message: err.Error(),
		})
		if _, werr := r.writeStatus(ctx, &cv, desired, now, 0); werr != nil {
			log.Error(werr, "recording snapshot failure in status")
		}
		return reconcile.Result{}, fmt.Errorf("building snapshot: %w", err)
	}

	desired := cv.Status.DeepCopy()
	desired.ObservedGeneration = cv.Generation
	applySnapshot(desired, snap)
	msg := fmt.Sprintf("Observing %d nodes, %d pods and %d deployments", snap.Summary.Nodes, snap.Summary.Pods, snap.Summary.Deployments.Total)
	if desired.NodesOmitted > 0 {
		msg += fmt.Sprintf("; status.nodes lists the first %d nodes by name (%d omitted)", cvv1.MaxStatusNodes, desired.NodesOmitted)
	}
	if desired.UnhealthyDeploymentsOmitted > 0 {
		msg += fmt.Sprintf("; status.unhealthyDeployments lists the first %d by namespace and name (%d omitted)",
			cvv1.MaxStatusUnhealthyDeployments, desired.UnhealthyDeploymentsOmitted)
	}
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type: cvv1.ConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: cv.Generation,
		Reason: ReasonAggregated, Message: msg,
	})

	wrote, err := r.writeStatus(ctx, &cv, desired, now, interval)
	if err != nil {
		return conflictAsRequeue(ctx, reconcile.Result{}, err)
	}
	next := interval
	if !wrote && cv.Status.LastSyncTime != nil {
		next = max(cv.Status.LastSyncTime.Add(interval).Sub(now), time.Second)
	}
	log.V(1).Info("reconciled", "wroteStatus", wrote, "nodes", snap.Summary.Nodes, "pods", snap.Summary.Pods,
		"deployments", snap.Summary.Deployments.Total, "requeueAfter", next)
	return reconcile.Result{RequeueAfter: next}, nil
}

// conflictAsRequeue turns a status-update Conflict (the cached object was stale) into a short
// requeue instead of an error; any other err is returned as is, and a nil err returns res.
func conflictAsRequeue(ctx context.Context, res reconcile.Result, err error) (reconcile.Result, error) {
	if apierrors.IsConflict(err) {
		logf.FromContext(ctx).V(1).Info("status update conflict, requeueing")
		return reconcile.Result{RequeueAfter: time.Second}, nil
	}
	return res, err
}

// writeStatus updates status if its content changed or, when heartbeat is positive, if the last
// write is older than heartbeat; it reports whether it wrote. lastSyncTime is excluded from the
// change comparison and set on every write.
func (r *ClusterViewReconciler) writeStatus(ctx context.Context, cv *cvv1.ClusterView, desired *cvv1.ClusterViewStatus, now time.Time, heartbeat time.Duration) (bool, error) {
	due := heartbeat > 0 && (cv.Status.LastSyncTime == nil || now.Sub(cv.Status.LastSyncTime.Time) >= heartbeat)
	if !statusChanged(&cv.Status, desired) && !due {
		return false, nil
	}
	desired.LastSyncTime = &metav1.Time{Time: now}

	cv.Status = *desired
	// Update carries cv's resourceVersion: if cv is stale this returns a Conflict, which the
	// caller requeues. The full status is sent, so every required field must be set.
	if err := r.Status().Update(ctx, cv); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("updating status: %w", err)
	}
	return true, nil
}

func statusChanged(cur, desired *cvv1.ClusterViewStatus) bool {
	a, b := cur.DeepCopy(), desired.DeepCopy()
	a.LastSyncTime, b.LastSyncTime = nil, nil
	return !equality.Semantic.DeepEqual(a, b)
}

func applySnapshot(st *cvv1.ClusterViewStatus, snap cluster.Snapshot) {
	s := snap.Summary
	st.NodeCount = int32(s.Nodes)
	st.ReadyNodes = int32(s.ReadyNodes)
	st.NotReadyNodes = int32(s.NotReadyNodes)
	st.PodCount = int32(s.Pods)
	st.UnscheduledPods = int32(s.UnscheduledPods)
	st.PodPhases = cvv1.PodPhaseCounts{
		Pending:   int32(s.PodPhases[string(corev1.PodPending)]),
		Running:   int32(s.PodPhases[string(corev1.PodRunning)]),
		Succeeded: int32(s.PodPhases[string(corev1.PodSucceeded)]),
		Failed:    int32(s.PodPhases[string(corev1.PodFailed)]),
		Unknown:   int32(s.PodPhases[string(corev1.PodUnknown)]),
	}
	// snap.Nodes is sorted by name, so the first MaxStatusNodes are kept.
	listed := snap.Nodes[:min(len(snap.Nodes), cvv1.MaxStatusNodes)]
	st.Nodes = make([]cvv1.NodeSummary, 0, len(listed))
	for _, n := range listed {
		st.Nodes = append(st.Nodes, cvv1.NodeSummary{Name: n.Name, Ready: n.Ready, PodCount: int32(n.PodCount)})
	}
	st.NodesOmitted = int32(len(snap.Nodes) - len(listed))

	d := s.Deployments
	st.DeploymentCount = int32(d.Total)
	st.DeploymentStatuses = cvv1.DeploymentStatusCounts{
		Available:    int32(d.Statuses[cluster.DeploymentAvailable]),
		Progressing:  int32(d.Statuses[cluster.DeploymentProgressing]),
		Degraded:     int32(d.Statuses[cluster.DeploymentDegraded]),
		Stalled:      int32(d.Statuses[cluster.DeploymentStalled]),
		Paused:       int32(d.Statuses[cluster.DeploymentPaused]),
		ScaledToZero: int32(d.Statuses[cluster.DeploymentScaledToZero]),
	}
	// snap.Deployments is sorted by namespace and name, so the first
	// MaxStatusUnhealthyDeployments unhealthy ones are kept.
	st.UnhealthyDeployments = nil
	st.UnhealthyDeploymentsOmitted = 0
	for _, dep := range snap.Deployments {
		if !cluster.IsUnhealthyDeploymentStatus(dep.Status) {
			continue
		}
		if len(st.UnhealthyDeployments) == cvv1.MaxStatusUnhealthyDeployments {
			st.UnhealthyDeploymentsOmitted++
			continue
		}
		st.UnhealthyDeployments = append(st.UnhealthyDeployments, cvv1.UnhealthyDeployment{
			Namespace: dep.Namespace, Name: dep.Name, Status: dep.Status,
		})
	}
}

// clearSummary zeroes every aggregated field, leaving conditions, observedGeneration and
// lastSyncTime alone.
func clearSummary(st *cvv1.ClusterViewStatus) {
	st.NodeCount, st.ReadyNodes, st.NotReadyNodes = 0, 0, 0
	st.PodCount, st.UnscheduledPods = 0, 0
	st.PodPhases = cvv1.PodPhaseCounts{}
	st.Nodes = nil
	st.NodesOmitted = 0
	st.DeploymentCount = 0
	st.DeploymentStatuses = cvv1.DeploymentStatusCounts{}
	st.UnhealthyDeployments = nil
	st.UnhealthyDeploymentsOmitted = 0
}

func (r *ClusterViewReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// SetupWithManager wires watches. Node, Pod and Deployment events are mapped to the ClusterViews
// they can affect. The predicates pass only changes to what the status summary reads (pod phase
// and nodeName; node readiness and labels; cluster.DeploymentStatus and deployment labels): if
// the summary starts reading another field, the predicates must pass changes to it too.
func (r *ClusterViewReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return r.setup(mgr, r)
}

// setup wires the watches to rec, which must reconcile ClusterViews like r does (tests wrap r).
func (r *ClusterViewReconciler) setup(mgr ctrl.Manager, rec reconcile.Reconciler) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&cvv1.ClusterView{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.allViews), builder.WithPredicates(nodeSummaryChanged)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.viewsForNamespaced), builder.WithPredicates(podSummaryChanged)).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(r.viewsForNamespaced), builder.WithPredicates(deploymentSummaryChanged)).
		Named("clusterview").
		Complete(rec)
}

func (r *ClusterViewReconciler) allViews(ctx context.Context, _ client.Object) []reconcile.Request {
	return r.views(ctx, func(cvv1.ClusterView) bool { return true })
}

// viewsForNamespaced returns the views whose namespaces include obj's. Selectors are not
// evaluated, so the result includes views that don't select obj, or no longer do.
func (r *ClusterViewReconciler) viewsForNamespaced(ctx context.Context, obj client.Object) []reconcile.Request {
	ns := obj.GetNamespace()
	return r.views(ctx, func(cv cvv1.ClusterView) bool {
		return len(cv.Spec.Namespaces) == 0 || slices.Contains(cv.Spec.Namespaces, ns)
	})
}

func (r *ClusterViewReconciler) views(ctx context.Context, match func(cvv1.ClusterView) bool) []reconcile.Request {
	var list cvv1.ClusterViewList
	if err := r.List(ctx, &list); err != nil {
		// Map functions can't return errors; the periodic resync will catch up.
		logf.FromContext(ctx).Error(err, "listing ClusterViews for event mapping")
		return nil
	}
	var reqs []reconcile.Request
	for _, cv := range list.Items {
		if match(cv) {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: cv.Name}})
		}
	}
	return reqs
}

var nodeSummaryChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		o, ok1 := e.ObjectOld.(*corev1.Node)
		n, ok2 := e.ObjectNew.(*corev1.Node)
		if !ok1 || !ok2 {
			return true
		}
		return cluster.IsNodeReady(o) != cluster.IsNodeReady(n) || !equality.Semantic.DeepEqual(o.Labels, n.Labels)
	},
}

var podSummaryChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		o, ok1 := e.ObjectOld.(*corev1.Pod)
		n, ok2 := e.ObjectNew.(*corev1.Pod)
		if !ok1 || !ok2 {
			return true
		}
		return o.Status.Phase != n.Status.Phase || o.Spec.NodeName != n.Spec.NodeName
	},
}

// deploymentSummaryChanged drops updates that leave both the deployment's status value and its
// labels as they were, such as replica counts moving within one status.
var deploymentSummaryChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		o, ok1 := e.ObjectOld.(*appsv1.Deployment)
		n, ok2 := e.ObjectNew.(*appsv1.Deployment)
		if !ok1 || !ok2 {
			return true
		}
		return cluster.DeploymentStatus(o) != cluster.DeploymentStatus(n) || !equality.Semantic.DeepEqual(o.Labels, n.Labels)
	},
}
