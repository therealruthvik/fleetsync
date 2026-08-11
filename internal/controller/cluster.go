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
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

// defaultSyncInterval applies when spec.syncInterval is unset or malformed;
// the CRD default should normally cover this, but Reconcile stays correct
// even for objects written before the default existed.
const defaultSyncInterval = 60 * time.Second

// kubeconfigSecretKey is the Secret data key holding a target cluster's
// kubeconfig, matching the convention used by cluster-api and Argo CD.
const kubeconfigSecretKey = "kubeconfig"

// clusterTarget is one cluster resolved from spec.clusterSelector.
type clusterTarget struct {
	// Name identifies the cluster in status.clusters; it's the kubeconfig
	// Secret's name.
	Name string
}

// ClusterClientFactory builds a controller-runtime client for a target
// cluster given the Secret that holds its kubeconfig. It's an interface so
// tests can substitute a fake client instead of dialing a real API server.
type ClusterClientFactory interface {
	ClientFor(ctx context.Context, secret *corev1.Secret) (client.Client, error)
}

// SecretClusterClientFactory builds real clients from `kubeconfig`-keyed
// Secrets, the way cluster-api and Argo CD register remote clusters.
type SecretClusterClientFactory struct {
	// scheme is reused for every target cluster client; target clusters are
	// expected to be plain workload clusters (no FleetSync CRD installed).
	mgmtClient client.Client
}

func NewSecretClusterClientFactory(mgmtClient client.Client) *SecretClusterClientFactory {
	return &SecretClusterClientFactory{mgmtClient: mgmtClient}
}

func (f *SecretClusterClientFactory) ClientFor(_ context.Context, secret *corev1.Secret) (client.Client, error) {
	kubeconfig, ok := secret.Data[kubeconfigSecretKey]
	if !ok {
		return nil, fmt.Errorf("secret %s/%s has no %q key", secret.Namespace, secret.Name, kubeconfigSecretKey)
	}
	restCfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("parsing kubeconfig from secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}
	c, err := client.New(restCfg, client.Options{})
	if err != nil {
		return nil, fmt.Errorf("building client for cluster %s: %w", secret.Name, err)
	}
	return c, nil
}

// resolveTargetClusters lists the kubeconfig Secrets in the FleetSync's
// namespace matching spec.clusterSelector — one Secret per fleet member.
func (r *FleetSyncReconciler) resolveTargetClusters(ctx context.Context, fs *fleetsyncv1alpha1.FleetSync) ([]clusterTarget, error) {
	selector, err := metav1.LabelSelectorAsSelector(&fs.Spec.ClusterSelector)
	if err != nil {
		return nil, fmt.Errorf("invalid clusterSelector: %w", err)
	}

	var secrets corev1.SecretList
	if err := r.List(ctx, &secrets, client.InNamespace(fs.Namespace), client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return nil, fmt.Errorf("listing cluster secrets: %w", err)
	}

	targets := make([]clusterTarget, 0, len(secrets.Items))
	for _, s := range secrets.Items {
		if _, ok := s.Data[kubeconfigSecretKey]; !ok {
			continue
		}
		targets = append(targets, clusterTarget{Name: s.Name})
	}
	return targets, nil
}

// clusterSecret fetches the named cluster's kubeconfig Secret; kept small so
// syncOneCluster and cleanupTargets don't duplicate the lookup.
func (r *FleetSyncReconciler) clusterSecret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	var s corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster secret %s/%s not found: %w", namespace, name, err)
		}
		return nil, err
	}
	return &s, nil
}

// cleanupTargets deletes the applied ConfigMap from every resolvable target
// cluster on FleetSync deletion. Per-cluster failures are collected and
// returned together rather than aborting after the first, so a single
// unreachable cluster doesn't leave the rest of the fleet dirty.
func (r *FleetSyncReconciler) cleanupTargets(ctx context.Context, fs *fleetsyncv1alpha1.FleetSync) error {
	targets, err := r.resolveTargetClusters(ctx, fs)
	if err != nil {
		return err
	}

	var errs []error
	for _, target := range targets {
		secret, err := r.clusterSecret(ctx, fs.Namespace, target.Name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		targetClient, err := r.ClusterClientFactory.ClientFor(ctx, secret)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cm := &corev1.ConfigMap{}
		cm.Name = fs.Spec.Source.ConfigMapRef.Name
		cm.Namespace = fs.Spec.Source.ConfigMapRef.Namespace
		if err := targetClient.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("cluster %s: %w", target.Name, err))
		}
	}
	return joinErrors(errs)
}

func joinErrors(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	msg := fmt.Sprintf("%d cluster(s) failed", len(errs))
	for _, e := range errs {
		msg += "; " + e.Error()
	}
	return fmt.Errorf("%s", msg)
}
