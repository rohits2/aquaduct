// E2E test suite for Aquaduct using kind clusters.
// This test verifies bastion probe jobs are created and fail without internet,
// and that AquaductTunnels create cert-manager Certificates.
package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
)

const (
	kindClusterName = "aquaduct-e2e"
	testNamespace   = "aquaduct-system"
)

var (
	k8sClient  client.Client
	restConfig *rest.Config
)

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Aquaduct E2E Suite")
}

var _ = BeforeSuite(func() {
	By("Setting up kind cluster")
	// Clean up any existing cluster
	executeCommandWithEnv([]string{"KIND_EXPERIMENTAL_PROVIDER=docker"}, "kind", "delete", "cluster", "--name", kindClusterName)
	// Create kind cluster
	err := executeCommandWithEnv([]string{"KIND_EXPERIMENTAL_PROVIDER=docker"}, "kind", "create", "cluster", "--name", kindClusterName)
	Expect(err).NotTo(HaveOccurred())

	// Get kubeconfig
	kubeconfigPath := filepath.Join(os.TempDir(), "kind-kubeconfig")
	err = executeCommand("kind", "export", "kubeconfig", "--name", kindClusterName, "--kubeconfig", kubeconfigPath)
	Expect(err).NotTo(HaveOccurred())

	// Set KUBECONFIG
	os.Setenv("KUBECONFIG", kubeconfigPath)

	// Load kubeconfig
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	Expect(err).NotTo(HaveOccurred())
	restConfig = config

	err = aquaductv1alpha1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = certmanager.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	k8sClient, err = client.New(restConfig, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())

	By("Installing cert-manager via kubectl")
	installCertManagerViaKubectl()

	By("Installing Aquaduct helm chart via kubectl")
	installAquaductChartViaKubectl()

	By("Waiting for controllers to be ready")
	waitForDeploymentReady("aquaduct-controller-manager", testNamespace)
})

var _ = AfterSuite(func() {
	By("Cleaning up kind cluster")
	err := executeCommandWithEnv([]string{"KIND_EXPERIMENTAL_PROVIDER=docker"}, "kind", "delete", "cluster", "--name", kindClusterName)
	if err != nil {
		fmt.Printf("Failed to delete kind cluster: %v\n", err)
	}
})

var _ = Describe("Aquaduct E2E", func() {
	Context("Bastion probe jobs", func() {
		It("should create probe CronJobs for nodes", func() {
			By("Creating AquaductBastion")
			bastion := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-bastion",
					Namespace: testNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					Token:    "test-token",
					PublicIP: "127.0.0.1", // dummy IP
				},
			}
			err := k8sClient.Create(context.TODO(), bastion)
			Expect(err).NotTo(HaveOccurred())

			By("Verifying probe CronJobs are created")
			// Get nodes
			nodeList := &corev1.NodeList{}
			err = k8sClient.List(context.TODO(), nodeList)
			Expect(err).NotTo(HaveOccurred())
			Expect(len(nodeList.Items)).To(BeNumerically(">", 0))

			// Check CronJobs exist for each node
			for _, node := range nodeList.Items {
				cronJobName := "probe-cronjob-" + node.Name
				cronJob := &batchv1.CronJob{}
				err := k8sClient.Get(context.TODO(), types.NamespacedName{
					Name:      cronJobName,
					Namespace: testNamespace,
				}, cronJob)
				Expect(err).NotTo(HaveOccurred())
				Expect(cronJob.Spec.Schedule).To(Equal("*/5 * * * *"))
			}
		})

		It("should have probe jobs that fail due to no internet access", func() {
			By("Waiting for probe jobs to run and fail")
			// Since jobs run every 5 minutes, we need to wait or trigger manually
			// For simplicity, check that jobs exist and have failed status
			// In a real scenario, we might need to wait longer or trigger the job

			// List jobs created by the CronJobs
			jobList := &batchv1.JobList{}
			err := k8sClient.List(context.TODO(), jobList, client.InNamespace(testNamespace))
			Expect(err).NotTo(HaveOccurred())

			// There should be at least one job that failed
			failedJobs := 0
			for _, job := range jobList.Items {
				if job.Status.Failed > 0 {
					failedJobs++
				}
			}
			// Since no internet, jobs should fail
			Expect(failedJobs).To(BeNumerically(">", 0))
		})
	})

	Context("AquaductTunnels and Certificates", func() {
		It("should create cert-manager Certificates for tunnels", func() {
			By("Creating AquaductTunnel")
			tunnel := &aquaductv1alpha1.AquaductTunnel{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-tunnel",
					Namespace: testNamespace,
				},
				Spec: aquaductv1alpha1.AquaductTunnelSpec{
					Src:          "http://example.com",
					Dst:          "localhost:8080",
					BastionNames: []string{"test-bastion"},
				},
			}
			err := k8sClient.Create(context.TODO(), tunnel)
			Expect(err).NotTo(HaveOccurred())

			By("Verifying Certificate is created")
			certName := "test-tunnel-tls"
			cert := &certmanager.Certificate{}
			Eventually(func() error {
				return k8sClient.Get(context.TODO(), types.NamespacedName{
					Name:      certName,
					Namespace: testNamespace,
				}, cert)
			}, 30*time.Second, 1*time.Second).Should(Succeed())
		})
	})
})

func installCertManagerViaKubectl() {
	// Use kubectl to install cert-manager
	err := executeCommand("kubectl", "apply", "-f", "https://github.com/cert-manager/cert-manager/releases/download/v1.18.2/cert-manager.yaml")
	Expect(err).NotTo(HaveOccurred())

	// Wait for cert-manager to be ready
	time.Sleep(30 * time.Second)
}

func installAquaductChartViaKubectl() {
	// Build the chart path
	chartPath, _ := filepath.Abs("./charts/aquaduct")

	// Use helm to install
	err := executeCommand("helm", "install", "aquaduct", chartPath, "--namespace", testNamespace, "--create-namespace")
	Expect(err).NotTo(HaveOccurred())
}

func waitForDeploymentReady(name, namespace string) {
	Eventually(func() bool {
		deployment := &appsv1.Deployment{}
		err := k8sClient.Get(context.TODO(), types.NamespacedName{
			Name:      name,
			Namespace: namespace,
		}, deployment)
		if err != nil {
			return false
		}
		return deployment.Status.ReadyReplicas == *deployment.Spec.Replicas
	}, 5*time.Minute, 10*time.Second).Should(BeTrue())
}

func executeCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func executeCommandWithEnv(env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}