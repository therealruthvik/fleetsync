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
	"crypto/sha256"
	"encoding/hex"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

// hashConfigData hashes a ConfigMap's Data in key-sorted order so the same
// content always hashes the same regardless of map iteration order.
func hashConfigData(data map[string]string) string {
	h := sha256.New()
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(data[k]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// driftedKeys returns the keys present in source whose value differs (or is
// missing) in applied, plus any key applied has that source doesn't —
// removals count as drift too.
func driftedKeys(source, applied map[string]string) []string {
	var keys []string
	for k, v := range source {
		if applied[k] != v {
			keys = append(keys, k)
		}
	}
	for k := range applied {
		if _, ok := source[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// syncOneCluster applies the source ConfigMap to a single target cluster and
// reports its resulting status. It never returns an error — a target
// cluster's failure is recorded in the returned ClusterStatus so it can't
// fail the reconcile for the rest of the fleet.
func (r *FleetSyncReconciler) syncOneCluster(
	ctx context.Context,
	fs *fleetsyncv1alpha1.FleetSync,
	target clusterTarget,
	sourceCM *corev1.ConfigMap,
	prev *fleetsyncv1alpha1.ClusterStatus,
) fleetsyncv1alpha1.ClusterStatus {
	logger := log.FromContext(ctx).WithValues("cluster", target.Name)
	cs := fleetsyncv1alpha1.ClusterStatus{Name: target.Name, Phase: fleetsyncv1alpha1.ClusterPhaseFailed}

	secret, err := r.clusterSecret(ctx, fs.Namespace, target.Name)
	if err != nil {
		logger.Error(err, "resolving cluster secret")
		cs.Message = err.Error()
		return cs
	}

	targetClient, err := r.ClusterClientFactory.ClientFor(ctx, secret)
	if err != nil {
		logger.Error(err, "building cluster client")
		cs.Message = err.Error()
		return cs
	}

	sourceHash := hashConfigData(sourceCM.Data)

	var existing corev1.ConfigMap
	key := client.ObjectKey{Name: sourceCM.Name, Namespace: sourceCM.Namespace}
	err = targetClient.Get(ctx, key, &existing)
	switch {
	case apierrors.IsNotFound(err):
		// First sync to this cluster: nothing to drift-check yet.
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: sourceCM.Name, Namespace: sourceCM.Namespace},
			Data:       sourceCM.Data,
		}
		if err := targetClient.Create(ctx, cm); err != nil {
			logger.Error(err, "creating config on target cluster")
			cs.Message = err.Error()
			return cs
		}
		cs.Phase = fleetsyncv1alpha1.ClusterPhaseSynced
		cs.AppliedHash = sourceHash
		now := metav1.Now()
		cs.LastSyncTime = &now
		return cs

	case err != nil:
		logger.Error(err, "reading target config")
		cs.Message = err.Error()
		return cs
	}

	drifted := driftedKeys(sourceCM.Data, existing.Data)
	if len(drifted) == 0 {
		cs.Phase = fleetsyncv1alpha1.ClusterPhaseSynced
		cs.AppliedHash = sourceHash
		if prev != nil && prev.Phase == fleetsyncv1alpha1.ClusterPhaseSynced && prev.AppliedHash == sourceHash {
			// Nothing changed since the last reconcile: keep the prior
			// LastSyncTime instead of bumping it every pass. A status write
			// on every no-op reconcile would re-trigger the watch and cause
			// Reconcile to re-queue itself immediately, starving
			// syncInterval of any real meaning.
			cs.LastSyncTime = prev.LastSyncTime
			return cs
		}
		now := metav1.Now()
		cs.LastSyncTime = &now
		return cs
	}

	cs.DriftedKeys = drifted

	if fs.Spec.DriftPolicy == fleetsyncv1alpha1.DriftPolicyReport {
		cs.Phase = fleetsyncv1alpha1.ClusterPhaseDriftDetected
		// Carry over the last known-good hash/time — we observed drift but
		// did not touch the cluster, so nothing was actually re-applied.
		if prev != nil {
			cs.AppliedHash = prev.AppliedHash
			cs.LastSyncTime = prev.LastSyncTime
		}
		return cs
	}

	existing.Data = sourceCM.Data
	if err := targetClient.Update(ctx, &existing); err != nil {
		logger.Error(err, "correcting drift on target cluster")
		cs.Phase = fleetsyncv1alpha1.ClusterPhaseFailed
		cs.Message = err.Error()
		return cs
	}
	cs.Phase = fleetsyncv1alpha1.ClusterPhaseDriftCorrected
	cs.AppliedHash = sourceHash
	now := metav1.Now()
	cs.LastSyncTime = &now
	return cs
}
