// Package controller contains the ClusterView reconciler.
package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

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

	cvv1 "github.com/example/clusterview/api/v1alpha1"
	"github.com/example/clusterview/internal/cluster"
)

// Condition reasons.
const (
	ReasonAggregated  = "Aggregated"
	ReasonInvalidSpec = "InvalidSpec"
)

// ClusterViewReconciler aggregates Nodes and Pods into ClusterView status.
//
// It is level-triggered: every reconcile recomputes the full summary from the informer cache,
// so it doesn't matter which Node/Pod event (or how many coalesced events) triggered it.
type ClusterViewReconciler struct {
	client.Client
	// Now is injectable for tests.
	Now func() time.Time
}

// Least-privilege RBAC. These markers generate deploy/rbac/role.yaml; the HTTP API's extra
// needs (pods/log, events) are declared in internal/server.
//
// +kubebuilder:rbac:groups=clusterview.example.com,resources=clusterviews,verbs=list;watch
// +kubebuilder:rbac:groups=clusterview.example.com,resources=clusterviews/status,verbs=update
// +kubebuilder:rbac:groups="",resources=nodes,verbs=list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=list;watch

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
	desired := cv.Status.DeepCopy()
	desired.ObservedGeneration = cv.Generation

	filter, err := cluster.FilterFromSpec(cv.Spec)
	if err != nil {
		// Terminal until the spec changes (which triggers a new reconcile), so don't requeue.
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type: cvv1.ConditionReady, Status: metav1.ConditionFalse, ObservedGeneration: cv.Generation,
			Reason: ReasonInvalidSpec, Message: err.Error(),
		})
		if _, err := r.writeStatus(ctx, &cv, desired, now, interval); apierrors.IsConflict(err) {
			return reconcile.Result{RequeueAfter: time.Second}, nil
		} else if err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{}, nil
	}

	snap, err := (&cluster.Reader{Client: r.Client, Now: r.Now}).Snapshot(ctx, filter)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("building snapshot: %w", err) // retried with backoff
	}
	applySnapshot(desired, snap)
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type: cvv1.ConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: cv.Generation,
		Reason: ReasonAggregated, Message: fmt.Sprintf("Observing %d nodes and %d pods", snap.Summary.Nodes, snap.Summary.Pods),
	})

	wrote, err := r.writeStatus(ctx, &cv, desired, now, interval)
	if apierrors.IsConflict(err) {
		// Our cached copy was stale; retry shortly with the fresh object. Not an error.
		log.V(1).Info("status update conflict, requeueing")
		return reconcile.Result{RequeueAfter: time.Second}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	next := interval
	if !wrote && cv.Status.LastSyncTime != nil {
		next = max(cv.Status.LastSyncTime.Add(interval).Sub(now), time.Second)
	}
	log.V(1).Info("reconciled", "wroteStatus", wrote, "nodes", snap.Summary.Nodes, "pods", snap.Summary.Pods, "requeueAfter", next)
	return reconcile.Result{RequeueAfter: next}, nil
}

// writeStatus patches status if its content changed, or if the last write is older than the
// refresh interval (heartbeat). Skipping no-op writes keeps API-server load independent of pod
// churn that doesn't affect the summary.
func (r *ClusterViewReconciler) writeStatus(ctx context.Context, cv *cvv1.ClusterView, desired *cvv1.ClusterViewStatus, now time.Time, interval time.Duration) (bool, error) {
	if !statusChanged(&cv.Status, desired) && cv.Status.LastSyncTime != nil && now.Sub(cv.Status.LastSyncTime.Time) < interval {
		return false, nil
	}
	desired.LastSyncTime = &metav1.Time{Time: now}

	cv.Status = *desired
	// Update (not a merge patch) sends the complete status and carries resourceVersion, so a
	// write based on a stale cached object fails with a Conflict instead of clobbering newer
	// data. Conflicts are rare because this controller is the only status writer.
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
	st.Nodes = make([]cvv1.NodeSummary, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		st.Nodes = append(st.Nodes, cvv1.NodeSummary{Name: n.Name, Ready: n.Ready, PodCount: int32(n.PodCount)})
	}
}

func (r *ClusterViewReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// SetupWithManager wires watches. Nodes and Pods aren't owned by a ClusterView, so their events
// are mapped to the ClusterViews they can affect. Predicates drop updates that can't change the
// summary (e.g. pod restart counts, node heartbeats), which is most of the event volume.
func (r *ClusterViewReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&cvv1.ClusterView{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.allViews), builder.WithPredicates(nodeSummaryChanged)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.viewsForPod), builder.WithPredicates(podSummaryChanged)).
		Named("clusterview").
		Complete(r)
}

func (r *ClusterViewReconciler) allViews(ctx context.Context, _ client.Object) []reconcile.Request {
	return r.views(ctx, func(cvv1.ClusterView) bool { return true })
}

func (r *ClusterViewReconciler) viewsForPod(ctx context.Context, obj client.Object) []reconcile.Request {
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
