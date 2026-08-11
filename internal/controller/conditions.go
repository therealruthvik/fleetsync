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
	"fmt"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

func setReadyCondition(fs *fleetsyncv1alpha1.FleetSync, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type:               fleetsyncv1alpha1.ConditionTypeReady,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: fs.Generation,
	})
}

// setAggregateConditions rolls per-cluster phases up into the fleet-wide
// Ready/Progressing/Degraded conditions reviewers check first:
//   - Degraded: at least one cluster failed.
//   - Progressing: at least one cluster hasn't reached a terminal phase yet.
//   - Ready: every cluster is Synced or DriftCorrected.
func setAggregateConditions(fs *fleetsyncv1alpha1.FleetSync, clusters []fleetsyncv1alpha1.ClusterStatus) {
	var failed, pending, healthy, driftDetected int
	for _, c := range clusters {
		switch c.Phase {
		case fleetsyncv1alpha1.ClusterPhaseFailed:
			failed++
		case fleetsyncv1alpha1.ClusterPhaseSynced, fleetsyncv1alpha1.ClusterPhaseDriftCorrected:
			healthy++
		case fleetsyncv1alpha1.ClusterPhaseDriftDetected:
			driftDetected++
		default:
			pending++
		}
	}

	degradedStatus := metav1.ConditionFalse
	degradedReason := "AllClustersHealthy"
	if failed > 0 {
		degradedStatus = metav1.ConditionTrue
		degradedReason = "ClusterSyncFailed"
	}
	apimeta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type:               fleetsyncv1alpha1.ConditionTypeDegraded,
		Status:             degradedStatus,
		Reason:             degradedReason,
		Message:            fmt.Sprintf("%d/%d clusters failed", failed, len(clusters)),
		ObservedGeneration: fs.Generation,
	})

	progressingStatus := metav1.ConditionFalse
	progressingReason := "FleetSettled"
	if pending > 0 {
		progressingStatus = metav1.ConditionTrue
		progressingReason = "ClustersSyncing"
	}
	apimeta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type:               fleetsyncv1alpha1.ConditionTypeProgressing,
		Status:             progressingStatus,
		Reason:             progressingReason,
		Message:            fmt.Sprintf("%d/%d clusters still syncing", pending, len(clusters)),
		ObservedGeneration: fs.Generation,
	})

	readyStatus := metav1.ConditionFalse
	readyReason := "ClustersNotReady"
	switch {
	case len(clusters) == 0:
		readyReason = "NoClustersMatched"
	case failed == 0 && pending == 0:
		readyStatus = metav1.ConditionTrue
		readyReason = "AllClustersSynced"
	}
	msg := fmt.Sprintf("%d synced, %d drifted, %d pending, %d failed", healthy, driftDetected, pending, failed)
	setReadyCondition(fs, readyStatus, readyReason, msg)
}
