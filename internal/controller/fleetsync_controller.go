/*
Copyright 2026 Ruthvik.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

// FleetSyncReconciler reconciles a FleetSync object.
type FleetSyncReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	// ClusterClientFactory builds a client for a target cluster from its
	// kubeconfig Secret. Overridden in tests to avoid dialing real clusters.
	ClusterClientFactory ClusterClientFactory
}

//+kubebuilder:rbac:groups=fleetsync.fleetsync.dev,resources=fleetsyncs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=fleetsync.fleetsync.dev,resources=fleetsyncs/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=fleetsync.fleetsync.dev,resources=fleetsyncs/finalizers,verbs=update
//+kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile drives one FleetSync toward its desired fleet-wide state:
// resolve target clusters, push the source ConfigMap to each, detect and
// (per policy) correct drift, and roll the per-cluster results up into
// status.conditions.
func (r *FleetSyncReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var fs fleetsyncv1alpha1.FleetSync
	if err := r.Get(ctx, req.NamespacedName, &fs); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Deletion: clean up applied config on every target cluster we can still
	// reach, then drop the finalizer. A cluster we can't reach must not
	// block removal forever, so cleanup failures are logged, not fatal.
	if !fs.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&fs, fleetsyncv1alpha1.FleetSyncFinalizer) {
			if err := r.cleanupTargets(ctx, &fs); err != nil {
				logger.Error(err, "cleanup on delete had partial failures, removing finalizer anyway")
			}
			controllerutil.RemoveFinalizer(&fs, fleetsyncv1alpha1.FleetSyncFinalizer)
			if err := r.Update(ctx, &fs); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&fs, fleetsyncv1alpha1.FleetSyncFinalizer) {
		controllerutil.AddFinalizer(&fs, fleetsyncv1alpha1.FleetSyncFinalizer)
		if err := r.Update(ctx, &fs); err != nil {
			return ctrl.Result{}, err
		}
		// Object changed; the resulting watch event re-triggers reconcile.
		return ctrl.Result{}, nil
	}

	var sourceCM corev1.ConfigMap
	if err := r.Get(ctx, types.NamespacedName{
		Name:      fs.Spec.Source.ConfigMapRef.Name,
		Namespace: fs.Spec.Source.ConfigMapRef.Namespace,
	}, &sourceCM); err != nil {
		setReadyCondition(&fs, metav1.ConditionFalse, "SourceMissing", err.Error())
		_ = r.Status().Update(ctx, &fs)
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	targets, err := r.resolveTargetClusters(ctx, &fs)
	if err != nil {
		setReadyCondition(&fs, metav1.ConditionFalse, "ClusterSelectorError", err.Error())
		_ = r.Status().Update(ctx, &fs)
		return ctrl.Result{}, err
	}

	prevByCluster := make(map[string]*fleetsyncv1alpha1.ClusterStatus, len(fs.Status.Clusters))
	for i := range fs.Status.Clusters {
		prevByCluster[fs.Status.Clusters[i].Name] = &fs.Status.Clusters[i]
	}

	// Fan out. Each cluster's failure is contained to its own ClusterStatus
	// entry — one unreachable cluster must never fail the whole reconcile.
	clusterStatuses := make([]fleetsyncv1alpha1.ClusterStatus, 0, len(targets))
	for _, target := range targets {
		cs := r.syncOneCluster(ctx, &fs, target, &sourceCM, prevByCluster[target.Name])
		clusterStatuses = append(clusterStatuses, cs)
		recordClusterMetrics(fs.Name, cs)
	}

	origStatus := fs.Status.DeepCopy()
	fs.Status.Clusters = clusterStatuses
	fs.Status.ObservedGeneration = fs.Generation
	setAggregateConditions(&fs, clusterStatuses)

	// Writing status unconditionally would bump resourceVersion on every
	// pass, which re-triggers the watch and re-queues Reconcile immediately
	// — a self-sustaining storm that starves syncInterval of any real
	// meaning. Only write when something actually changed.
	if !equality.Semantic.DeepEqual(origStatus, &fs.Status) {
		if err := r.Status().Update(ctx, &fs); err != nil {
			return ctrl.Result{}, err
		}
	}

	interval := fs.Spec.SyncInterval.Duration
	if interval <= 0 {
		interval = defaultSyncInterval
	}
	return ctrl.Result{RequeueAfter: interval}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *FleetSyncReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.ClusterClientFactory == nil {
		r.ClusterClientFactory = NewSecretClusterClientFactory(mgr.GetClient())
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&fleetsyncv1alpha1.FleetSync{}).
		Complete(r)
}
