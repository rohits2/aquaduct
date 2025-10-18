// Test suite bootstrapping for AquaductTunnel controller tests.
// Mirrors the pattern used in other controller suites in this repository.
package aquaducttunnel_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
	aquaducttunnel "aquaduct.dev/aquaduct/cmd/aquaducttunnel"
)

var cfg *rest.Config
var k8sClient client.Client
var testEnv *envtest.Environment
var ctx context.Context
var cancel context.CancelFunc
var scheme = k8sruntime.NewScheme()
var certManagerTmpDir string

func TestAPIs(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AquaductTunnel Controller Suite")
}

var _ = BeforeSuite(func() {
	log.SetLogger(zap.New(zap.UseDevMode(true), zap.WriteTo(GinkgoWriter)))

	ctx, cancel = context.WithCancel(context.TODO())

	By("bootstrapping test environment")
	_, filename, _, _ := runtime.Caller(0)
	// Prepare envtest CRD paths. Include our API CRDs and cert-manager CRDs downloaded into a temp dir.
	apiCRDPath := filepath.Join(filepath.Dir(filename), "..", "..", "charts", "aquaduct", "templates", "crds")

	// Download cert-manager CRD manifest into a temp file so envtest can install it.
	var tmpDir string
	var err error
	tmpDir, err = os.MkdirTemp("", "cert-manager-crds-*")
	Expect(err).NotTo(HaveOccurred())
	// remember for cleanup
	certManagerTmpDir = tmpDir
	cmURL := "https://github.com/cert-manager/cert-manager/releases/download/v1.18.2/cert-manager.yaml"
	var resp *http.Response
	resp, err = http.Get(cmURL)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	cmFilePath := filepath.Join(tmpDir, "cert-manager.yaml")
	var outFile *os.File
	outFile, err = os.Create(cmFilePath)
	Expect(err).NotTo(HaveOccurred())
	_, err = io.Copy(outFile, resp.Body)
	Expect(err).NotTo(HaveOccurred())
	err = outFile.Close()
	Expect(err).NotTo(HaveOccurred())

	testEnv = &envtest.Environment{
		BinaryAssetsDirectory: func() string {
			if p := os.Getenv("KUBEBUILDER_ASSETS"); p != "" {
				return p
			}
			return "/home/rohit/.local/share/kubebuilder-envtest/k8s/1.29.0-linux-amd64"
		}(),
		CRDDirectoryPaths:     []string{apiCRDPath, tmpDir},
		ErrorIfCRDPathMissing: true,
	}

	By("Using binary assets directory: " + testEnv.BinaryAssetsDirectory)

	var err2 error
	cfg, err2 = testEnv.Start()
	Expect(err2).NotTo(HaveOccurred())
	Expect(cfg).NotTo(BeNil())

	err = aquaductv1alpha1.AddToScheme(scheme)
	Expect(err).NotTo(HaveOccurred())

	err = corev1.AddToScheme(scheme)
	Expect(err).NotTo(HaveOccurred())

	err = appsv1.AddToScheme(scheme)
	Expect(err).NotTo(HaveOccurred())

	// register cert-manager types used by the reconciler/tests
	err = certmanager.AddToScheme(scheme)
	Expect(err).NotTo(HaveOccurred())

	// +kubebuilder:scaffold:scheme

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient).NotTo(BeNil())

	k8sManager, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme,
		Metrics: server.Options{
			BindAddress: "127.0.0.1:0",
		},
	})
	Expect(err).ToNot(HaveOccurred())

	err = (&aquaducttunnel.AquaductTunnelReconciler{
		Client: k8sManager.GetClient(),
		Scheme: k8sManager.GetScheme(),
	}).SetupWithManager(k8sManager)
	Expect(err).ToNot(HaveOccurred())

	// ensure the cert lookup namespace exists for tests
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "aquaduct-system"}}
	_ = k8sClient.Create(ctx, ns)

	go func() {
		defer GinkgoRecover()
		err = k8sManager.Start(ctx)
		Expect(err).ToNot(HaveOccurred(), "failed to run manager")
	}()
})

var _ = AfterSuite(func() {
	By("tearing down the test environment")
	cancel()
	err := testEnv.Stop()
	Expect(err).ToNot(HaveOccurred())

	// Clean up downloaded cert-manager CRD temp directory if present.
	if certManagerTmpDir != "" {
		_ = os.RemoveAll(certManagerTmpDir)
	}
})
