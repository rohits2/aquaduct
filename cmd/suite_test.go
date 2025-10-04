package cmd

import (
	"context"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	ctrl "sigs.k8s.io/controller-runtime"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
	aquaductdomain "aquaduct.dev/aquaduct/cmd/aquaductdomain"
)

var k8sManager ctrl.Manager

func TestAPIs(t *testing.T) {
	RegisterFailHandler(Fail)

	RunSpecs(t, "Controller Suite")
}

var _ = BeforeSuite(func() {
	zap.New(zap.UseDevMode(true), zap.WriteTo(GinkgoWriter))

	var err error
	// Create a new scheme
	mainScheme := k8sruntime.NewScheme()
	_ = aquaductv1alpha1.SchemeBuilder.AddToScheme(mainScheme)

	k8sManager, err = ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: mainScheme,
	})
	Expect(err).ToNot(HaveOccurred())

	// Create the aquaduct-system namespace for tests (pass pointer to satisfy client.Object)
	_ = k8sManager.GetClient().Create(context.Background(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "aquaduct-system",
		},
	})

	err = (&aquaductdomain.AquaductDomainReconciler{
		Client: k8sManager.GetClient(),
		Scheme: k8sManager.GetScheme(),
	}).SetupWithManager(k8sManager)
	Expect(err).ToNot(HaveOccurred())

	go func() {
		defer GinkgoRecover()
		err = k8sManager.Start(context.Background())
		Expect(err).ToNot(HaveOccurred(), "failed to run manager")
	}()
})

var _ = AfterSuite(func() {
	// No specific teardown needed here as envtest is handled in aquaductdomain/suite_test.go
})
