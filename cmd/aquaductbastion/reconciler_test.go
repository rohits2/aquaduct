package aquaductbastion_test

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

var _ = Describe("AquaductBastion controller", func() {

	// Define utility constants for object names and testing timeouts/durations and intervals.
	const (
		AquaductBastionName      = "test-bastion"
		AquaductBastionNamespace = "aquaduct-system"
		DeploymentName           = AquaductBastionName + "-frps-host"

		timeout  = time.Second * 10
		interval = time.Millisecond * 250
	)

	Context("When reconciling an AquaductBastion", func() {
		It("Should successfully create a Deployment and update status", func() {

			By("Creating a new AquaductBastion")
			aquaductBastion := &aquaductv1alpha1.AquaductBastion{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductBastion",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductBastionName,
					Namespace: AquaductBastionNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.100",
					Token:    "test-token-123",
				},
			}
			Expect(k8sClient.Create(ctx, aquaductBastion)).Should(Succeed())

			By("Checking if Deployment is created")
			deploymentLookupKey := types.NamespacedName{Name: DeploymentName, Namespace: AquaductBastionNamespace}
			createdDeployment := &appsv1.Deployment{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deploymentLookupKey, createdDeployment)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Deployment spec
			Expect(*createdDeployment.Spec.Replicas).Should(Equal(int32(1)))
			Expect(createdDeployment.Spec.Template.Spec.HostNetwork).Should(BeTrue())
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Image).Should(Equal("ghcr.io/rohits2/aquaduct"))
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Command[0]).Should(Equal("aquaduct"))
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Command[1]).Should(Equal("host"))
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Command[2]).Should(ContainSubstring("--control-port=9092"))
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Command[3]).Should(ContainSubstring("--http-port=80"))
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Command[4]).Should(ContainSubstring("--https-port=443"))
			Expect(createdDeployment.Spec.Template.Spec.Containers[0].Command[5]).Should(ContainSubstring("--token=test-token-123"))

			By("Checking if AquaductBastion status is updated")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, aquaductBastion)
				if err != nil {
					return false
				}
				// Simplified status check for now
				return aquaductBastion.Status.DeploymentStatus != ""
			}, timeout, interval).Should(BeTrue())

			// Clean up the AquaductBastion for the next test
			Expect(k8sClient.Delete(ctx, aquaductBastion)).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, aquaductBastion)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})

		It("Should successfully update a Deployment and status when AquaductBastion is updated", func() {
			ctx := ctx

			By("Ensuring AquaductBastion does not exist before creating")
			// Attempt to delete if it exists, ignore not found errors
			bastionToDelete := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductBastionName,
					Namespace: AquaductBastionNamespace,
				},
			}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, bastionToDelete)
			if err == nil {
				Expect(k8sClient.Delete(ctx, bastionToDelete)).Should(Succeed())
				Eventually(func() bool {
					err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, bastionToDelete)
					return k8serrors.IsNotFound(err)
				}, timeout, interval).Should(BeTrue())
			} else if !k8serrors.IsNotFound(err) {
				Fail(fmt.Sprintf("Failed to get AquaductBastion for cleanup: %v", err))
			}

			By("Creating an initial AquaductBastion")
			aquaductBastion := &aquaductv1alpha1.AquaductBastion{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductBastion",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductBastionName,
					Namespace: AquaductBastionNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.100",
					Token:    "initial-token",
				},
			}
			Expect(k8sClient.Create(ctx, aquaductBastion)).Should(Succeed())

			By("Waiting for initial Deployment creation and status update")
			deploymentLookupKey := types.NamespacedName{Name: DeploymentName, Namespace: AquaductBastionNamespace}
			createdDeployment := &appsv1.Deployment{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deploymentLookupKey, createdDeployment)
				if err != nil {
					return false
				}
				return createdDeployment.Spec.Template.Spec.Containers[0].Command[5] == "--token=initial-token"
			}, timeout, interval).Should(BeTrue())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, aquaductBastion)
				if err != nil {
					return false
				}
				return aquaductBastion.Status.DeploymentStatus != ""
			}, timeout, interval).Should(BeTrue())

			By("Updating the AquaductBastion's Token")
			aquaductBastion.Spec.Token = "updated-token"
			Expect(k8sClient.Update(ctx, aquaductBastion)).Should(Succeed())

			By("Checking if Deployment is updated")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deploymentLookupKey, createdDeployment)
				if err != nil {
					return false
				}
				return createdDeployment.Spec.Template.Spec.Containers[0].Command[5] == "--token=updated-token"
			}, timeout, interval).Should(BeTrue())

			// Clean up the AquaductBastion for the next test
			Expect(k8sClient.Delete(ctx, aquaductBastion)).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, aquaductBastion)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})

		It("Should successfully delete a Deployment when AquaductBastion is deleted", func() {
			ctx := ctx

			By("Ensuring AquaductBastion does not exist before creating")
			// Attempt to delete if it exists, ignore not found errors
			bastionToDelete := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductBastionName,
					Namespace: AquaductBastionNamespace,
				},
			}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, bastionToDelete)
			if err == nil {
				Expect(k8sClient.Delete(ctx, bastionToDelete)).Should(Succeed())
				Eventually(func() bool {
					err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductBastionName, Namespace: AquaductBastionNamespace}, bastionToDelete)
					return k8serrors.IsNotFound(err)
				}, timeout, interval).Should(BeTrue())
			} else if !k8serrors.IsNotFound(err) {
				Fail(fmt.Sprintf("Failed to get AquaductBastion for cleanup: %v", err))
			}

			By("Creating an AquaductBastion for deletion test")
			aquaductBastion := &aquaductv1alpha1.AquaductBastion{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductBastion",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductBastionName,
					Namespace: AquaductBastionNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.101",
					Token:    "delete-token",
				},
			}
			Expect(k8sClient.Create(ctx, aquaductBastion)).Should(Succeed())

			By("Waiting for Deployment to be created")
			deploymentLookupKey := types.NamespacedName{Name: DeploymentName, Namespace: AquaductBastionNamespace}
			createdDeployment := &appsv1.Deployment{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deploymentLookupKey, createdDeployment)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			By("Deleting the AquaductBastion")
			Expect(k8sClient.Delete(ctx, aquaductBastion)).Should(Succeed())

			By("Checking if Deployment is deleted after AquaductBastion deletion")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, deploymentLookupKey, createdDeployment)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})
	})

})
