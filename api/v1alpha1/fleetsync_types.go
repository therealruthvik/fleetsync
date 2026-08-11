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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// FleetSyncFinalizer is set on every FleetSync so the controller can clean up
	// applied ConfigMaps on remote clusters before the object is removed.
	FleetSyncFinalizer = "fleetsync.dev/finalizer"
)

// DriftPolicy decides what the controller does when a target cluster's
// applied config no longer matches the source.
// +kubebuilder:validation:Enum=correct;report
type DriftPolicy string

const (
	// DriftPolicyCorrect re-applies the source config over any drifted keys.
	DriftPolicyCorrect DriftPolicy = "correct"
	// DriftPolicyReport only records drift in status; it does not touch the target.
	DriftPolicyReport DriftPolicy = "report"
)

// ClusterPhase is the per-cluster sync state reported in status.
type ClusterPhase string

const (
	ClusterPhasePending        ClusterPhase = "Pending"
	ClusterPhaseSyncing        ClusterPhase = "Syncing"
	ClusterPhaseSynced         ClusterPhase = "Synced"
	ClusterPhaseDriftDetected  ClusterPhase = "DriftDetected"
	ClusterPhaseDriftCorrected ClusterPhase = "DriftCorrected"
	ClusterPhaseFailed         ClusterPhase = "Failed"
)

// Top-level status.conditions[].type values.
const (
	ConditionTypeReady       = "Ready"
	ConditionTypeProgressing = "Progressing"
	ConditionTypeDegraded    = "Degraded"
)

// ConfigMapReference points at the ConfigMap that is the single source of
// truth pushed out to every selected cluster.
type ConfigMapReference struct {
	// Name of the source ConfigMap.
	Name string `json:"name"`

	// Namespace of the source ConfigMap. Also the namespace the ConfigMap is
	// applied into on each target cluster.
	Namespace string `json:"namespace"`
}

// ConfigSource is the payload propagated to target clusters. ConfigMapRef is
// the only source kind for now; the struct leaves room to add Secret/Helm
// sources later without an API break.
type ConfigSource struct {
	// ConfigMapRef references the source ConfigMap in the management cluster.
	ConfigMapRef ConfigMapReference `json:"configMapRef"`
}

// FleetSyncSpec defines the desired state of FleetSync.
type FleetSyncSpec struct {
	// ClusterSelector selects the kubeconfig Secrets (in the management
	// cluster, conventionally labeled with cluster identity) that identify
	// which target clusters this FleetSync applies to.
	// +kubebuilder:validation:Required
	ClusterSelector metav1.LabelSelector `json:"clusterSelector"`

	// Source is the config to propagate to every selected cluster.
	// +kubebuilder:validation:Required
	Source ConfigSource `json:"source"`

	// DriftPolicy controls whether detected drift is corrected or only
	// reported.
	// +kubebuilder:default=correct
	DriftPolicy DriftPolicy `json:"driftPolicy,omitempty"`

	// SyncInterval is how often the controller re-reconciles each target
	// cluster to check for drift, even absent a triggering event.
	// +kubebuilder:default="60s"
	SyncInterval metav1.Duration `json:"syncInterval,omitempty"`
}

// ClusterStatus is the observed sync state for one target cluster.
type ClusterStatus struct {
	// Name identifies the target cluster (the name of its kubeconfig Secret).
	Name string `json:"name"`

	// Phase is the current sync state for this cluster.
	Phase ClusterPhase `json:"phase"`

	// LastSyncTime is when the config was last successfully applied to this
	// cluster.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSync,omitempty"`

	// AppliedHash is the hash of the source config last successfully applied,
	// used to detect drift on subsequent reconciles without re-reading the
	// full object every time.
	// +optional
	AppliedHash string `json:"appliedHash,omitempty"`

	// DriftedKeys lists the config keys that were found to differ from the
	// source on the most recent reconcile.
	// +optional
	DriftedKeys []string `json:"driftedKeys,omitempty"`

	// Message carries human-readable detail, typically an error, for this
	// cluster's phase.
	// +optional
	Message string `json:"message,omitempty"`
}

// FleetSyncStatus defines the observed state of FleetSync.
type FleetSyncStatus struct {
	// ObservedGeneration is the .metadata.generation last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions holds the aggregate Ready/Progressing/Degraded state of the
	// whole fleet.
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// Clusters holds per-cluster status, one entry per cluster matched by
	// ClusterSelector.
	// +optional
	Clusters []ClusterStatus `json:"clusters,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Policy",type=string,JSONPath=`.spec.driftPolicy`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// FleetSync is the Schema for the fleetsyncs API.
type FleetSync struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FleetSyncSpec   `json:"spec,omitempty"`
	Status FleetSyncStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// FleetSyncList contains a list of FleetSync.
type FleetSyncList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FleetSync `json:"items"`
}

func init() {
	SchemeBuilder.Register(&FleetSync{}, &FleetSyncList{})
}
