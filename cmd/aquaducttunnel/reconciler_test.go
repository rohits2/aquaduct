package aquaducttunnel_test

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
)

var _ = Describe("AquaductTunnel controller", func() {
	const (
		TunnelName      = "test-tunnel"
		Namespace       = "aquaduct-system"
		Timeout         = time.Second * 10
		Interval        = time.Millisecond * 250
	)

	Context("When reconciling an AquaductTunnel", func() {
		It("Should create deployments for specified bastions and update status", func() {
			By("Creating bastions b1 and b2 with tokens")
			b1 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b1",
					Namespace: "aquaduct-system",
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.11",
					Token:    "token-b1",
				},
			}
			Expect(k8sClient.Create(ctx, b1)).Should(Succeed())

			b2 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b2",
					Namespace: "aquaduct-system",
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.12",
					Token:    "token-b2",
				},
			}
			Expect(k8sClient.Create(ctx, b2)).Should(Succeed())

			By("Creating an AquaductTunnel that targets b1 and b2")
			tunnel := &aquaductv1alpha1.AquaductTunnel{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductTunnel",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      TunnelName,
					Namespace: Namespace,
				},
				Spec: aquaductv1alpha1.AquaductTunnelSpec{
					BastionNames: []string{"b1", "b2"},
					Src:          "http://localhost:8080",
					Dst:          "https://example.com",
				},
			}
			Expect(k8sClient.Create(ctx, tunnel)).Should(Succeed())

			By("Checking deployments are created for each bastion")
			deployB1 := &appsv1.Deployment{}
			deployB1Lookup := types.NamespacedName{Name: fmt.Sprintf("%s-%s", TunnelName, "b1"), Namespace: "aquaduct-system"}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deployB1Lookup, deployB1)
				return err == nil
			}, Timeout, Interval).Should(BeTrue())

			deployB2 := &appsv1.Deployment{}
			deployB2Lookup := types.NamespacedName{Name: fmt.Sprintf("%s-%s", TunnelName, "b2"), Namespace: "aquaduct-system"}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deployB2Lookup, deployB2)
				return err == nil
			}, Timeout, Interval).Should(BeTrue())

			By("Verifying container command contains token and src/dst for b1")
			Expect(deployB1.Spec.Template.Spec.Containers).NotTo(BeEmpty())
			cmd := deployB1.Spec.Template.Spec.Containers[0].Command
			Expect(cmd[0]).To(Equal("aquaduct"))
			Expect(cmd[1]).To(Equal("tunnel"))
			// token should be present
			Expect(cmd).To(ContainElement("--token=token-b1"))
			Expect(cmd).To(ContainElement("http://localhost:8080"))
			Expect(cmd).To(ContainElement("https://example.com"))

			By("Verifying container command contains token and src/dst for b2")
			Expect(deployB2.Spec.Template.Spec.Containers).NotTo(BeEmpty())
			cmd2 := deployB2.Spec.Template.Spec.Containers[0].Command
			Expect(cmd2[0]).To(Equal("aquaduct"))
			Expect(cmd2[1]).To(Equal("tunnel"))
			Expect(cmd2).To(ContainElement("--token=token-b2"))
			Expect(cmd2).To(ContainElement("http://localhost:8080"))
			Expect(cmd2).To(ContainElement("https://example.com"))

			By("Checking AquaductTunnel status is updated (DeploymentStatus & CertificateStatus)")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: TunnelName, Namespace: Namespace}, tunnel)
				if err != nil {
					return false
				}
				// DeploymentStatus should be non-empty (Ready/Progressing)
				if tunnel.Status.DeploymentStatus == "" {
					return false
				}
				// CertificateStatus should be set; reconciler sets "Missing: create AquaductDomain" when no cert exists.
				if tunnel.Status.CertificateStatus == "" {
					return false
				}
				return true
			}, Timeout, Interval).Should(BeTrue())

			By("Cleaning up the AquaductTunnel and expect deployments to be removed")
			Expect(k8sClient.Delete(ctx, tunnel)).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: TunnelName, Namespace: Namespace}, tunnel)
				return k8serrors.IsNotFound(err)
			}, Timeout, Interval).Should(BeTrue())

			Eventually(func() bool {
				err := k8sClient.Get(ctx, deployB1Lookup, deployB1)
				return k8serrors.IsNotFound(err)
			}, Timeout, Interval).Should(BeTrue())

			Eventually(func() bool {
				err := k8sClient.Get(ctx, deployB2Lookup, deployB2)
				return k8serrors.IsNotFound(err)
			}, Timeout, Interval).Should(BeTrue())
		})
	})
})