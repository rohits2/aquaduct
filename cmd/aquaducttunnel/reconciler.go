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
const certNamespace = "aquaduct-system"
const tunnelFinalizer = "aquaduct.dev/tunnel-finalizer"
const frpsControlPort = 9092

// AquaductTunnelReconciler reconciles an AquaductTunnel object
type AquaductTunnelReconciler struct {
	client.Client
	Scheme *k8sruntime.Scheme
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
		return reconcile.Result{}, err
	}

	// Ensure deployments for each target bastion
	deployStatuses := make(map[string]string)
	for _, b := range targetBastions {
		ds, err := r.reconcileDeploymentForBastion(ctx, *observed, b, logger)
		if err != nil {
			return reconcile.Result{}, err
		}
		deployStatuses[b.Name] = ds
	}

	// Aggregate deployment status: if any are Progressing/Unknown -> Progressing, else Ready.
	aggregate := aggregateDeploymentStatus(deployStatuses)

	// Check cert-manager Certificate presence for this tunnel's destination host.
	certStatus, err := r.checkCertificate(ctx, observed, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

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
		// list all bastions in this namespace
		list := &aquaductv1alpha1.AquaductBastionList{}
		if err := r.List(ctx, list, client.InNamespace(at.Namespace)); err != nil {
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
		lookup := types.NamespacedName{Name: name, Namespace: at.Namespace}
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
	return result, nil
}

func (r *AquaductTunnelReconciler) reconcileDeploymentForBastion(ctx context.Context, at aquaductv1alpha1.AquaductTunnel, b aquaductv1alpha1.AquaductBastion, logger logr.Logger) (string, error) {
	// Deployment name: <tunnel-name>-<bastion-name>-tunnel
	name := fmt.Sprintf("%s-%s-tunnel", at.Name, b.Name)
	lookup := types.NamespacedName{Name: name, Namespace: at.Namespace}
	deployExists := true

	observed := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: at.Namespace,
		},
	}
	if err := r.Get(ctx, lookup, observed); err != nil {
		if k8serrors.IsNotFound(err) {
			deployExists = false
			logger.Info("Deployment not found; might have been deleted", "Deployment", lookup)
		} else {
			deployExists = false
			logger.Error(err, "failed to fetch Deployment", "Deployment", lookup)
		}
	} else {
		deployExists = true
	}

	desired := observed.DeepCopy()
	desired.ObjectMeta = metav1.ObjectMeta{
		Name:      name,
		Namespace: at.Namespace,
		Labels: map[string]string{
			"app":             "aquaduct",
			"aquaduct_tunnel": at.Name,
			"aquaduct_bastion": b.Name,
		},
	}
	// Build command string: tests expect arguments in simple form
	cmd := buildTunnelCommand(at.Spec.Src, at.Spec.Dst, b.Spec.Token, b.Spec.PublicIP)
	desired.Spec = appsv1.DeploymentSpec{
		Replicas: int32Ptr(1),
		Selector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app":             "aquaduct",
				"aquaduct_tunnel": at.Name,
				"aquaduct_bastion": b.Name,
			},
		},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					"app":             "aquaduct",
					"aquaduct_tunnel": at.Name,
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

	changed, err := resource.Resource(resource.Options{
		Name:        "deployment/" + lookup.String(),
		Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists:      func() bool { return deployExists },
		ShouldExist: func() bool { return at.GetDeletionTimestamp() == nil },
		IsUpToDate:  func() bool { return reflect.DeepEqual(desired.Spec, observed.Spec) },
		Create: func() error {
			logger.Info("Creating Deployment", "Deployment", lookup)
			if err := r.Create(ctx, desired); err != nil {
				return err
			}
			logger.Info("Setting controller reference")
			if err := ctrl.SetControllerReference(&at, desired, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Update: func() error {
			logger.Info("Updating Deployment", "Deployment", lookup)
			if err := r.Update(ctx, desired); err != nil {
				return err
			}
			logger.Info("Setting controller reference")
			if err := ctrl.SetControllerReference(&at, desired, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error { return r.Delete(ctx, desired) },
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
	// Build command matching CLI: aquaduct tunnel --token=<token> --host frp://<bastionIP>:<port> <src> <dst>
	cmd := []string{"aquaduct", "tunnel"}
	if token != "" {
		cmd = append(cmd, fmt.Sprintf("--token=%s", token))
	}
	// Add host flag pointing to the FRPS control endpoint on the bastion
	if bastionIP != "" {
		cmd = append(cmd, fmt.Sprintf("--host=frp://%s:%d", bastionIP, frpsControlPort))
	}
	// Append src and dst as separate args
	cmd = append(cmd, src, dst)
	return cmd
}

func (r *AquaductTunnelReconciler) checkCertificate(ctx context.Context, at *aquaductv1alpha1.AquaductTunnel, logger logr.Logger) (string, error) {
	// Simplified heuristic: look for a cert named <tunnel-name>-tls in certNamespace.
	certLookup := types.NamespacedName{Name: at.Name + "-tls", Namespace: certNamespace}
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
			logger.Info("certificate resource missing or cert-manager CRDs not installed; treating as missing", "error", err)
			return "Missing: create AquaductDomain", nil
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
	return ctrl.NewControllerManagedBy(mgr).
		For(&aquaductv1alpha1.AquaductTunnel{}).
		Owns(&appsv1.Deployment{}).
		Complete(r)
}

func int32Ptr(i int32) *int32 { return &i }