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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

const ns = "default"

func newSourceConfigMap(name string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Data:       data,
	}
}

func newClusterSecret(name, selectorValue string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels:    map[string]string{"env": selectorValue},
		},
		// Content is irrelevant: fakeClusterClientFactory resolves by Secret
		// name, not by parsing this kubeconfig. It only needs to exist so
		// resolveTargetClusters treats this Secret as a cluster candidate.
		Data: map[string][]byte{"kubeconfig": []byte("fake")},
	}
}

func newFleetSync(name, selectorValue, cmName string, policy fleetsyncv1alpha1.DriftPolicy) *fleetsyncv1alpha1.FleetSync {
	return &fleetsyncv1alpha1.FleetSync{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: fleetsyncv1alpha1.FleetSyncSpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": selectorValue}},
			Source:          fleetsyncv1alpha1.ConfigSource{ConfigMapRef: fleetsyncv1alpha1.ConfigMapReference{Name: cmName, Namespace: ns}},
			DriftPolicy:     policy,
			SyncInterval:    metav1.Duration{Duration: 2 * time.Second},
		},
	}
}

func readyCondition(fs *fleetsyncv1alpha1.FleetSync) *metav1.Condition {
	for i := range fs.Status.Conditions {
		if fs.Status.Conditions[i].Type == fleetsyncv1alpha1.ConditionTypeReady {
			return &fs.Status.Conditions[i]
		}
	}
	return nil
}

func clusterStatus(fs *fleetsyncv1alpha1.FleetSync, name string) *fleetsyncv1alpha1.ClusterStatus {
	for i := range fs.Status.Clusters {
		if fs.Status.Clusters[i].Name == name {
			return &fs.Status.Clusters[i]
		}
	}
	return nil
}

var _ = Describe("FleetSync reconciliation", func() {

	It("propagates config to a healthy target and reports Ready", func() {
		cm := newSourceConfigMap("src-healthy", map[string]string{"log.level": "info"})
		Expect(k8sClient.Create(testCtx, cm)).To(Succeed())

		secret := newClusterSecret("cluster-healthy", "healthy")
		Expect(k8sClient.Create(testCtx, secret)).To(Succeed())
		testFactory.clients["cluster-healthy"] = targetK8sClient

		fs := newFleetSync("fs-healthy", "healthy", cm.Name, fleetsyncv1alpha1.DriftPolicyCorrect)
		Expect(k8sClient.Create(testCtx, fs)).To(Succeed())

		Eventually(func() *metav1.Condition {
			var got fleetsyncv1alpha1.FleetSync
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())
			return readyCondition(&got)
		}, 10*time.Second, 200*time.Millisecond).Should(And(
			Not(BeNil()),
			HaveField("Status", metav1.ConditionTrue),
		))

		var got fleetsyncv1alpha1.FleetSync
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())
		Expect(got.Finalizers).To(ContainElement(fleetsyncv1alpha1.FleetSyncFinalizer))
		cs := clusterStatus(&got, "cluster-healthy")
		Expect(cs).NotTo(BeNil())
		Expect(cs.Phase).To(Equal(fleetsyncv1alpha1.ClusterPhaseSynced))

		var appliedCM corev1.ConfigMap
		Expect(targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)).To(Succeed())
		Expect(appliedCM.Data).To(Equal(cm.Data))
	})

	It("corrects drift back to source when driftPolicy is correct", func() {
		cm := newSourceConfigMap("src-correct", map[string]string{"log.level": "info"})
		Expect(k8sClient.Create(testCtx, cm)).To(Succeed())

		secret := newClusterSecret("cluster-correct", "correct")
		Expect(k8sClient.Create(testCtx, secret)).To(Succeed())
		testFactory.clients["cluster-correct"] = targetK8sClient

		fs := newFleetSync("fs-correct", "correct", cm.Name, fleetsyncv1alpha1.DriftPolicyCorrect)
		Expect(k8sClient.Create(testCtx, fs)).To(Succeed())

		Eventually(func() error {
			var appliedCM corev1.ConfigMap
			return targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// Drift it directly, bypassing the operator.
		var appliedCM corev1.ConfigMap
		Expect(targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)).To(Succeed())
		appliedCM.Data["log.level"] = "debug"
		Expect(targetK8sClient.Update(testCtx, &appliedCM)).To(Succeed())

		Eventually(func() string {
			var got corev1.ConfigMap
			Expect(targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &got)).To(Succeed())
			return got.Data["log.level"]
		}, 10*time.Second, 200*time.Millisecond).Should(Equal("info"))
	})

	It("reports drift without touching the target when driftPolicy is report", func() {
		cm := newSourceConfigMap("src-report", map[string]string{"log.level": "info"})
		Expect(k8sClient.Create(testCtx, cm)).To(Succeed())

		secret := newClusterSecret("cluster-report", "report")
		Expect(k8sClient.Create(testCtx, secret)).To(Succeed())
		testFactory.clients["cluster-report"] = targetK8sClient

		fs := newFleetSync("fs-report", "report", cm.Name, fleetsyncv1alpha1.DriftPolicyReport)
		Expect(k8sClient.Create(testCtx, fs)).To(Succeed())

		Eventually(func() error {
			var appliedCM corev1.ConfigMap
			return targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		var appliedCM corev1.ConfigMap
		Expect(targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)).To(Succeed())
		appliedCM.Data["log.level"] = "debug"
		Expect(targetK8sClient.Update(testCtx, &appliedCM)).To(Succeed())

		Eventually(func() fleetsyncv1alpha1.ClusterPhase {
			var got fleetsyncv1alpha1.FleetSync
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())
			cs := clusterStatus(&got, "cluster-report")
			if cs == nil {
				return ""
			}
			return cs.Phase
		}, 10*time.Second, 200*time.Millisecond).Should(Equal(fleetsyncv1alpha1.ClusterPhaseDriftDetected))

		var got fleetsyncv1alpha1.FleetSync
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())
		Expect(clusterStatus(&got, "cluster-report").DriftedKeys).To(ContainElement("log.level"))

		// report policy must never write to the target: value stays drifted.
		Consistently(func() string {
			var c corev1.ConfigMap
			Expect(targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &c)).To(Succeed())
			return c.Data["log.level"]
		}, 2*time.Second, 200*time.Millisecond).Should(Equal("debug"))
	})

	It("isolates one unreachable cluster's failure from the rest of the fleet", func() {
		cm := newSourceConfigMap("src-partial", map[string]string{"log.level": "info"})
		Expect(k8sClient.Create(testCtx, cm)).To(Succeed())

		healthySecret := newClusterSecret("cluster-partial-healthy", "partial")
		Expect(k8sClient.Create(testCtx, healthySecret)).To(Succeed())
		testFactory.clients["cluster-partial-healthy"] = targetK8sClient

		brokenSecret := newClusterSecret("cluster-partial-broken", "partial")
		Expect(k8sClient.Create(testCtx, brokenSecret)).To(Succeed())
		testFactory.errors["cluster-partial-broken"] = errors.New("dial tcp: connection refused")

		fs := newFleetSync("fs-partial", "partial", cm.Name, fleetsyncv1alpha1.DriftPolicyCorrect)
		Expect(k8sClient.Create(testCtx, fs)).To(Succeed())

		Eventually(func() fleetsyncv1alpha1.ClusterPhase {
			var got fleetsyncv1alpha1.FleetSync
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())
			cs := clusterStatus(&got, "cluster-partial-broken")
			if cs == nil {
				return ""
			}
			return cs.Phase
		}, 10*time.Second, 200*time.Millisecond).Should(Equal(fleetsyncv1alpha1.ClusterPhaseFailed))

		var got fleetsyncv1alpha1.FleetSync
		Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())

		healthy := clusterStatus(&got, "cluster-partial-healthy")
		Expect(healthy).NotTo(BeNil())
		Expect(healthy.Phase).To(Equal(fleetsyncv1alpha1.ClusterPhaseSynced), "the broken cluster must not block the healthy one")

		broken := clusterStatus(&got, "cluster-partial-broken")
		Expect(broken.Message).NotTo(BeEmpty())

		degraded := metav1.ConditionFalse
		for _, c := range got.Status.Conditions {
			if c.Type == fleetsyncv1alpha1.ConditionTypeDegraded {
				degraded = c.Status
			}
		}
		Expect(degraded).To(Equal(metav1.ConditionTrue))
	})

	It("removes the applied ConfigMap and its own finalizer on delete", func() {
		cm := newSourceConfigMap("src-delete", map[string]string{"log.level": "info"})
		Expect(k8sClient.Create(testCtx, cm)).To(Succeed())

		secret := newClusterSecret("cluster-delete", "delete")
		Expect(k8sClient.Create(testCtx, secret)).To(Succeed())
		testFactory.clients["cluster-delete"] = targetK8sClient

		fs := newFleetSync("fs-delete", "delete", cm.Name, fleetsyncv1alpha1.DriftPolicyCorrect)
		Expect(k8sClient.Create(testCtx, fs)).To(Succeed())

		Eventually(func() error {
			var appliedCM corev1.ConfigMap
			return targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Expect(k8sClient.Delete(testCtx, fs)).To(Succeed())

		Eventually(func() bool {
			var got fleetsyncv1alpha1.FleetSync
			err := k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)
			return client.IgnoreNotFound(err) == nil && err != nil
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue(), "FleetSync object should be gone once its finalizer is removed")

		Eventually(func() bool {
			var appliedCM corev1.ConfigMap
			err := targetK8sClient.Get(testCtx, types.NamespacedName{Name: cm.Name, Namespace: ns}, &appliedCM)
			return client.IgnoreNotFound(err) == nil && err != nil
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue(), "applied ConfigMap should be cleaned up from the target cluster")
	})

	It("reports SourceMissing when the source ConfigMap does not exist", func() {
		secret := newClusterSecret("cluster-nosource", "nosource")
		Expect(k8sClient.Create(testCtx, secret)).To(Succeed())
		testFactory.clients["cluster-nosource"] = targetK8sClient

		fs := newFleetSync("fs-nosource", "nosource", "does-not-exist", fleetsyncv1alpha1.DriftPolicyCorrect)
		Expect(k8sClient.Create(testCtx, fs)).To(Succeed())

		Eventually(func() string {
			var got fleetsyncv1alpha1.FleetSync
			Expect(k8sClient.Get(testCtx, types.NamespacedName{Name: fs.Name, Namespace: ns}, &got)).To(Succeed())
			c := readyCondition(&got)
			if c == nil {
				return ""
			}
			return c.Reason
		}, 10*time.Second, 200*time.Millisecond).Should(Equal("SourceMissing"))
	})
})
