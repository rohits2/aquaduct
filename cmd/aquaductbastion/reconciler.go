package aquaductbastion

// Reconciler for AquaductBastion resources. Ensures a Deployment running the
// frps host is present/updated, keeps status.DeploymentStatus in sync with the
// actual Deployment, and manages a finalizer. This file follows the
// reconciliation pattern implemented in internal/resource/resource.go.
import (
	"context"
	"fmt"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"reflect"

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
	Scheme        *k8sruntime.Scheme
	EventRecorder record.EventRecorder
}

//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductbastions,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductbastions/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=aquaduct.dev,resources=aquaductbastions/finalizers,verbs=update
//+kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=get;list;watch
//+kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=apps,resources=deployments/status,verbs=get
//+kubebuilder:rbac:groups=batch,resources=cronjobs;jobs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch;update

func (r *AquaductBastionReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("AquaductBastion", req.NamespacedName)
	logger.Info("Reconciling AquaductBastion")

	r.EnsureProbeCronJobs(ctx, logger)

	observed := &aquaductv1alpha1.AquaductBastion{}
	if err := r.Get(ctx, req.NamespacedName, observed); err != nil {
		if k8serrors.IsNotFound(err) {
			logger.Info("AquaductBastion not found; might have been deleted")
			return reconcile.Result{}, nil
		}
		logger.Error(err, "failed to fetch AquaductBastion")
		return reconcile.Result{}, err
	}

	// Reconcile Deployment resource for this bastion.
	deployStatus, err := reconcileDeployment(ctx, r, observed, logger)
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

func reconcileDeployment(ctx context.Context, r *AquaductBastionReconciler, b *aquaductv1alpha1.AquaductBastion, logger logr.Logger) (string, error) {
	name := b.Name + "-frps-host"
	lookup := types.NamespacedName{Name: name, Namespace: "aquaduct-system"}
	deployExists := true

	observed := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "aquaduct-system",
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
		Namespace: "aquaduct-system",
		Labels: map[string]string{
			"app":              "aquaduct",
			"aquaduct_bastion": b.Name,
		},
	}
	nodeName := b.Name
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
				NodeSelector: map[string]string{
					"kubernetes.io/hostname": nodeName,
				},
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
				r.EventRecorder.Event(b, corev1.EventTypeWarning, "FailedCreate", fmt.Sprintf("Failed to create Deployment %s: %v", lookup.String(), err))
				return err
			}
			r.EventRecorder.Event(b, corev1.EventTypeNormal, "Created", fmt.Sprintf("Created Deployment %s", lookup.String()))
			return nil
		},
		Update: func() error {
			logger.Info("Updating Deployment")
			if err := r.Update(ctx, desired); err != nil {
				r.EventRecorder.Event(b, corev1.EventTypeWarning, "FailedUpdate", fmt.Sprintf("Failed to update Deployment %s: %v", lookup.String(), err))
				return err
			}
			r.EventRecorder.Event(b, corev1.EventTypeNormal, "Updated", fmt.Sprintf("Updated Deployment %s", lookup.String()))
			return nil
		},
		Delete: func() error {
			if err := r.Delete(ctx, desired); err != nil {
				r.EventRecorder.Event(b, corev1.EventTypeWarning, "FailedDelete", fmt.Sprintf("Failed to delete Deployment %s: %v", lookup.String(), err))
				return err
			}
			r.EventRecorder.Event(b, corev1.EventTypeNormal, "Deleted", fmt.Sprintf("Deleted Deployment %s", lookup.String()))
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

// ensureProbeCronJobs ensures CronJobs running the probe exist for each node.
func (r *AquaductBastionReconciler) EnsureProbeCronJobs(ctx context.Context, logger logr.Logger) error {
	nodeList := &corev1.NodeList{}
	if err := r.List(ctx, nodeList); err != nil {
		logger.Error(err, "failed to list nodes")
		return err
	}

	for _, node := range nodeList.Items {
		name := "probe-cronjob-" + node.Name
		lookup := types.NamespacedName{Name: name, Namespace: "aquaduct-system"}
		cjExists := true

		observed := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "aquaduct-system",
			},
		}
		if err := r.Get(ctx, lookup, observed); err != nil {
			if k8serrors.IsNotFound(err) {
				cjExists = false
				logger.Info("CronJob not found; will create", "CronJob", lookup)
			} else {
				cjExists = false
				logger.Error(err, "failed to fetch CronJob", "CronJob", lookup)
			}
		} else {
			cjExists = true
		}

		desired := observed.DeepCopy()
		desired.ObjectMeta = metav1.ObjectMeta{
			Name:      name,
			Namespace: "aquaduct-system",
			Labels: map[string]string{
				"app": "aquaduct-probe",
			},
		}
		desired.Spec = batchv1.CronJobSpec{
			Schedule: "0 */3 * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					TTLSecondsAfterFinished: int32Ptr(0),
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							ServiceAccountName: "aquaduct-controller",
							HostNetwork:        true,
							NodeSelector: map[string]string{
								"kubernetes.io/hostname": node.Name,
							},
							Containers: []corev1.Container{
								{
									Name:    "aquaduct-probe",
									Image:   frpHostImage,
									Command: []string{"aquaduct", "probe", "--port", "0", "--create-host", node.Name},
								},
							},
							RestartPolicy: corev1.RestartPolicyNever,
						},
					},
				},
			},
		}

		changed, err := resource.Resource(resource.Options{
			Name:        "cronjob/" + lookup.String(),
			Log:         func(v ...any) { logger.Info(fmt.Sprint(v...)) },
			Exists:      func() bool { return cjExists },
			ShouldExist: func() bool { return true },
			IsUpToDate:  func() bool { return reflect.DeepEqual(desired.Spec, observed.Spec) },
			Create: func() error {
				logger.Info("Creating CronJob for probe", "node", node.Name)
				if err := r.Create(ctx, desired); err != nil {
					return err
				}
				// Create initial Job
				jobName := "probe-job-" + node.Name
				job := &batchv1.Job{
					ObjectMeta: metav1.ObjectMeta{
						Name:      jobName,
						Namespace: "aquaduct-system",
						Labels: map[string]string{
							"app": "aquaduct-probe",
						},
					},
					Spec: desired.Spec.JobTemplate.Spec,
				}
				logger.Info("Creating initial Job for probe", "node", node.Name, "job", jobName)
				return r.Create(ctx, job)
			},
			Update: func() error {
				logger.Info("Updating CronJob for probe", "node", node.Name)
				return r.Update(ctx, desired)
			},
			Delete: func() error { return r.Delete(ctx, desired) },
		})
		if err != nil && changed {
			return err
		}
	}

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AquaductBastionReconciler) SetupWithManager(mgr manager.Manager) error {
	r.EventRecorder = mgr.GetEventRecorderFor("aquaductbastion-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&aquaductv1alpha1.AquaductBastion{}).
		Owns(&appsv1.Deployment{}).
		Owns(&batchv1.CronJob{}).
		Owns(&batchv1.Job{}).
		Complete(r)
}

func int32Ptr(i int32) *int32 { return &i }
