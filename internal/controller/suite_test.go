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
	"path/filepath"
	"runtime"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	fleetsyncv1alpha1 "github.com/ruthvikg/fleetsync/api/v1alpha1"
)

// These tests exercise the reconciler against two real envtest API servers:
// one standing in for the management cluster (where FleetSync objects,
// source ConfigMaps, and kubeconfig Secrets live), and one standing in for
// a fleet member. A fakeClusterClientFactory hands the reconciler a real
// client.Client pointed at the target envtest server, so drift detection
// and correction run against an actual apiserver — the only thing that's
// faked is which cluster a Secret name resolves to.

var (
	mgmtEnv   *envtest.Environment
	targetEnv *envtest.Environment

	mgmtCfg   *rest.Config
	targetCfg *rest.Config

	k8sClient       client.Client // mgmt cluster, used by tests to set up fixtures
	targetK8sClient client.Client // target cluster, used by tests to assert/inject drift

	testFactory *fakeClusterClientFactory

	testCtx    context.Context
	testCancel context.CancelFunc
)

func TestControllers(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Controller Suite")
}

// fakeClusterClientFactory resolves a kubeconfig Secret's name to a
// pre-built client.Client (the target envtest server) or a canned error,
// so tests can simulate an unreachable cluster without needing one.
type fakeClusterClientFactory struct {
	clients map[string]client.Client
	errors  map[string]error
}

func newFakeClusterClientFactory() *fakeClusterClientFactory {
	return &fakeClusterClientFactory{
		clients: map[string]client.Client{},
		errors:  map[string]error{},
	}
}

func (f *fakeClusterClientFactory) ClientFor(_ context.Context, secret *corev1.Secret) (client.Client, error) {
	if err, ok := f.errors[secret.Name]; ok {
		return nil, err
	}
	if c, ok := f.clients[secret.Name]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("fakeClusterClientFactory: no client configured for secret %q", secret.Name)
}

func binaryAssetsDir() string {
	return filepath.Join("..", "..", "bin", "k8s", fmt.Sprintf("1.28.0-%s-%s", runtime.GOOS, runtime.GOARCH))
}

var _ = BeforeSuite(func() {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))
	testCtx, testCancel = context.WithCancel(context.Background())

	By("bootstrapping the management-cluster test environment")
	mgmtEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		BinaryAssetsDirectory: binaryAssetsDir(),
	}
	var err error
	mgmtCfg, err = mgmtEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(mgmtCfg).NotTo(BeNil())

	Expect(fleetsyncv1alpha1.AddToScheme(scheme.Scheme)).To(Succeed())

	By("bootstrapping the target-cluster test environment")
	targetEnv = &envtest.Environment{
		BinaryAssetsDirectory: binaryAssetsDir(),
	}
	targetCfg, err = targetEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(targetCfg).NotTo(BeNil())

	targetK8sClient, err = client.New(targetCfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())

	By("starting the manager")
	k8sManager, err := ctrl.NewManager(mgmtCfg, ctrl.Options{
		Scheme:  scheme.Scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	Expect(err).NotTo(HaveOccurred())

	testFactory = newFakeClusterClientFactory()

	err = (&FleetSyncReconciler{
		Client:               k8sManager.GetClient(),
		Scheme:               k8sManager.GetScheme(),
		ClusterClientFactory: testFactory,
	}).SetupWithManager(k8sManager)
	Expect(err).NotTo(HaveOccurred())

	go func() {
		defer GinkgoRecover()
		Expect(k8sManager.Start(testCtx)).To(Succeed())
	}()

	// A direct (uncached) client for test fixtures and assertions. Using
	// the manager's cache-backed client here would race Create() calls
	// against the informer's initial sync, since writes go straight to the
	// apiserver but reads come from a cache that takes a moment to warm up.
	k8sClient, err = client.New(mgmtCfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())

	Expect(k8sManager.GetCache().WaitForCacheSync(testCtx)).To(BeTrue())
})

var _ = AfterSuite(func() {
	testCancel()
	By("tearing down the target-cluster test environment")
	Expect(targetEnv.Stop()).To(Succeed())
	By("tearing down the management-cluster test environment")
	Expect(mgmtEnv.Stop()).To(Succeed())
})
