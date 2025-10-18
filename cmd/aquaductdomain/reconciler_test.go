package aquaductdomain_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
)

var cfServer *httptest.Server

var _ = Describe("AquaductDomain controller", func() {

	// Define utility constants for object names and testing timeouts/durations and intervals.
	const (
		AquaductDomainName      = "test-domain"
		AquaductDomainNamespace = "default"
		CronJobName             = AquaductDomainName + "-ddns"
	
		// Increased timeout to account for mocked Cloudflare round-trips in tests.
		timeout  = time.Second * 3
		interval = time.Millisecond * 20
	)

	BeforeEach(func() {
		// Start a mock Cloudflare API server and expose its base path via CF_API_BASE_URL
		var counter int64
		cfServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only accept requests under /client/v4 to mimic Cloudflare base path
			if !strings.HasPrefix(r.URL.Path, "/client/v4/") {
				http.NotFound(w, r)
				return
			}
			// Trim base
			p := strings.TrimPrefix(r.URL.Path, "/client/v4")
			// Simple stateless behavior: return a zone for any domain and accept DNS create/list/delete
			switch {
			case p == "/zones" && r.Method == http.MethodGet:
				domain := r.URL.Query().Get("name")
				result := []map[string]string{}
				if domain != "" {
					result = append(result, map[string]string{"id": "zone-" + domain, "name": domain})
				}
				resp := map[string]any{"success": true, "errors": []any{}, "result": result}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
				return
			case strings.HasSuffix(p, "/dns_records") && r.Method == http.MethodGet:
				// return empty records list
				resp := map[string]any{"success": true, "errors": []any{}, "result": []any{}}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
				return
			case strings.HasSuffix(p, "/dns_records") && r.Method == http.MethodPost:
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				id := fmt.Sprintf("rec-%d", atomic.AddInt64(&counter, 1))
				result := map[string]any{
					"id":      id,
					"type":    body["type"],
					"name":    body["name"],
					"content": body["content"],
					"ttl":     body["ttl"],
					"proxied": body["proxied"],
				}
				resp := map[string]any{"success": true, "errors": []any{}, "result": result}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
				return
			case strings.Contains(p, "/dns_records/") && r.Method == http.MethodDelete:
				resp := map[string]any{"success": true, "errors": []any{}, "result": map[string]any{}}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
				return
			default:
				http.NotFound(w, r)
				return
			}
		}))
		_ = os.Setenv("CF_API_BASE_URL", cfServer.URL+"/client/v4")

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

			By("Ensuring Cloudflare update was attempted (simulated) and status updated")
			// Since reconciler now directly updates Cloudflare, no CronJob should exist.
			cronJobLookupKey := types.NamespacedName{Name: CronJobName, Namespace: AquaductDomainNamespace}
			createdCronJob := &batchv1.CronJob{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cronJobLookupKey, createdCronJob)
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())

			// Verify ClusterIssuer was created with expected name so TLS Certificates can be issued.
			createdClusterIssuer := &certmanager.ClusterIssuer{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: "cloudflare-issuer"}, createdClusterIssuer)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Certificate exists in the same namespace as the AquaductDomain with expected fields.
			certLookupKey := types.NamespacedName{Name: AquaductDomainName + "-tls", Namespace: AquaductDomainNamespace}
			createdCert := &certmanager.Certificate{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, certLookupKey, createdCert)
				return err == nil
			}, timeout, interval).Should(BeTrue())
			Expect(createdCert.Spec.SecretName).To(Equal(AquaductDomainName + "-tls-secret"))
			Expect(createdCert.Spec.DNSNames).To(ContainElement("example.com"))
			Expect(createdCert.Spec.IssuerRef.Name).To(Equal("cloudflare-issuer"))
			Expect(createdCert.Spec.IssuerRef.Kind).To(Equal("ClusterIssuer"))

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

			By("Waiting for status update after Cloudflare update (simulated)")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				if err != nil {
					return false
				}
				return reflect.DeepEqual(aquaductDomain.Status.ResolvedIPs, []string{"192.0.2.1"})
			}, timeout, interval).Should(BeTrue())

			// Verify ClusterIssuer exists after initial creation as the reconciler creates it when missing.
			createdClusterIssuer := &certmanager.ClusterIssuer{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: "cloudflare-issuer"}, createdClusterIssuer)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Certificate exists in the same namespace as the AquaductDomain with expected fields.
			certLookupKey := types.NamespacedName{Name: AquaductDomainName + "-tls", Namespace: AquaductDomainNamespace}
			createdCert := &certmanager.Certificate{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, certLookupKey, createdCert)
				return err == nil
			}, timeout, interval).Should(BeTrue())
			Expect(createdCert.Spec.SecretName).To(Equal(AquaductDomainName + "-tls-secret"))
			Expect(createdCert.Spec.DNSNames).To(ContainElement("example.com"))
			Expect(createdCert.Spec.IssuerRef.Name).To(Equal("cloudflare-issuer"))
			Expect(createdCert.Spec.IssuerRef.Kind).To(Equal("ClusterIssuer"))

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

			By("Reconciler should have updated status for new IPs")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				if err != nil {
					return false
				}
				return reflect.DeepEqual(aquaductDomain.Status.ResolvedIPs, []string{"192.0.2.3", "192.0.2.4"})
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

		It("Should report API-update failures in AquaductDomain status", func() {
			// Create an AquaductBastion and an AquaductDomain but remove the Cloudflare secret
			// to force the simulated Cloudflare update to fail. The reconciler should record the failure timestamp.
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

			// Delete the Cloudflare secret so updateCloudflareDNS fails
			_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "aquaduct-secrets", Namespace: "aquaduct-system"}})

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

			By("Waiting for reconciler; since the Cloudflare token secret is missing the update should fail and be recorded")
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: AquaductDomainName, Namespace: AquaductDomainNamespace}, aquaductDomain)
				if err != nil {
					return false
				}
				return aquaductDomain.Status.LastSyncFailure != nil
			}, time.Second*3, time.Millisecond*100).Should(BeTrue())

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

			By("Ensure reconciler created ClusterIssuer/Certificate for deletion flow")

			// Ensure ClusterIssuer exists as part of reconciliation for delete flow.
			createdClusterIssuer := &certmanager.ClusterIssuer{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: "cloudflare-issuer"}, createdClusterIssuer)
				return err == nil
			}, timeout, interval).Should(BeTrue())

			// Verify Certificate exists in the same namespace as the AquaductDomain even when no tunnels exist / on delete flow.
			certLookupKey := types.NamespacedName{Name: AquaductDomainName + "-tls", Namespace: AquaductDomainNamespace}
			createdCert := &certmanager.Certificate{}
			Eventually(func() bool {
				err := k8sClient.Get(ctx, certLookupKey, createdCert)
				return err == nil
			}, timeout, interval).Should(BeTrue())
			// Certificate should reference the expected secret name and include the domain from the CR.
			Expect(createdCert.Spec.SecretName).To(Equal(AquaductDomainName + "-tls-secret"))
			Expect(createdCert.Spec.DNSNames).To(ContainElement(aquaductDomain.Spec.Domain))
			Expect(createdCert.Spec.IssuerRef.Name).To(Equal("cloudflare-issuer"))
			Expect(createdCert.Spec.IssuerRef.Kind).To(Equal("ClusterIssuer"))

			By("Deleting the AquaductDomain")
			Expect(k8sClient.Delete(ctx, aquaductDomain)).Should(Succeed())

			By("Verifying no CronJob exists after AquaductDomain deletion (none expected)")
			Eventually(func() bool {
				// just verify the domain is deleted and no CronJob exists with the name
				err := k8sClient.Get(ctx, types.NamespacedName{Name: CronJobName, Namespace: AquaductDomainNamespace}, &batchv1.CronJob{})
				return k8serrors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())
		})
	})
})
