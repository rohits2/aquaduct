package aquaductbastion

// Reconciler for AquaductBastion resources. Ensures a Deployment running the
// frps host is present/updated, keeps status.DeploymentStatus in sync with the
// actual Deployment, and manages a finalizer. This file follows the
// reconciliation pattern implemented in internal/resource/resource.go.
import (
	"context"
	"fmt"
	"reflect"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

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

const aquaductBastionFinalizer = "aquaduct.dev/finalizer"
const frpHostImage = "ghcr.io/rohits2/aquaduct"
const frpControlPort = 9092
const frpHTTPPort = 80
const frpHTTPSPort = 443

// AquaductBastionReconciler reconciles an AquaductBastion object
type AquaductBastionReconciler struct {
	client.Client
	Scheme *k8sruntime.Scheme
}

//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductbastions,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductbastions/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductbastions/finalizers,verbs=update
//+kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=apps,resources=deployments/status,verbs=get
//+kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch

func (r *AquaductBastionReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("AquaductBastion", req.NamespacedName)
	logger.Info("Reconciling AquaductBastion")

	observed := &aquaductv1alpha1.AquaductBastion{}
	if err := r.Get(ctx, req.NamespacedName, observed); err != nil {
		if k8serrors.IsNotFound(err) {
			logger.Info("AquaductBastion not found; might have been deleted")
			// Even if the CR was deleted, ensure the probe DaemonSet is cleaned up by other logic if needed.
			return reconcile.Result{}, nil
		}
		logger.Error(err, "failed to fetch AquaductBastion")
		return reconcile.Result{}, err
	}

	// Ensure probe DaemonSet exists on startup for this bastion's namespace.
	if err := ensureProbeDaemonSet(ctx, *observed, r, logger); err != nil {
		logger.Error(err, "failed to ensure probe DaemonSet")
		// don't block reconciliation forever; requeue so we can retry later.
		return reconcile.Result{Requeue: true}, err
	}

	// Scan probe pods for success signals and create AquaductBastion CRs if probes succeed.
	// This allows the operator to auto-create bastions based on probe results.
	if err := scanProbesAndCreateBastion(ctx, r, logger); err != nil {
		logger.Error(err, "failed to scan probes and create bastion")
		// don't block further reconciliation; return error to requeue.
		return reconcile.Result{Requeue: true}, err
	}

	// Reconcile Deployment resource for this bastion.
	deployStatus, err := reconcileDeployment(ctx, *observed, r, logger)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Keep status.DeploymentStatus and finalizer in sync using the resource helper.
	nn := types.NamespacedName{Name: observed.Name, Namespace: observed.Namespace}
	desired := observed.DeepCopy()
	desired.Status.DeploymentStatus = deployStatus
	controllerutil.AddFinalizer(desired, aquaductBastionFinalizer)

	changed, err := resource.Resource(resource.Options{
		Name: "aquaductbastion/status/" + nn.String(),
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
			// Handle precondition failures gracefully the same way aquaductdomain does.
			if err := r.Update(ctx, desired); err != nil {
				logger.Info("skipping status update due to error", "error", err, "bastion", desired)
				return err
			}
			if err := r.Get(ctx, nn, desired); err != nil {
				return err
			}
			desired.Status.DeploymentStatus = deployStatus
			if err := r.Status().Update(ctx, desired); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error {
			controllerutil.RemoveFinalizer(desired, aquaductBastionFinalizer)
			return r.Update(ctx, desired)
		},
	})
	if err != nil && changed {
		return reconcile.Result{Requeue: true}, err
	}

	return reconcile.Result{}, nil
}

func reconcileDeployment(ctx context.Context, b aquaductv1alpha1.AquaductBastion, r *AquaductBastionReconciler, logger logr.Logger) (string, error) {
	name := b.Name + "-frps-host"
	lookup := types.NamespacedName{Name: name, Namespace: b.Namespace}
	deployExists := true

	observed := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: b.Namespace,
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

	// Build desired deployment (tests expect specific command form etc).
	desired := observed.DeepCopy()
	desired.ObjectMeta = metav1.ObjectMeta{
		Name:      name,
		Namespace: b.Namespace,
		Labels: map[string]string{
			"app":              "aquaduct",
			"aquaduct_bastion": b.Name,
		},
	}
	desired.Spec = appsv1.DeploymentSpec{
		Replicas: int32Ptr(1),
		Selector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app":              "aquaduct",
				"aquaduct_bastion": b.Name,
			},
		},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					"app":              "aquaduct",
					"aquaduct_bastion": b.Name,
				},
			},
			Spec: corev1.PodSpec{
				HostNetwork: true,
				Containers: []corev1.Container{
					{
						Name:  "frps-host",
						Image: frpHostImage,
						Command: []string{
							"aquaduct",
							"host",
							fmt.Sprintf("--control-port=%d", frpControlPort),
							fmt.Sprintf("--http-port=%d", frpHTTPPort),
							fmt.Sprintf("--https-port=%d", frpHTTPSPort),
							fmt.Sprintf("--token=%s", b.Spec.Token),
						},
						Ports: []corev1.ContainerPort{
							{
								Name:          "frps-control",
								ContainerPort: int32(frpControlPort),
								HostPort:      int32(frpControlPort),
							},
							{
								Name:          "frps-http",
								ContainerPort: int32(frpHTTPPort),
								HostPort:      int32(frpHTTPPort),
							},
							{
								Name:          "frps-https",
								ContainerPort: int32(frpHTTPSPort),
								HostPort:      int32(frpHTTPSPort),
							},
						},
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
		ShouldExist: func() bool { return b.GetDeletionTimestamp() == nil },
		IsUpToDate:  func() bool { return reflect.DeepEqual(desired.Spec, observed.Spec) },
		Create: func() error {
			logger.Info("Creating Deployment")
			if err := r.Create(ctx, desired); err != nil {
				return err
			}
			logger.Info("Setting controller reference")
			if err := ctrl.SetControllerReference(&b, desired, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Update: func() error {
			logger.Info("Updating Deployment")
			if err := r.Update(ctx, desired); err != nil {
				return err
			}
			logger.Info("Setting controller reference")
			if err := ctrl.SetControllerReference(&b, desired, r.Scheme); err != nil {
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

// ensureProbeDaemonSet ensures a DaemonSet running the probe is present in the
// bastion's namespace. The probe DaemonSet runs on every node so that probes can
// be executed cluster-wide.
func ensureProbeDaemonSet(ctx context.Context, b aquaductv1alpha1.AquaductBastion, r *AquaductBastionReconciler, logger logr.Logger) error {
	name := b.Name + "-probe-daemonset"
	lookup := types.NamespacedName{Name: name, Namespace: b.Namespace}
	dsExists := true

	observed := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: b.Namespace,
		},
	}
	if err := r.Get(ctx, lookup, observed); err != nil {
		if k8serrors.IsNotFound(err) {
			dsExists = false
			logger.Info("DaemonSet not found; will create", "DaemonSet", lookup)
		} else {
			dsExists = false
			logger.Error(err, "failed to fetch DaemonSet", "DaemonSet", lookup)
		}
	} else {
		dsExists = true
	}

	desired := observed.DeepCopy()
	desired.ObjectMeta = metav1.ObjectMeta{
		Name:      name,
		Namespace: b.Namespace,
		Labels: map[string]string{
			"app":              "aquaduct-probe",
			"aquaduct_bastion": b.Name,
		},
	}
	// DaemonSet runs probe binary from the same image; probe command will start server.
	desired.Spec = appsv1.DaemonSetSpec{
		Selector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app":              "aquaduct-probe",
				"aquaduct_bastion": b.Name,
			},
		},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					"app":              "aquaduct-probe",
					"aquaduct_bastion": b.Name,
				},
			},
			Spec: corev1.PodSpec{
				HostNetwork: true,
				Containers: []corev1.Container{
					{
						Name:    "aquaduct-probe",
						Image:   frpHostImage,
						Command: []string{"aquaduct", "probe", "--port", "0"},
						// No hostPort defined; probe will pick a random high port.
					},
				},
			},
		},
	}

	changed, err := resource.Resource(resource.Options{
		Name:        "daemonset/" + lookup.String(),
		Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
		Exists:      func() bool { return dsExists },
		ShouldExist: func() bool { return b.GetDeletionTimestamp() == nil },
		IsUpToDate:  func() bool { return reflect.DeepEqual(desired.Spec, observed.Spec) },
		Create: func() error {
			logger.Info("Creating DaemonSet for probes")
			if err := r.Create(ctx, desired); err != nil {
				return err
			}
			logger.Info("Setting controller reference on DaemonSet")
			if err := ctrl.SetControllerReference(&b, desired, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Update: func() error {
			logger.Info("Updating DaemonSet for probes")
			if err := r.Update(ctx, desired); err != nil {
				return err
			}
			logger.Info("Setting controller reference on DaemonSet")
			if err := ctrl.SetControllerReference(&b, desired, r.Scheme); err != nil {
				return err
			}
			return nil
		},
		Delete: func() error { return r.Delete(ctx, desired) },
	})
	if err != nil && changed {
		return err
	}

	return nil
}

// scanProbesAndCreateBastion scans probe pods and attempts to create an
// AquaductBastion CR for any node where the probe appears successful. This is a
// best-effort mechanism: it considers a probe successful when the probe pod is
// Running and the Pod Ready condition is true; the created Bastion will use the
// pod's Status.HostIP as the PublicIP in the CR.
func scanProbesAndCreateBastion(ctx context.Context, r *AquaductBastionReconciler, logger logr.Logger) error {
	var podList corev1.PodList
	// List probe pods in all namespaces where label app=aquaduct-probe is present.
	if err := r.List(ctx, &podList, client.MatchingLabels{"app": "aquaduct-probe"}); err != nil {
		return fmt.Errorf("listing probe pods: %w", err)
	}

	for _, pod := range podList.Items {
		// Consider only Running pods
		if pod.Status.Phase != corev1.PodRunning {
			continue
		}
		// Check Ready condition
		ready := false
		for _, cond := range pod.Status.Conditions {
			if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
				ready = true
				break
			}
		}
		if !ready {
			continue
		}

		hostIP := pod.Status.HostIP
		if hostIP == "" {
			// If HostIP is not set, skip.
			continue
		}

		// Create a namespaced AquaductBastion for this node if it doesn't exist.
		// Name is derived from node name to avoid duplicates.
		nodeName := pod.Spec.NodeName
		if nodeName == "" {
			// fallback to pod name
			nodeName = pod.Name
		}
		bastionName := fmt.Sprintf("aquaduct-bastion-%s", nodeName)
		bastion := &aquaductv1alpha1.AquaductBastion{}
		nn := types.NamespacedName{Name: bastionName, Namespace: pod.Namespace}
		if err := r.Get(ctx, nn, bastion); err == nil {
			// Already exists; skip
			continue
		} else if !k8serrors.IsNotFound(err) {
			// Unexpected error
			logger.Error(err, "failed to check existing AquaductBastion", "name", bastionName)
			continue
		}

		// Not found -> create
		newBastion := &aquaductv1alpha1.AquaductBastion{
			ObjectMeta: metav1.ObjectMeta{
				Name:      bastionName,
				Namespace: pod.Namespace,
				Labels: map[string]string{
					"created-by": "aquaduct-operator",
					"node":       nodeName,
				},
			},
			Spec: aquaductv1alpha1.AquaductBastionSpec{
				PublicIP: hostIP,
				// Token left empty; operator or admin can fill later.
			},
		}

		logger.Info("Creating AquaductBastion from successful probe", "bastion", nn, "publicIP", hostIP)
		if err := r.Create(ctx, newBastion); err != nil {
			// If already exists due to race, ignore
			if k8serrors.IsAlreadyExists(err) {
				continue
			}
			logger.Error(err, "failed to create AquaductBastion", "bastion", nn)
			// continue scanning other pods even if one create failed
			continue
		}
	}

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AquaductBastionReconciler) SetupWithManager(mgr manager.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&aquaductv1alpha1.AquaductBastion{}).
		Owns(&appsv1.Deployment{}).
		Owns(&appsv1.DaemonSet{}).
		Complete(r)
}

func int32Ptr(i int32) *int32 { return &i }