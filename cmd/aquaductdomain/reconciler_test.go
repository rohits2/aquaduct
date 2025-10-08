package aquaductdomain_test

import (
	"reflect"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
)

var _ = Describe("AquaductDomain controller", func() {

	// Define utility constants for object names and testing timeouts/durations and intervals.
	const (
		AquaductDomainName      = "test-domain"
		AquaductDomainNamespace = "default"
		CronJobName             = AquaductDomainName + "-ddns-cronjob"

		timeout  = time.Second * 1
		interval = time.Millisecond * 20
	)

	BeforeEach(func() {
		// Ensure any leftover test resources are removed before starting.

		By("Creating a Cloudflare API Token Secret")
		cloudflareSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "aquaduct-secrets",
				Namespace: "aquaduct-system",
			},
			StringData: map[string]string{
				"CLOUDFLARE_API_TOKEN": "test-cloudflare-token",
				"LETSENCRYPT_EMAIL":    "test@example.com",
			},
		}
		// Delete if exists
		_ = k8sClient.Delete(ctx, cloudflareSecret)
		Eventually(func() bool {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: "aquaduct-secrets", Namespace: "aquaduct-system"}, &corev1.Secret{})
			return k8serrors.IsNotFound(err)
		}, timeout, interval).Should(BeTrue())
		Expect(k8sClient.Create(ctx, cloudflareSecret)).Should(Succeed())
	})

	AfterEach(func() {
		By("Cleaning up the Cloudflare API Token Secret")
		cloudflareSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "aquaduct-secrets",
				Namespace: AquaductDomainNamespace,
			},
		}
		// Best-effort delete then wait until it's gone to avoid 409 AlreadyExists on create.
		By("Cleaning up any leftover AquaductDomain named test-domain")
		leftover := &aquaductv1alpha1.AquaductDomain{
			ObjectMeta: metav1.ObjectMeta{
				Name:      AquaductDomainName,
				Namespace: AquaductDomainNamespace,
			},
		}
		_ = k8sClient.Delete(ctx, leftover)
		Eventually(func() bool {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, leftover)
			return k8serrors.IsNotFound(err)
		}, timeout, interval).Should(BeTrue())

		// Also clean up any AquaductBastion resources created by the tests to avoid collisions.
		bastionNames := []string{"b1", "b2", "b3", "b4", "b5"}
		for _, n := range bastionNames {
			b := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      n,
					Namespace: AquaductDomainNamespace,
				},
			}
			_ = k8sClient.Delete(ctx, b)
		}

		_ = k8sClient.Delete(ctx, cloudflareSecret)
	})

	Context("When reconciling an AquaductDomain", func() {
		It("Should successfully create a CronJob and update status", func() {
			ctx := ctx

			By("Creating a new AquaductDomain")
			// Create two AquaductBastion resources to back the domain
			b1 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b1",
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.1",
				},
			}
			Expect(k8sClient.Create(ctx, b1)).Should(Succeed())

			b2 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b2",
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.2",
				},
			}
			Expect(k8sClient.Create(ctx, b2)).Should(Succeed())

			aquaductDomain := &aquaductv1alpha1.AquaductDomain{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductDomain",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductDomainName,
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductDomainSpec{
					Domain:           "example.com",
					AquaductBastions: []string{"b1", "b2"},
				},
			}
			Expect(k8sClient.Create(ctx, aquaductDomain)).Should(Succeed())

			By("Checking if CronJob is created")
			cronJobLookupKey := types.NamespacedName{Name: CronJobName, Namespace: AquaductDomainNamespace}
			createdCronJob := &batchv1.CronJob{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify CronJob spec
			Expect(createdCronJob.Spec.Schedule).Should(Equal("0 */3 * * *"))
			Expect(createdCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image).Should(Equal("ghcr.io/rohits2/aquaduct"))
			Expect(createdCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command[2]).Should(Equal("aquaduct ddns sync example.com 192.0.2.1 192.0.2.2"))
			Expect(createdCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env[0].Name).Should(Equal("CLOUDFLARE_API_TOKEN"))
			Expect(createdCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env[0].ValueFrom.SecretKeyRef.Name).Should(Equal("aquaduct-secrets"))

			// Verify Issuer was created in aquaduct-system with expected name so TLS Certificates can be issued.
			issuerLookupKey := types.NamespacedName{Name: "cloudflare-issuer", Namespace: "aquaduct-system"}
			createdIssuer := &certmanager.Issuer{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, issuerLookupKey, createdIssuer)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Certificate exists in aquaduct-system with expected fields.
			certLookupKey := types.NamespacedName{Name: AquaductDomainName + "-tls", Namespace: "aquaduct-system"}
			createdCert := &certmanager.Certificate{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, certLookupKey, createdCert)
				return err == nil
			}, timeout, interval).Should(BeTrue())
			Expect(createdCert.Spec.SecretName).To(Equal(AquaductDomainName + "-tls-secret"))
			Expect(createdCert.Spec.DNSNames).To(ContainElement("example.com"))
			Expect(createdCert.Spec.IssuerRef.Name).To(Equal("cloudflare-issuer"))
			Expect(createdCert.Spec.IssuerRef.Kind).To(Equal("Issuer"))

			By("Checking if AquaductDomain status is updated")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				if err != nil {
					return false
				}
				return reflect.DeepEqual(aquaductDomain.Status.ResolvedIPs, []string{"192.0.2.1", "192.0.2.2"})
			}, timeout, interval).Should(BeTrue())

			// Clean up the AquaductDomain for the next test
			Expect(k8sClient.Delete(ctx, aquaductDomain)).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})

		It("Should successfully update a CronJob and status when AquaductDomain is updated", func() {
			ctx := ctx

			By("Creating an initial AquaductDomain")
			// Create an initial bastion "b1".
			b1 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b1",
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.1",
				},
			}
			Expect(k8sClient.Create(ctx, b1)).Should(Succeed())

			aquaductDomain := &aquaductv1alpha1.AquaductDomain{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductDomain",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductDomainName,
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductDomainSpec{
					Domain:           "example.com",
					AquaductBastions: []string{"b1"},
				},
			}
			Expect(k8sClient.Create(ctx, aquaductDomain)).Should(Succeed())

			By("Waiting for initial CronJob creation and status update")
			cronJobLookupKey := types.NamespacedName{Name: CronJobName, Namespace: AquaductDomainNamespace}
			createdCronJob := &batchv1.CronJob{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
				if err != nil {
					return false
				}
				return createdCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command[2] == "aquaduct ddns sync example.com 192.0.2.1"
			}, timeout, interval).Should(BeTrue())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				if err != nil {
					return false
				}
				return reflect.DeepEqual(aquaductDomain.Status.ResolvedIPs, []string{"192.0.2.1"})
			}, timeout, interval).Should(BeTrue())

			// Verify Issuer exists after initial creation as the reconciler creates it when missing.
			issuerLookupKey := types.NamespacedName{Name: "cloudflare-issuer", Namespace: "aquaduct-system"}
			createdIssuer := &certmanager.Issuer{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, issuerLookupKey, createdIssuer)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Certificate exists in aquaduct-system with expected fields.
			certLookupKey := types.NamespacedName{Name: AquaductDomainName + "-tls", Namespace: "aquaduct-system"}
			createdCert := &certmanager.Certificate{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, certLookupKey, createdCert)
				return err == nil
			}, timeout, interval).Should(BeTrue())
			Expect(createdCert.Spec.SecretName).To(Equal(AquaductDomainName + "-tls-secret"))
			Expect(createdCert.Spec.DNSNames).To(ContainElement("example.com"))
			Expect(createdCert.Spec.IssuerRef.Name).To(Equal("cloudflare-issuer"))
			Expect(createdCert.Spec.IssuerRef.Kind).To(Equal("Issuer"))

			By("Creating new bastions and updating the AquaductDomain's bastion list")
			// Create two new bastions b3 and b4
			b3 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b3",
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.3",
				},
			}
			Expect(k8sClient.Create(ctx, b3)).Should(Succeed())

			b4 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b4",
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.4",
				},
			}
			Expect(k8sClient.Create(ctx, b4)).Should(Succeed())

			aquaductDomain.Spec.AquaductBastions = []string{"b3", "b4"}
			Expect(k8sClient.Update(ctx, aquaductDomain)).Should(Succeed())

			By("Checking if CronJob is updated")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
				if err != nil {
					return false
				}
				return createdCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command[2] == "aquaduct ddns sync example.com 192.0.2.3 192.0.2.4"
			}, timeout, interval).Should(BeTrue())

			By("Checking if AquaductDomain status is updated")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				if err != nil {
					return false
				}
				return reflect.DeepEqual(aquaductDomain.Status.ResolvedIPs, []string{"192.0.2.3", "192.0.2.4"})
			}, timeout, interval).Should(BeTrue())

			// Clean up the AquaductDomain for the next test
			Expect(k8sClient.Delete(ctx, aquaductDomain)).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})

		It("Should report CronJob failures in AquaductDomain status", func() {
				ctx := ctx

				By("Creating an AquaductDomain")
				b1 := &aquaductv1alpha1.AquaductBastion{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "b1",
						Namespace: AquaductDomainNamespace,
					},
					Spec: aquaductv1alpha1.AquaductBastionSpec{
						PublicIP: "192.0.2.1",
					},
				}
				Expect(k8sClient.Create(ctx, b1)).Should(Succeed())

				aquaductDomain := &aquaductv1alpha1.AquaductDomain{
					TypeMeta: metav1.TypeMeta{
						APIVersion: "aquaduct.dev/v1alpha1",
						Kind:       "AquaductDomain",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:      AquaductDomainName,
						Namespace: AquaductDomainNamespace,
					},
					Spec: aquaductv1alpha1.AquaductDomainSpec{
						Domain:           "example.com",
						AquaductBastions: []string{"b1"},
					},
				}
				Expect(k8sClient.Create(ctx, aquaductDomain)).Should(Succeed())

				By("Waiting for CronJob to be created")
				cronJobLookupKey := types.NamespacedName{Name: CronJobName, Namespace: AquaductDomainNamespace}
				createdCronJob := &batchv1.CronJob{}
				Eventually(func() bool {
					err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
					return err == nil
				}, timeout, interval).Should(BeTrue())

				By("Creating a failed Job owned by the CronJob")
				failedJob := &batchv1.Job{
					ObjectMeta: metav1.ObjectMeta{
						Name:      CronJobName + "-1234567890",
						Namespace: AquaductDomainNamespace,
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: "batch/v1",
								Kind:       "CronJob",
								Name:       CronJobName,
								UID:        createdCronJob.UID,
							},
						},
					},
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								RestartPolicy: corev1.RestartPolicyNever,
								Containers: []corev1.Container{
									{
										Name:  "test",
										Image: "busybox",
									},
								},
							},
						},
					},
				}
				Expect(k8sClient.Create(ctx, failedJob)).Should(Succeed())

				// Fetch the created Job to update its status
				var createdJob batchv1.Job
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(failedJob), &createdJob)).Should(Succeed())

				// Update the Job status to set the failed condition
				createdJob.Status.Conditions = []batchv1.JobCondition{
					{
						Type:               batchv1.JobFailed,
						Status:             corev1.ConditionTrue,
						LastTransitionTime: metav1.Now(),
					},
				}
				Expect(k8sClient.Status().Update(ctx, &createdJob)).Should(Succeed())

				// Verify the status was updated
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(failedJob), &createdJob)).Should(Succeed())
				Expect(createdJob.Status.Conditions).Should(HaveLen(1))
				Expect(createdJob.Status.Conditions[0].Type).Should(Equal(batchv1.JobFailed))
				Expect(createdJob.Status.Conditions[0].Status).Should(Equal(corev1.ConditionTrue))

				// Trigger reconcile by updating the AquaductDomain
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(aquaductDomain), aquaductDomain)).Should(Succeed())
				if aquaductDomain.Labels == nil {
					aquaductDomain.Labels = make(map[string]string)
				}
				aquaductDomain.Labels["test-trigger"] = "1"
				Expect(k8sClient.Update(ctx, aquaductDomain)).Should(Succeed())

				By("Checking that AquaductDomain status reports the failure")
				Eventually(func() bool {
					err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
					if err != nil {
						return false
					}
					return aquaductDomain.Status.LastCronJobFailure != nil
				}, timeout, interval).Should(BeTrue())

				// Clean up
				Expect(k8sClient.Delete(ctx, aquaductDomain)).Should(Succeed())
				Eventually(func() bool {
					err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
					return k8serrors.IsNotFound(err)
				}, timeout, interval).Should(BeTrue())
			})

		It("Should successfully delete a CronJob when AquaductDomain is deleted", func() {
			By("Creating an AquaductDomain for deletion test")
			// Create bastion b5 for the delete test.
			b5 := &aquaductv1alpha1.AquaductBastion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "b5",
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductBastionSpec{
					PublicIP: "192.0.2.5",
				},
			}
			Expect(k8sClient.Create(ctx, b5)).Should(Succeed())

			aquaductDomain := &aquaductv1alpha1.AquaductDomain{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "aquaduct.dev/v1alpha1",
					Kind:       "AquaductDomain",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      AquaductDomainName,
					Namespace: AquaductDomainNamespace,
				},
				Spec: aquaductv1alpha1.AquaductDomainSpec{
					Domain:           "delete.com",
					AquaductBastions: []string{"b5"},
				},
			}
			Expect(k8sClient.Create(ctx, aquaductDomain)).Should(Succeed())

			By("Waiting for CronJob to be created")
			cronJobLookupKey := types.NamespacedName{Name: AquaductDomainName + "-ddns-cronjob", Namespace: AquaductDomainNamespace}
			createdCronJob := &batchv1.CronJob{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Ensure Issuer exists as part of reconciliation for delete flow.
			issuerLookupKey := types.NamespacedName{Name: "cloudflare-issuer", Namespace: "aquaduct-system"}
			createdIssuer := &certmanager.Issuer{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, issuerLookupKey, createdIssuer)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Certificate exists in aquaduct-system even when no tunnels exist / on delete flow.
			certLookupKey := types.NamespacedName{Name: AquaductDomainName + "-tls", Namespace: "aquaduct-system"}
			createdCert := &certmanager.Certificate{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, certLookupKey, createdCert)
				return err == nil
			}, timeout, interval).Should(BeTrue())
			// Certificate should reference the expected secret name and include the domain from the CR.
			Expect(createdCert.Spec.SecretName).To(Equal(AquaductDomainName + "-tls-secret"))
			Expect(createdCert.Spec.DNSNames).To(ContainElement(aquaductDomain.Spec.Domain))
			Expect(createdCert.Spec.IssuerRef.Name).To(Equal("cloudflare-issuer"))
			Expect(createdCert.Spec.IssuerRef.Kind).To(Equal("Issuer"))

			By("Deleting the AquaductDomain")
			Expect(k8sClient.Delete(ctx, aquaductDomain)).Should(Succeed())

			By("Checking if CronJob is deleted after AquaductDomain deletion")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})
	})
})
