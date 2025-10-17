// Reconciler for AquaductDomain resources. Creates/updates a CronJob to sync
// Cloudflare A records, ensures a cert-manager Issuer exists in the
// aquaduct-system namespace and a Certificate for the domain, and keeps the
// AquaductDomain status.ResolvedIPs in sync with the Spec.PublicIPs.
//
// This file follows the resource reconciliation pattern implemented in
// internal/resource/resource.go to keep the behavior concise and well-logged.
package aquaductdomain

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

	cmacme "github.com/cert-manager/cert-manager/pkg/apis/acme/v1"
	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	ctrl "sigs.k8s.io/controller-runtime"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
	"aquaduct.dev/aquaduct/internal/resource"
)

const cronSchedule = "0 */3 * * *"
const ddnsImage = "ghcr.io/rohits2/aquaduct"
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
//+kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=batch,resources=cronjobs/status,verbs=get
//+kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch
//+kubebuilder:rbac:groups=batch,resources=jobs/status,verbs=get
//+kubebuilder:rbac:groups=cert-manager.io,resources=clusterissuers,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch


func (r *AquaductDomainReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("AquaductDomain", req.NamespacedName)
	logger.Info("Reconciling AquaductDomain")

	// Ensure Issuer exists in aquaduct-system
	err := reconcileIssuer(ctx, r, logger)
	if err != nil {
		return reconcile.Result{}, err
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

	// Ensure Certificate exists in aquaduct-system for this domain
	err = reconcileCertificate(ctx, *observedAd, r, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Resolve AquaductBastion IPs (either via explicit bastion names in spec or all bastions)
	resolvedIPs, err := resolveBastionIPs(ctx, r, observedAd, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Ensure CronJob exists/updated in the same namespace as the AquaductDomain
	observedCron, err := reconcileCron(ctx, *observedAd, resolvedIPs, r, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Check for CronJob failures and update status
	lastFailure, err := getLastCronJobFailure(ctx, observedCron, r, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

	nn := types.NamespacedName{Name: observedAd.Name, Namespace: observedAd.Namespace}
	desiredAd := observedAd.DeepCopy()
	// Set status based on resolved bastion IPs
	desiredAd.Status.ResolvedIPs = resolvedIPs
	desiredAd.Status.LastCronJobFailure = lastFailure
	controllerutil.AddFinalizer(desiredAd, "aquaduct.dev/domain-finalizer")
	changed, err := resource.Resource(resource.Options{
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
			if err := r.Update(ctx, desiredAd); err != nil {
				// Some update errors can occur if the object was deleted or modified between
				// the get and the update (precondition failures). Log and continue; do not
				// return an error to avoid blocking the reconcile loop during deletion.
				logger.Info("skipping status update due to error", "error", err, "ad", desiredAd)
				// Swallow the error so reconcile won't be blocked during the object's deletion.
				return err
			}
			desiredAd.Status.ResolvedIPs = resolvedIPs
			desiredAd.Status.LastCronJobFailure = lastFailure
			if err := r.Status().Update(ctx, desiredAd); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error {
			controllerutil.RemoveFinalizer(desiredAd, "aquaduct.dev/domain-finalizer")
			return r.Update(ctx, desiredAd)
		},
	})
	if err != nil && changed {
		return reconcile.Result{RequeueAfter: time.Millisecond * 100}, err
	}

	return reconcile.Result{}, nil
}

func reconcileCron(ctx context.Context, ad aquaductv1alpha1.AquaductDomain, resolvedIPs []string, r *AquaductDomainReconciler, logger logr.Logger) (*batchv1.CronJob, error) {
	cronName := ad.Name + "-ddns"
	cronLookup := types.NamespacedName{Name: cronName, Namespace: ad.Namespace}
	cronExists := true
	observedCron := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cronName,
			Namespace: ad.Namespace,
		},
	}
	if err := r.Get(ctx, cronLookup, observedCron); err != nil {
		if k8serrors.IsNotFound(err) {
			cronExists = false
			logger.Info("CronJob not found; might have been deleted")
		} else {
			cronExists = false
			logger.Error(err, "failed to fetch CronJob")
		}
	} else {
		cronExists = true
	}
	desiredCron := observedCron.DeepCopy()
	// Ensure owner annotation so other systems can quickly determine which AquaductDomain owns this resource.
	if desiredCron.ObjectMeta.Annotations == nil {
		desiredCron.ObjectMeta.Annotations = map[string]string{}
	}
	desiredCron.ObjectMeta.Annotations["aquaduct.dev/owner"] = ad.Name
	desiredCron.Spec = desiredCronJobSpec(&ad, resolvedIPs)
	changed, err := resource.Resource(resource.Options{
		Name:        "cronjob/" + cronLookup.String(),
		Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists:      func() bool { return cronExists },
		ShouldExist: func() bool { return ad.GetDeletionTimestamp() == nil },
		IsUpToDate:  func() bool { return reflect.DeepEqual(desiredCron.Spec, observedCron.Spec) },
		Create: func() error {
			logger.Info("Creating CronJob")
			if err := r.Create(ctx, desiredCron); err != nil {
				r.EventRecorder.Event(&ad, corev1.EventTypeWarning, "FailedCreate", fmt.Sprintf("Failed to create CronJob %s: %v", cronLookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&ad, corev1.EventTypeNormal, "Created", fmt.Sprintf("Created CronJob %s", cronLookup.String()))
			logger.Info("Setting controller reference")
			if err := ctrl.SetControllerReference(&ad, desiredCron, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Update: func() error {
			logger.Info("Updating CronJob")
			if err := r.Update(ctx, desiredCron); err != nil {
				r.EventRecorder.Event(&ad, corev1.EventTypeWarning, "FailedUpdate", fmt.Sprintf("Failed to update CronJob %s: %v", cronLookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&ad, corev1.EventTypeNormal, "Updated", fmt.Sprintf("Updated CronJob %s", cronLookup.String()))
			logger.Info("Setting controller reference")
			if err := ctrl.SetControllerReference(&ad, desiredCron, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error {
			if err := r.Delete(ctx, desiredCron); err != nil {
				r.EventRecorder.Event(&ad, corev1.EventTypeWarning, "FailedDelete", fmt.Sprintf("Failed to delete CronJob %s: %v", cronLookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&ad, corev1.EventTypeNormal, "Deleted", fmt.Sprintf("Deleted CronJob %s", cronLookup.String()))
			return nil
		},
	})
	if err != nil && changed {
		return nil, err
	}
	return observedCron, nil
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

func desiredCronJobSpec(ad *aquaductv1alpha1.AquaductDomain, ips []string) batchv1.CronJobSpec {
	// Tests expect the command to appear as a single shell string at index 2
	// (e.g. ["sh","-c","aquaduct ddns sync ..."]). Build that here.
	cmdStr := strings.Join(buildDDNSCommand(ad.Spec.Domain, ips), " ")
	container := corev1.Container{
		Name:    "ddns-sync",
		Image:   ddnsImage,
		Command: []string{"sh", "-c", cmdStr},
		Env: []corev1.EnvVar{
			{
				Name: "CLOUDFLARE_API_TOKEN",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: cloudflareSecretName},
						Key:                  "CLOUDFLARE_API_TOKEN",
					},
				},
			},
		},
	}
	podSpec := corev1.PodSpec{
		RestartPolicy: corev1.RestartPolicyOnFailure,
		Containers:    []corev1.Container{container},
	}
	return batchv1.CronJobSpec{
		Schedule: cronSchedule,
		JobTemplate: batchv1.JobTemplateSpec{
			Spec: batchv1.JobSpec{
				Template: corev1.PodTemplateSpec{
					Spec: podSpec,
				},
			},
		},
	}
}

func buildDDNSCommand(domain string, ips []string) []string {
	// command structure: aquaduct ddns sync <domain> <ip1> <ip2> ...
	cmd := []string{"aquaduct", "ddns", "sync", domain}
	cmd = append(cmd, ips...)
	return cmd
}

func resolveBastionIPs(ctx context.Context, r *AquaductDomainReconciler, ad *aquaductv1alpha1.AquaductDomain, logger logr.Logger) ([]string, error) {
	// If no specific bastions are listed, return all AquaductBastion public IPs in the domain's namespace.
	var ips []string
	if len(ad.Spec.AquaductBastions) == 0 {
		list := &aquaductv1alpha1.AquaductBastionList{}
		if err := r.List(ctx, list, client.InNamespace(ad.Namespace)); err != nil {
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

func getLastCronJobFailure(ctx context.Context, cronJob *batchv1.CronJob, r *AquaductDomainReconciler, logger logr.Logger) (*metav1.Time, error) {
	jobList := &batchv1.JobList{}
	if err := r.List(ctx, jobList, client.InNamespace(cronJob.Namespace)); err != nil {
		logger.Error(err, "failed to list jobs for CronJob", "cronJob", cronJob.Name)
		return nil, err
	}
	logger.Info("Listing jobs", "count", len(jobList.Items))

	var lastFailure *metav1.Time
	for _, job := range jobList.Items {
		// Check if the CronJob is an owner of this Job
		isOwned := false
		for _, ownerRef := range job.OwnerReferences {
			if ownerRef.UID == cronJob.UID {
				isOwned = true
				break
			}
		}
		if !isOwned {
			continue
		}

		logger.Info("Job conditions", "conditions", job.Status.Conditions)
		for _, condition := range job.Status.Conditions {
			if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
				if lastFailure == nil || condition.LastTransitionTime.After(lastFailure.Time) {
					lastFailure = &condition.LastTransitionTime
				}
			}
		}
	}
	return lastFailure, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AquaductDomainReconciler) SetupWithManager(mgr manager.Manager) error {
	r.EventRecorder = mgr.GetEventRecorderFor("aquaductdomain-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&aquaductv1alpha1.AquaductDomain{}).
		Owns(&batchv1.CronJob{}).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(r.findAquaductDomainForJob)).
		Complete(r)
}

// findAquaductDomainForJob finds the AquaductDomain that owns the CronJob that owns the Job
func (r *AquaductDomainReconciler) findAquaductDomainForJob(ctx context.Context, obj client.Object) []reconcile.Request {
	job := obj.(*batchv1.Job)
	for _, owner := range job.OwnerReferences {
		if owner.Kind == "CronJob" {
			cronJob := &batchv1.CronJob{}
			if err := r.Get(ctx, client.ObjectKey{Name: owner.Name, Namespace: job.Namespace}, cronJob); err == nil {
				for _, owner2 := range cronJob.OwnerReferences {
					if owner2.Kind == "AquaductDomain" {
						return []reconcile.Request{{NamespacedName: client.ObjectKey{Name: owner2.Name, Namespace: job.Namespace}}}
					}
				}
			}
		}
	}
	return nil
}
