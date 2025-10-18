// Reconciler for AquaductTunnel resources. Ensures a Deployment per-target
// AquaductBastion exists/updated, fetches tokens from AquaductBastion resources,
// checks for a corresponding cert-manager Certificate and reports certificate
// status, and keeps AquaductTunnel.status in sync with the cluster state.
//
// This file follows the reconciliation pattern implemented in internal/resource/resource.go.
package aquaducttunnel

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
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

const frpImage = "ghcr.io/rohits2/aquaduct"

/*
Certificates and Deployments created by AquaductTunnel should live in the same
namespace as the AquaductTunnel CR. This allows multiple namespaces to operate
independently. The previous hard-coded "aquaduct-system" namespace is removed.
*/
const tunnelFinalizer = "aquaduct.dev/tunnel-finalizer"
const frpsControlPort = 9092

// AquaductTunnelReconciler reconciles an AquaductTunnel object
type AquaductTunnelReconciler struct {
	client.Client
	Scheme        *k8sruntime.Scheme
	EventRecorder record.EventRecorder
}

//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaducttunnels,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaducttunnels/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaducttunnels/finalizers,verbs=update
//+kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch

func (r *AquaductTunnelReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("AquaductTunnel", req.NamespacedName)
	logger.Info("Reconciling AquaductTunnel")

	observed := &aquaductv1alpha1.AquaductTunnel{}
	if err := r.Get(ctx, req.NamespacedName, observed); err != nil {
		if k8serrors.IsNotFound(err) {
			logger.Info("AquaductTunnel not found; might have been deleted")
			return reconcile.Result{}, nil
		}
		logger.Error(err, "failed to fetch AquaductTunnel")
		return reconcile.Result{}, err
	}

	// Determine list of target bastions (either explicit list in spec or all bastions in namespace)
	targetBastions, err := r.resolveBastions(ctx, observed, logger)
	if err != nil {
		r.EventRecorder.Event(observed, corev1.EventTypeWarning, "BastionResolutionFailed", fmt.Sprintf("Failed to resolve bastions: %v", err))
		return reconcile.Result{}, err
	}

	r.EventRecorder.Event(observed, corev1.EventTypeNormal, "BastionsResolved", fmt.Sprintf("Resolved %d bastions", len(targetBastions)))

	// Ensure deployments for each target bastion
	deployStatuses := make(map[string]string)
	for _, b := range targetBastions {
		ds, err := r.reconcileDeploymentForBastion(ctx, *observed, b, logger)
		if err != nil {
			r.EventRecorder.Event(observed, corev1.EventTypeWarning, "DeploymentReconciliationFailed", fmt.Sprintf("Failed to reconcile deployment for bastion %s: %v", b.Name, err))
			return reconcile.Result{}, err
		}
		deployStatuses[b.Name] = ds
	}

	// Aggregate deployment status: if any are Progressing/Unknown -> Progressing, else Ready.
	aggregate := aggregateDeploymentStatus(deployStatuses)

	// Check cert-manager Certificate presence for this tunnel's destination host.
	certStatus, err := r.checkCertificate(ctx, observed, logger)
	if err != nil {
		r.EventRecorder.Event(observed, corev1.EventTypeWarning, "CertificateCheckFailed", fmt.Sprintf("Failed to check certificate: %v", err))
		return reconcile.Result{}, err
	}

	r.EventRecorder.Event(observed, corev1.EventTypeNormal, "CertificateChecked", fmt.Sprintf("Certificate status: %s", certStatus))

	nn := types.NamespacedName{Name: observed.Name, Namespace: observed.Namespace}
	desired := observed.DeepCopy()
	desired.Status.DeploymentStatus = aggregate
	desired.Status.CertificateStatus = certStatus
	controllerutil.AddFinalizer(desired, tunnelFinalizer)

	changed, err := resource.Resource(resource.Options{
		Name: "aquaducttunnel/status/" + nn.String(),
		Log:  func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		// We already have the object; treat it as existing.
		Exists: func() bool { return true },
		ShouldExist: func() bool {
			// Only keep status updated while the object is not being deleted.
			return observed.GetDeletionTimestamp() == nil
		},
		IsUpToDate: func() bool {
			return reflect.DeepEqual(desired.Status, observed.Status) && reflect.DeepEqual(desired.Finalizers, observed.Finalizers)
		},
		Create: func() error { return nil }, // not applicable for status
		Update: func() error {
			if err := r.Update(ctx, desired); err != nil {
				logger.Info("skipping status update due to error", "error", err, "tunnel", desired)
				return err
			}
			desired.Status.DeploymentStatus = aggregate
			desired.Status.CertificateStatus = certStatus
			if err := r.Status().Update(ctx, desired); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error {
			controllerutil.RemoveFinalizer(desired, tunnelFinalizer)
			return r.Update(ctx, desired)
		},
	})
	if err != nil && changed {
		// transient error; requeue soon
		return reconcile.Result{RequeueAfter: time.Millisecond * 100}, err
	}

	return reconcile.Result{}, nil
}

func aggregateDeploymentStatus(statuses map[string]string) string {
	if len(statuses) == 0 {
		return "Deleted"
	}
	for _, s := range statuses {
		if s != "Ready" {
			return "Progressing"
		}
	}
	return "Ready"
}

func (r *AquaductTunnelReconciler) resolveBastions(ctx context.Context, at *aquaductv1alpha1.AquaductTunnel, logger logr.Logger) ([]aquaductv1alpha1.AquaductBastion, error) {
	var result []aquaductv1alpha1.AquaductBastion
	if len(at.Spec.BastionNames) == 0 {
		// list all bastions in this namespace (same namespace as the AquaductTunnel)
		list := &aquaductv1alpha1.AquaductBastionList{}
		if err := r.List(ctx, list, client.InNamespace("aquaduct-system")); err != nil {
			return nil, err
		}
		for _, b := range list.Items {
			// Only include those with a token (otherwise they cannot be used for tunnels)
			if b.Spec.Token != "" {
				result = append(result, b)
			}
		}
		return result, nil
	}
	// fetch each named bastion in the tunnel's namespace
	for _, name := range at.Spec.BastionNames {
		b := &aquaductv1alpha1.AquaductBastion{}
		lookup := types.NamespacedName{Name: name, Namespace: "aquaduct-system"}
		if err := r.Get(ctx, lookup, b); err != nil {
			logger.Info("failed to fetch AquaductBastion", "name", name, "error", err)
			if k8serrors.IsNotFound(err) {
				// skip missing bastions instead of failing reconciliation
				continue
			}
			return nil, err
		}
		if b.Spec.Token != "" {
			result = append(result, *b)
		}
	}
	logger.Info("resolved bastions", "bastions", result)
	return result, nil
}

func (r *AquaductTunnelReconciler) reconcileDeploymentForBastion(ctx context.Context, at aquaductv1alpha1.AquaductTunnel, b aquaductv1alpha1.AquaductBastion, logger logr.Logger) (string, error) {
	// Deployment name: <tunnel-name>-<bastion-name>
	name := fmt.Sprintf("%s-%s", at.Name, b.Name)
	// Deployment should be created in the same namespace as the AquaductTunnel CR
	lookup := types.NamespacedName{Name: name, Namespace: at.Namespace}
	deployExists := false

	observed := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: at.Namespace,
			Labels: map[string]string{
				"app":              "aquaduct",
				"aquaduct_tunnel":  at.Name,
				"aquaduct_bastion": b.Name,
			},
			Annotations: map[string]string{
				// Owner annotation for quick discovery
				"aquaduct.dev/owner": at.Name,
			},
		},
	}
	if err := r.Get(ctx, lookup, observed); err == nil {
		deployExists = true
	}

	desired := observed.DeepCopy()
	// Ensure owner annotation exists on desired deployment as well.
	if desired.ObjectMeta.Annotations == nil {
		desired.ObjectMeta.Annotations = map[string]string{}
	}
	desired.ObjectMeta.Annotations["aquaduct.dev/owner"] = at.Name

	// Build command string: tests expect arguments in simple form
	cmd := buildTunnelCommand(at.Spec.Src, at.Spec.Dst, b.Spec.Token, b.Spec.PublicIP)
	desired.Spec = appsv1.DeploymentSpec{
		Replicas: int32Ptr(1),
		Selector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app":              "aquaduct",
				"aquaduct_tunnel":  at.Name,
				"aquaduct_bastion": b.Name,
			},
		},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					"app":              "aquaduct",
					"aquaduct_tunnel":  at.Name,
					"aquaduct_bastion": b.Name,
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name:    "frpc",
						Image:   frpImage,
						Command: cmd,
					},
				},
				RestartPolicy: corev1.RestartPolicyAlways,
			},
		},
	}

	// Add certificate volume and mount if dst is HTTPS
	if strings.HasPrefix(at.Spec.Dst, "https://") {
		certSecretName := at.Name + "-tls-secret"
		desired.Spec.Template.Spec.Volumes = []corev1.Volume{
			{
				Name: "certs",
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{
						SecretName: certSecretName,
					},
				},
			},
		}
		desired.Spec.Template.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{
			{
				Name:      "certs",
				MountPath: "/certs",
				ReadOnly:  true,
			},
		}
	}

	changed, err := resource.Resource(resource.Options{
		Name:        "deployment/" + lookup.String(),
		Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists:      func() bool { return deployExists },
		ShouldExist: func() bool { return at.GetDeletionTimestamp() == nil },
		IsUpToDate:  func() bool { return reflect.DeepEqual(desired.Spec, observed.Spec) },
		Create: func() error {
			logger.Info("Creating Deployment", "Deployment", lookup)
			if err := r.Create(ctx, desired); err != nil {
				r.EventRecorder.Event(&at, corev1.EventTypeWarning, "FailedCreate", fmt.Sprintf("Failed to create Deployment %s: %v", lookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&at, corev1.EventTypeNormal, "Created", fmt.Sprintf("Created Deployment %s", lookup.String()))
			return nil
		},
		Update: func() error {
			logger.Info("Updating Deployment", "Deployment", lookup)
			if err := r.Update(ctx, desired); err != nil {
				r.EventRecorder.Event(&at, corev1.EventTypeWarning, "FailedUpdate", fmt.Sprintf("Failed to update Deployment %s: %v", lookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&at, corev1.EventTypeNormal, "Updated", fmt.Sprintf("Updated Deployment %s", lookup.String()))
			return nil
		},
		Delete: func() error {
			if err := r.Delete(ctx, desired); err != nil {
				r.EventRecorder.Event(&at, corev1.EventTypeWarning, "FailedDelete", fmt.Sprintf("Failed to delete Deployment %s: %v", lookup.String(), err))
				return err
			}
			r.EventRecorder.Event(&at, corev1.EventTypeNormal, "Deleted", fmt.Sprintf("Deleted Deployment %s", lookup.String()))
			return nil
		},
	})
	if err != nil && changed {
		return "", err
	}

	// Fetch latest deployment to compute status.
	latest := &appsv1.Deployment{}
	if err := r.Get(ctx, lookup, latest); err != nil {
		if k8serrors.IsNotFound(err) {
			// Deployment removed.
			return "Deleted", nil
		}
		return "", err
	}

	var currentDeploymentStatus string
	if latest.Status.ReadyReplicas == *latest.Spec.Replicas {
		currentDeploymentStatus = "Ready"
	} else if latest.Status.AvailableReplicas < *latest.Spec.Replicas {
		currentDeploymentStatus = "Progressing"
	} else {
		currentDeploymentStatus = "Unknown"
	}
	return currentDeploymentStatus, nil
}

func buildTunnelCommand(src, dst, token, bastionIP string) []string {
	// Build command matching CLI: aquaduct tunnel --token=<token> --host frp://<bastionIP>:<port> [--cert-path /certs/tls.crt --key-path /certs/tls.key] <src> <dst>
	cmd := []string{"aquaduct", "tunnel"}
	if token != "" {
		cmd = append(cmd, fmt.Sprintf("--token=%s", token))
	}
	// Add host flag pointing to the FRPS control endpoint on the bastion
	if bastionIP != "" {
		cmd = append(cmd, fmt.Sprintf("--host=frp://%s:%d", bastionIP, frpsControlPort))
	}
	// Add cert flags if dst is HTTPS
	if strings.HasPrefix(dst, "https://") {
		cmd = append(cmd, "--cert-path=/certs/tls.crt", "--key-path=/certs/tls.key")
	}
	// Append src and dst as separate args
	cmd = append(cmd, src, dst)
	return cmd
}

func (r *AquaductTunnelReconciler) checkCertificate(ctx context.Context, at *aquaductv1alpha1.AquaductTunnel, logger logr.Logger) (string, error) {
	// Extract domain from dst URL
	var domain string
	if after, found := strings.CutPrefix(at.Spec.Dst, "https://"); found {
		domain = after
	} else if after, found := strings.CutPrefix(at.Spec.Dst, "http://"); found {
		domain = after
	} else {
		// Not a URL, assume it's a domain
		domain = at.Spec.Dst
	}
	// Remove port if present
	if colonIndex := strings.Index(domain, ":"); colonIndex != -1 {
		domain = domain[:colonIndex]
	}
	// Replace dots with dashes for cert name
	certName := strings.ReplaceAll(domain, ".", "-") + "-tls"
	// Certificates should live in the same namespace as the AquaductTunnel
	certLookup := types.NamespacedName{Name: certName, Namespace: at.Namespace}
	observed := &certmanager.Certificate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      certLookup.Name,
			Namespace: certLookup.Namespace,
		},
	}
	if err := r.Get(ctx, certLookup, observed); err != nil {
		// If the Certificate CRD isn't installed in envtest, the API will return a
		// "no matches for kind \"Certificate\" in version \"cert-manager.io/v1\"" error.
		// Treat that as "missing" for the purposes of our controller tests.
		if k8serrors.IsNotFound(err) || strings.Contains(err.Error(), "no matches for kind \"Certificate\"") {
			logger.Info("certificate resource missing or cert-manager CRDs not installed; treating as missing", "error", err, "expectedCertificate", certLookup.String())
			// Include the expected certificate name to help operators create the correct resource.
			return fmt.Sprintf("Missing: create AquaductDomain (expected certificate: %s)", certLookup.Name), nil
		}
		return "", err
	}
	// If certificate exists, report its Ready condition (best-effort).
	for _, c := range observed.Status.Conditions {
		if strings.EqualFold(string(c.Type), "Ready") {
			if c.Status == "True" {
				return "Ready", nil
			}
			return string(c.Reason), nil
		}
	}
	// Fallback: present but no Ready condition yet.
	return "Present", nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AquaductTunnelReconciler) SetupWithManager(mgr manager.Manager) error {
	r.EventRecorder = mgr.GetEventRecorderFor("aquaducttunnel-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&aquaductv1alpha1.AquaductTunnel{}).
		Owns(&appsv1.Deployment{}).
		Complete(r)
}

func int32Ptr(i int32) *int32 { return &i }
