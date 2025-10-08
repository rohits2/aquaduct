// Package cmd for the Aquaduct operator manager.
// This manager initializes and starts the Kubernetes operator.
package cmd

import (
	"context"
	"fmt"
	"log"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	certmanager "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
	"aquaduct.dev/aquaduct/cmd/aquaductbastion"
	"aquaduct.dev/aquaduct/cmd/aquaductdomain"
	"aquaduct.dev/aquaduct/cmd/aquaducttunnel"
)

var ( // Scheme for the operator
	scheme = k8sruntime.NewScheme()
)

func init() {
	_ = aquaductv1alpha1.SchemeBuilder.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	_ = batchv1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = certmanager.AddToScheme(scheme)
}

func RunOperator() {
	fmt.Println("Starting Aquaduct operator...")

	// Set up logger
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))

	// Create a new manager
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: scheme,
	})
	if err != nil {
		log.Fatalf("Failed to create manager: %v", err)
	}

	// Ensure corev1 is added to the manager's scheme
	_ = corev1.AddToScheme(mgr.GetScheme())

	// Set up controllers for Aquaduct custom resources
	if err = (&aquaductdomain.AquaductDomainReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		log.Fatalf("unable to create controller %s: %v", "AquaductDomain", err)
	}

	if err = (&aquaducttunnel.AquaductTunnelReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		log.Fatalf("unable to create controller %s: %v", "AquaductTunnel", err)
	}

	abr := aquaductbastion.AquaductBastionReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}
	if err = (&abr).SetupWithManager(mgr); err != nil {
		log.Fatalf("unable to create controller %s: %v", "AquaductBastion", err)
	}
	go func() {
		for {
			err := abr.EnsureProbeCronJobs(context.Background(), ctrl.Log.WithName("aquaductbastion"))
			if err == nil {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
	}()

	log.Println("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Fatalf("Failed to start manager: %v", err)
	}

	log.Fatal("Operator stopped.")
}
