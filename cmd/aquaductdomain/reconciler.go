// Reconciler for AquaductDomain resources.
//
// This reconciler updates Cloudflare DNS records directly (simulated in unit
// tests) instead of creating CronJobs. It still ensures cert-manager
// ClusterIssuer and Certificates exist, and updates the AquaductDomain status.
package aquaductdomain

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

	cmacme "github.com/cert-manager/cert-manager/pkg/apis/acme/v1"
	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	"github.com/cloudflare/cloudflare-go"
	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	ctrl "sigs.k8s.io/controller-runtime"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
	"aquaduct.dev/aquaduct/internal/resource"
)

const cloudflareSecretName = "aquaduct-secrets"
const issuerNamespace = "aquaduct-system"
const issuerName = "cloudflare-issuer"

// AquaductDomainReconciler reconciles an AquaductDomain object
type AquaductDomainReconciler struct {
	client.Client
	Scheme        *k8sruntime.Scheme
	EventRecorder record.EventRecorder
}

//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductdomains,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductdomains/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=cert-manager.io,resources=clusterissuers,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

func (r *AquaductDomainReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("AquaductDomain", req.NamespacedName)
	logger.Info("Reconciling AquaductDomain")
	// Ensure Issuer exists in aquaduct-system
	if issuerErr := reconcileIssuer(ctx, r, logger); issuerErr != nil {
		logger.Error(issuerErr, "failed to ensure ClusterIssuer")
		// Best-effort: attempt to record a failure timestamp on the AquaductDomain status using a status patch.
		ob := &aquaductv1alpha1.AquaductDomain{}
		if getErr := r.Get(ctx, req.NamespacedName, ob); getErr == nil {
			now := metav1.NewTime(time.Now())
			latest := ob.DeepCopy()
			original := ob.DeepCopy()
			latest.Status.LastSyncFailure = &now
			if patchErr := r.Status().Patch(ctx, latest, client.MergeFrom(original)); patchErr != nil {
				logger.Error(patchErr, "failed to patch AquaductDomain status with failure timestamp")
			} else {
				logger.Info("patched failure timestamp in AquaductDomain status due to issuer error")
			}
		} else {
			logger.Error(getErr, "failed to fetch AquaductDomain to record failure timestamp")
		}
		return reconcile.Result{}, issuerErr
	}

	observedAd := &aquaductv1alpha1.AquaductDomain{}
	if err := r.Get(ctx, req.NamespacedName, observedAd); err != nil {
		if k8serrors.IsNotFound(err) {
			logger.Info("AquaductDomain not found; might have been deleted")
			return reconcile.Result{}, nil
		}
		logger.Error(err, "failed to fetch AquaductDomain")
		return reconcile.Result{}, err
	}

	// Ensure Certificate exists for this domain
	if err := reconcileCertificate(ctx, *observedAd, r, logger); err != nil {
		return reconcile.Result{}, err
	}

	// Resolve AquaductBastion IPs (either via explicit bastion names in spec or all bastions)
	resolvedIPs, err := resolveBastionIPs(ctx, r, observedAd, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Use resource.Resource to represent the Cloudflare update operation so it is
	// idempotent and reported in logs consistently.
	lastFailure := (*metav1.Time)(nil)
	var resErr error
	_, resErr = resource.Resource(resource.Options{
		Name: "cloudflare/update/" + observedAd.Namespace + "/" + observedAd.Name,
		Log:  func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists: func() bool {
			// Exists is conceptual here; always treat the operation as present.
			return true
		},
		ShouldExist: func() bool {
			// Only perform updates for non-deleted AquaductDomain objects.
			return observedAd.GetDeletionTimestamp() == nil
		},
		IsUpToDate: func() bool {
			// We don't have a persisted representation of the last update payload
			// so always consider it out of date to allow update attempts when needed.
			return false
		},
		Create: func() error {
			lf, uerr := updateCloudflareDNS(ctx, r, observedAd.Spec.Domain, observedAd.Namespace, resolvedIPs, logger)
			if uerr != nil {
				lastFailure = lf
				return uerr
			}
			lastFailure = lf
			return nil
		},
		Update: func() error {
			lf, uerr := updateCloudflareDNS(ctx, r, observedAd.Spec.Domain, observedAd.Namespace, resolvedIPs, logger)
			if uerr != nil {
				lastFailure = lf
				return uerr
			}
			lastFailure = lf
			return nil
		},
		Delete: func() error {
			// No delete action needed for Cloudflare records here.
			return nil
		},
	})
	if resErr != nil {
		logger.Error(resErr, "failed to update Cloudflare DNS via resource wrapper")
		// Record failure timestamp into status so tests and users can observe the error using a status patch.
		nnErr := types.NamespacedName{Name: observedAd.Name, Namespace: observedAd.Namespace}
		latest := &aquaductv1alpha1.AquaductDomain{}
		if getErr := r.Get(ctx, nnErr, latest); getErr == nil {
			original := latest.DeepCopy()
			latest.Status.LastSyncFailure = lastFailure
			if latest.Status.LastSyncFailure == nil {
				latest.Status.LastSyncFailure = &metav1.Time{Time: time.Now()}
			}
			if patchErr := r.Status().Patch(ctx, latest, client.MergeFrom(original)); patchErr != nil {
				logger.Error(patchErr, "failed to patch AquaductDomain status with failure timestamp")
			}
		} else {
			logger.Error(getErr, "failed to fetch AquaductDomain to record failure timestamp")
		}
		// Return the error to requeue reconcile.
		return reconcile.Result{}, resErr
	}

	nn := types.NamespacedName{Name: observedAd.Name, Namespace: observedAd.Namespace}
	desiredAd := observedAd.DeepCopy()
	// Set status based on resolved bastion IPs
	desiredAd.Status.ResolvedIPs = resolvedIPs
	// Preserve last failure time if updateCloudflareDNS returned one
	desiredAd.Status.LastSyncFailure = lastFailure
	controllerutil.AddFinalizer(desiredAd, "aquaduct.dev/domain-finalizer")
	var statusChanged bool
	statusChanged, err = resource.Resource(resource.Options{
		Name: "aquaductdomain/status/" + nn.String(),
		Log:  func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		// We already have the AD object; treat it as existing.
		Exists: func() bool { return true },
		ShouldExist: func() bool {
			// Only keep status updated while the object is not being deleted.
			return observedAd.GetDeletionTimestamp() == nil
		},
		IsUpToDate: func() bool {
			return reflect.DeepEqual(desiredAd.Status, observedAd.Status) && reflect.DeepEqual(desiredAd.Finalizers, observedAd.Finalizers)
		},
		Create: func() error { return nil }, // not applicable for status
		Update: func() error {
			// Fetch latest copy to avoid update conflicts, then update status only.
			latest := &aquaductv1alpha1.AquaductDomain{}
			if err := r.Get(ctx, nn, latest); err != nil {
				return err
			}
			// Ensure finalizer is present on the latest object; best-effort update.
			if !controllerutil.ContainsFinalizer(latest, "aquaduct.dev/domain-finalizer") {
				controllerutil.AddFinalizer(latest, "aquaduct.dev/domain-finalizer")
				if err := r.Update(ctx, latest); err != nil {
					logger.Info("failed to add finalizer to AquaductDomain (will continue)", "error", err)
				}
			}
			original := latest.DeepCopy()
			latest.Status.ResolvedIPs = resolvedIPs
			latest.Status.LastSyncFailure = lastFailure
			if err := r.Status().Patch(ctx, latest, client.MergeFrom(original)); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error {
			controllerutil.RemoveFinalizer(desiredAd, "aquaduct.dev/domain-finalizer")
			return r.Update(ctx, desiredAd)
		},
	})
	if err != nil && statusChanged {
		return reconcile.Result{RequeueAfter: time.Millisecond * 100}, err
	}

	return reconcile.Result{}, nil
}

func reconcileCertificate(ctx context.Context, ad aquaductv1alpha1.AquaductDomain, r *AquaductDomainReconciler, logger logr.Logger) error {
	certName := ad.Name + "-tls"
	// Certificates should be created in the same namespace as the AquaductDomain
	certLookup := types.NamespacedName{Name: certName, Namespace: ad.Namespace}
	certExists := true
	observedCert := &certmanager.Certificate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      certName,
			Namespace: ad.Namespace,
		},
	}
	if err := r.Get(ctx, certLookup, observedCert); err != nil {
		if k8serrors.IsNotFound(err) {
			certExists = false
			logger.Info("Certificate not found; might have been deleted")
		} else {
			certExists = false
			logger.Error(err, "failed to fetch Certificate")
		}
	} else {
		certExists = true
	}
	desiredCert := observedCert.DeepCopy()
	// Place certificate in same namespace as the AquaductDomain and annotate owner
	if desiredCert.ObjectMeta.Annotations == nil {
		desiredCert.ObjectMeta.Annotations = map[string]string{}
	}
	desiredCert.ObjectMeta.Annotations["aquaduct.dev/owner"] = ad.Name
	desiredCert.Spec.DNSNames = []string{ad.Spec.Domain}
	desiredCert.Spec.SecretName = ad.Name + "-tls-secret"
	// Use ClusterIssuer cluster-scoped
	desiredCert.Spec.IssuerRef = cmmeta.ObjectReference{
		Name: issuerName,
		Kind: "ClusterIssuer",
	}

	changed, err := resource.Resource(resource.Options{
		Name:        "certificate/" + certLookup.String(),
		Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists:      func() bool { return certExists },
		ShouldExist: func() bool { return ad.GetDeletionTimestamp() == nil },
		IsUpToDate:  func() bool { return reflect.DeepEqual(observedCert.Spec, desiredCert.Spec) },
		Create: func() error {
			if err := r.Create(ctx, desiredCert); err != nil {
				r.EventRecorder.Event(&ad, corev1.EventTypeWarning, "FailedCreate", fmt.Sprintf("Failed to create Certificate %s: %v", certLookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&ad, corev1.EventTypeNormal, "Created", fmt.Sprintf("Created Certificate %s", certLookup.String()))
			return nil
		},
		Update: func() error {
			if err := r.Update(ctx, desiredCert); err != nil {
				r.EventRecorder.Event(&ad, corev1.EventTypeWarning, "FailedUpdate", fmt.Sprintf("Failed to update Certificate %s: %v", certLookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&ad, corev1.EventTypeNormal, "Updated", fmt.Sprintf("Updated Certificate %s", certLookup.String()))
			return nil
		},
		Delete: func() error {
			if err := r.Delete(ctx, observedCert); err != nil {
				r.EventRecorder.Event(&ad, corev1.EventTypeWarning, "FailedDelete", fmt.Sprintf("Failed to delete Certificate %s: %v", certLookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&ad, corev1.EventTypeNormal, "Deleted", fmt.Sprintf("Deleted Certificate %s", certLookup.String()))
			return nil
		},
	})
	if err != nil && changed {
		return err
	}
	return nil
}
func reconcileIssuer(ctx context.Context, r *AquaductDomainReconciler, logger logr.Logger) error {
	// ClusterIssuer is cluster-scoped; identify by name only.
	issuerKey := types.NamespacedName{Name: issuerName}
	issuerExists := false
	observedClusterIssuer := certmanager.ClusterIssuer{
		ObjectMeta: metav1.ObjectMeta{
			Name: issuerName,
		},
	}
	// Use client.Get with a NamespacedName; namespace will be ignored for cluster-scoped resources.
	if err := r.Get(ctx, issuerKey, &observedClusterIssuer); err != nil {
		// If the API returns NotFound the resource doesn't exist; log and continue.
		if k8serrors.IsNotFound(err) {
			issuerExists = false
			logger.Info("ClusterIssuer not found; might have been deleted")
		} else {
			// Unexpected errors should be logged (and surfaced later if needed).
			issuerExists = false
			logger.Error(err, "failed to fetch ClusterIssuer")
		}
	} else {
		issuerExists = true
	}
	// Read email from secret in the issuerSecret namespace (kept as aquaduct-system)
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: cloudflareSecretName, Namespace: issuerNamespace}, secret); err != nil {
		logger.Error(err, "failed to get secret for email")
		return err
	}
	emailBytes, ok := secret.Data["LETSENCRYPT_EMAIL"]
	if !ok {
		logger.Error(nil, "LETSENCRYPT_EMAIL not found in secret")
		return fmt.Errorf("LETSENCRYPT_EMAIL not found in secret")
	}
	email := string(emailBytes)

	// Create a minimal ClusterIssuer object. Tests only check presence by name.
	desiredClusterIssuer := observedClusterIssuer.DeepCopy()
	desiredClusterIssuer.Spec = certmanager.IssuerSpec{
		IssuerConfig: certmanager.IssuerConfig{
			ACME: &cmacme.ACMEIssuer{
				Server: "https://acme-v02.api.letsencrypt.org/directory",
				Email:  email,
				PrivateKey: cmmeta.SecretKeySelector{
					LocalObjectReference: cmmeta.LocalObjectReference{
						Name: issuerName + "-account-key",
					},
					Key: "tls.key",
				},
				Solvers: []cmacme.ACMEChallengeSolver{
					{
						DNS01: &cmacme.ACMEChallengeSolverDNS01{
							Cloudflare: &cmacme.ACMEIssuerDNS01ProviderCloudflare{
								APIToken: &cmmeta.SecretKeySelector{
									LocalObjectReference: cmmeta.LocalObjectReference{
										Name: cloudflareSecretName,
									},
									Key: "CLOUDFLARE_API_TOKEN",
								},
							},
						},
					},
				},
			},
		},
	}
	desiredClusterIssuer.ObjectMeta.Name = issuerName
	// ClusterIssuer is cluster-scoped; do not set Namespace.

	changed, err := resource.Resource(resource.Options{
		Name:        "clusterissuer/" + issuerName,
		Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists:      func() bool { return issuerExists },
		ShouldExist: func() bool { return true },
		IsUpToDate: func() bool {
			return reflect.DeepEqual(desiredClusterIssuer.Spec, observedClusterIssuer.Spec)
		},
		Create: func() error {
			if err := r.Create(ctx, desiredClusterIssuer); err != nil {
				return err
			}
			return nil
		},
		Update: func() error {
			if err := r.Update(ctx, desiredClusterIssuer); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error { return nil },
	})
	if err != nil && changed {
		return err
	}
	return nil
}

/*
buildDDNSCommand was a helper used by the previous CronJob-based implementation.
It's intentionally removed as we now perform direct Cloudflare updates via the SDK.
If in future we need a local CLI path, reintroduce a small helper here.
*/

func resolveBastionIPs(ctx context.Context, r *AquaductDomainReconciler, ad *aquaductv1alpha1.AquaductDomain, logger logr.Logger) ([]string, error) {
	// If no specific bastions are listed, return all AquaductBastion public IPs in the aquaduct-system namespace.
	var ips []string
	if len(ad.Spec.AquaductBastions) == 0 {
		list := &aquaductv1alpha1.AquaductBastionList{}
		if err := r.List(ctx, list, client.InNamespace("aquaduct-system")); err != nil {
			return nil, err
		}
		for _, b := range list.Items {
			if b.Spec.PublicIP != "" {
				ips = append(ips, b.Spec.PublicIP)
			}
		}
		// Make IPs deterministic when derived from a list operation.
		sort.Strings(ips)
		return ips, nil
	}

	// Otherwise, fetch each named bastion in the same namespace as the AquaductDomain
	for _, name := range ad.Spec.AquaductBastions {
		b := &aquaductv1alpha1.AquaductBastion{}
		lookup := types.NamespacedName{Name: name, Namespace: ad.Namespace}
		if err := r.Get(ctx, lookup, b); err != nil {
			logger.Info("failed to fetch AquaductBastion", "name", name, "error", err)
			if k8serrors.IsNotFound(err) {
				// Missing bastion: skip instead of failing the whole reconciliation.
				continue
			}
			return nil, err
		}
		if b.Spec.PublicIP != "" {
			ips = append(ips, b.Spec.PublicIP)
		}
	}
	return ips, nil
}

func updateCloudflareDNS(ctx context.Context, r *AquaductDomainReconciler, domain string, ns string, ips []string, logger logr.Logger) (*metav1.Time, error) {

	// Read CLOUDFLARE_API_TOKEN from secret
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: cloudflareSecretName, Namespace: issuerNamespace}, secret); err != nil {
		logger.Error(err, "failed to get cloudflare secret")
		now := metav1.Now()
		return &now, err
	}
	tokenBytes, ok := secret.Data["CLOUDFLARE_API_TOKEN"]
	if !ok {
		// Also accept StringData being present (defensive)
		if s, ok2 := secret.StringData["CLOUDFLARE_API_TOKEN"]; ok2 && s != "" {
			tokenBytes = []byte(s)
			ok = true
		}
	}
	if !ok {
		logger.Error(nil, "CLOUDFLARE_API_TOKEN not found in secret")
		now := metav1.Now()
		return &now, fmt.Errorf("CLOUDFLARE_API_TOKEN not found in secret")
	}
	token := string(tokenBytes)

	// Allow tests to override the Cloudflare API base URL.
	baseURL := os.Getenv("CF_API_BASE_URL")

	var api *cloudflare.API
	var err error
	if baseURL == "" {
		api, err = cloudflare.NewWithAPIToken(token)
	} else {
		api, err = cloudflare.NewWithAPIToken(token, cloudflare.BaseURL(baseURL))
	}
	if err != nil {
		now := metav1.Now()
		logger.Error(err, "failed to initialize cloudflare client")
		return &now, err
	}

	// Fetch zone ID for domain. Try progressively shorter suffixes (e.g., "api.aquaduct.dev" -> "aquaduct.dev").
	var zoneID string
	var zoneErr error
	parts := strings.Split(domain, ".")
	for i := 0; i <= len(parts)-2; i++ {
		candidate := strings.Join(parts[i:], ".")
		zoneID, zoneErr = api.ZoneIDByName(candidate)
		if zoneErr == nil && zoneID != "" {
			logger.Info("found zone for domain", "domain", domain, "zone", candidate)
			break
		}
	}
	if zoneErr != nil || zoneID == "" {
		now := metav1.Now()
		logger.Error(zoneErr, "failed to get zone id for domain", "domain", domain)
		return &now, fmt.Errorf("zone could not be found")
	}

	// List existing A records for the name using the SDK
	filter := cloudflare.ListDNSRecordsParams{
		Type: "A",
		Name: domain,
	}
	existingRecords, _, err := api.ListDNSRecords(ctx, cloudflare.ZoneIdentifier(zoneID), filter)
	if err != nil {
		now := metav1.Now()
		logger.Error(err, "failed to list dns records", "zone", zoneID)
		return &now, err
	}

	// Build maps of existing records for per-record reconciliation.
	existingByID := map[string]cloudflare.DNSRecord{}
	existingByContent := map[string]cloudflare.DNSRecord{}
	for _, rec := range existingRecords {
		existingByID[rec.ID] = rec
		if _, ok := existingByContent[rec.Content]; !ok {
			existingByContent[rec.Content] = rec
		}
	}

	// Desired set for quick membership test.
	desiredSet := map[string]bool{}
	for _, ip := range ips {
		desiredSet[ip] = true
	}

	// Reconcile by iterating a combined set of observed and desired record contents.
	// This ensures each content is considered exactly once and we call resource.Resource
	// to create/update/delete as appropriate for each item.
	combined := map[string]struct{}{}

	for _, ip := range ips {
		combined[ip] = struct{}{}
	}
	for c := range existingByContent {
		combined[c] = struct{}{}
	}
	keys := make([]string, 0)
	for k := range combined {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	logger.Info(fmt.Sprintf("Found ips %s", ips))

	for _, content := range keys {
		rec, exists := existingByContent[content]
		_, err := resource.Resource(resource.Options{
			Name: fmt.Sprintf("cloudflare/record/create/%s/%s", zoneID, content),
			Log:  func(v ...any) { logger.Info(fmt.Sprint(v...)) },
			Exists: func() bool {
				return exists
			},
			ShouldExist: func() bool {
				return desiredSet[content]
			},
			IsUpToDate: func() bool {
				if rec.TTL != 1 {
					return false
				}
				if rec.Proxied != nil && *rec.Proxied {
					return false
				}
				return true
			},
			Create: func() error {
				params := cloudflare.CreateDNSRecordParams{
					Type:    "A",
					Name:    domain,
					Content: content,
					TTL:     1,
					Proxied: cloudflare.BoolPtr(false),
				}
				_, err := api.CreateDNSRecord(ctx, cloudflare.ZoneIdentifier(zoneID), params)
				if err != nil {
					logger.Error(err, "failed to create dns record", "ip", content)
					return err
				}
				return nil
			},
			Update: func() error {
				// Update only when record exists and should exist but fields differ.
				upd := cloudflare.UpdateDNSRecordParams{
					ID:      rec.ID,
					Type:    rec.Type,
					Name:    domain,
					Content: content,
					TTL:     1,
					Proxied: cloudflare.BoolPtr(false),
				}
				_, err := api.UpdateDNSRecord(ctx, cloudflare.ZoneIdentifier(zoneID), upd)
				if err != nil {
					logger.Error(err, "failed to update dns record", "id", rec.ID)
					return err
				}
				return nil
			},
			Delete: func() error {
				// Delete if record exists but is no longer desired.
				if err := api.DeleteDNSRecord(ctx, cloudflare.ZoneIdentifier(zoneID), rec.ID); err != nil {
					logger.Error(err, "failed to delete dns record", "id", rec.ID)
					return err
				}
				return nil
			},
		})
		if err != nil {
			now := metav1.Now()
			return &now, err
		}
	}

	logger.Info("Updated Cloudflare DNS records", "namespace", ns, "domain", domain, "records", len(ips))
	return nil, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AquaductDomainReconciler) SetupWithManager(mgr manager.Manager) error {
	r.EventRecorder = mgr.GetEventRecorderFor("aquaductdomain-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&aquaductv1alpha1.AquaductDomain{}).
		Complete(r)
}
