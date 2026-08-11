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
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

var (
	// fleetsyncClustersSynced is a gauge (1/0) per fleetsync+cluster so a
	// PromQL sum() gives "how many clusters are healthy right now" per
	// fleet, and per-cluster labels make a single stuck cluster visible.
	fleetsyncClustersSynced = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "fleetsync_clusters_synced",
		Help: "1 if the cluster's applied config matches the FleetSync source, 0 otherwise.",
	}, []string{"fleetsync", "cluster"})

	// fleetsyncDriftDetectedTotal counts every reconcile pass that found the
	// target's applied config no longer matching source, regardless of
	// driftPolicy.
	fleetsyncDriftDetectedTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "fleetsync_drift_detected_total",
		Help: "Total number of reconciles that detected config drift on a target cluster.",
	}, []string{"fleetsync", "cluster"})
)

func init() {
	metrics.Registry.MustRegister(fleetsyncClustersSynced, fleetsyncDriftDetectedTotal)
}

func recordClusterMetrics(fleetSyncName string, cs fleetsyncv1alpha1.ClusterStatus) {
	synced := 0.0
	if cs.Phase == fleetsyncv1alpha1.ClusterPhaseSynced || cs.Phase == fleetsyncv1alpha1.ClusterPhaseDriftCorrected {
		synced = 1.0
	}
	fleetsyncClustersSynced.WithLabelValues(fleetSyncName, cs.Name).Set(synced)

	if cs.Phase == fleetsyncv1alpha1.ClusterPhaseDriftDetected || cs.Phase == fleetsyncv1alpha1.ClusterPhaseDriftCorrected {
		fleetsyncDriftDetectedTotal.WithLabelValues(fleetSyncName, cs.Name).Inc()
	}
}
