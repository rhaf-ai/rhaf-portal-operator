// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

// Command rhaf-portal-operator runs the RHAF Portal Operator.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/controllers"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func main() {
	var metricsAddress string
	var probeAddress string
	flag.StringVar(&metricsAddress, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddress, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.Parse()

	namespace := os.Getenv("POD_NAMESPACE")
	if namespace == "" {
		must(errors.New("POD_NAMESPACE must contain the operator pod namespace"))
	}

	logger, err := newLogger(os.Getenv, os.Stderr)
	must(err)
	ctrl.SetLogger(logger)
	scheme := runtime.NewScheme()
	must(clientgoscheme.AddToScheme(scheme))
	must(rhafv1alpha1.AddToScheme(scheme))

	config, err := ctrl.GetConfig()
	must(err)
	workloadCache := cache.ByObject{Namespaces: map[string]cache.Config{namespace: {}}}
	options := ctrl.Options{
		Scheme:                     scheme,
		LeaderElection:             true,
		LeaderElectionID:           "rhaf-portal-operator",
		LeaderElectionResourceLock: "leases",
		LeaderElectionLabels:       controllers.OperatorLabels(),
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&appsv1.Deployment{}:            workloadCache,
			&corev1.Service{}:               workloadCache,
			&corev1.PersistentVolumeClaim{}: workloadCache,
			&corev1.ConfigMap{}:             workloadCache,
			&corev1.Secret{}:                workloadCache,
			&networkingv1.Ingress{}:         workloadCache,
		}},
		Metrics:                metricsserver.Options{BindAddress: metricsAddress},
		HealthProbeBindAddress: probeAddress,
	}
	manager, err := ctrl.NewManager(config, options)
	must(err)

	must((&controllers.RHAFPortalCoreReconciler{
		Client: manager.GetClient(), APIReader: manager.GetAPIReader(), WorkloadNamespace: namespace,
	}).SetupWithManager(manager))
	must((&controllers.RHAFMCPServerReconciler{
		Client: manager.GetClient(), APIReader: manager.GetAPIReader(), WorkloadNamespace: namespace,
	}).SetupWithManager(manager))
	must(manager.AddHealthzCheck("healthz", healthz.Ping))
	must(manager.AddReadyzCheck("leader", func(_ *http.Request) error {
		select {
		case <-manager.Elected():
			return nil
		default:
			return errors.New("waiting for the operator Lease")
		}
	}))

	if err := manager.Start(ctrl.SetupSignalHandler()); err != nil {
		fmt.Fprintf(os.Stderr, "run manager: %v\n", err)
		os.Exit(1)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
