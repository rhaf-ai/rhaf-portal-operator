// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// RHAFMCPServerReconciler reconciles a RHAFMCPServer resource.
type RHAFMCPServerReconciler struct {
	client.Client

	APIReader         client.Reader
	WorkloadNamespace string
	HTTPClient        *http.Client
}

// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafmcpservers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafmcpservers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafmcpservers/finalizers,verbs=update

// Reconcile maintains the finalizer and applies the declared Core registration.
func (r *RHAFMCPServerReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	server := &rhafv1alpha1.RHAFMCPServer{}
	if err := r.Get(ctx, request.NamespacedName, server); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	start := time.Now()
	logger := ctrl.LoggerFrom(ctx).WithValues("generation", server.Generation)
	ctx = ctrl.LoggerInto(ctx, logger)
	logger.V(1).Info("Reconciling RHAFMCPServer", "observedGeneration", server.Status.ObservedGeneration,
		"deleting", !server.DeletionTimestamp.IsZero())

	result, err := r.reconcileServer(ctx, server)
	values := []any{"duration", time.Since(start).Round(time.Millisecond), "requeueAfter", result.RequeueAfter}
	if err != nil {
		values = append(values, "error", err.Error())
	}
	logger.V(1).Info("Finished reconciling RHAFMCPServer", values...)

	return result, err
}

func (r *RHAFMCPServerReconciler) reconcileServer(ctx context.Context, server *rhafv1alpha1.RHAFMCPServer) (ctrl.Result, error) {
	if !server.DeletionTimestamp.IsZero() {
		return r.finalizeRegistration(ctx, server)
	}
	if err := reconcileResourceMetadata(ctx, r.Client, server); err != nil {
		return ctrl.Result{}, err
	}

	reason, message, registrationErr := r.reconcileRegistration(ctx, server)
	registrationValues := []any{"result", reason, "message", message}
	if registrationErr != nil {
		registrationValues = append(registrationValues, "error", registrationErr.Error())
	}
	ctrl.LoggerFrom(ctx).V(1).Info("Reconciled Core registration", registrationValues...)
	original := server.DeepCopy()
	conditionStatus := metav1.ConditionFalse
	if reason == reasonRegistered {
		conditionStatus = metav1.ConditionTrue
	}
	changed := meta.SetStatusCondition(&server.Status.Conditions, metav1.Condition{
		Type: rhafv1alpha1.ConditionRegistered, Status: conditionStatus, Reason: reason, Message: message,
		ObservedGeneration: server.Generation,
	})
	if changed || server.Status.ObservedGeneration != server.Generation {
		server.Status.ObservedGeneration = server.Generation
		patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
		if err := r.Status().Patch(ctx, server, patch); err != nil {
			return ctrl.Result{}, errors.Join(registrationErr, fmt.Errorf("update registration status: %w", err))
		}
		logConditionChanges(ctx, original.Status.Conditions, server.Status.Conditions, registrationErr)
	}
	if (reason == reasonCoreUnavailable || reason == reasonWaitingForBindings) && registrationErr == nil {
		return ctrl.Result{RequeueAfter: unavailableRequeue}, nil
	}

	if reason == reasonInvalidDeclaration {
		return ctrl.Result{}, nil
	}

	return ctrl.Result{}, registrationErr
}

// SetupWithManager registers the controller with the manager.
func (r *RHAFMCPServerReconciler) SetupWithManager(manager ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(manager).
		For(&rhafv1alpha1.RHAFMCPServer{}).
		Watches(&rhafv1alpha1.RHAFPortalCore{}, handler.EnqueueRequestsFromMapFunc(r.requestsForMCPServers)).
		Complete(r)
}

func (r *RHAFMCPServerReconciler) reconcileRegistration(ctx context.Context, server *rhafv1alpha1.RHAFMCPServer) (string, string, error) {
	logger := ctrl.LoggerFrom(ctx)
	core, serviceURL, err := r.readyCore(ctx)
	if err != nil {
		return reasonCoreUnavailable, "Could not resolve the Core management Service", err
	}
	if core == nil {
		logger.V(1).Info("Core management Service is not ready")

		return reasonCoreUnavailable, "Waiting for the Core management Service to become ready", nil
	}
	logger.V(1).Info("Resolved the Core management Service", "core", core.Name, "serviceURL", serviceURL)
	mcpSrvforwardReq, err := desiredForward(server, core)
	if err != nil {
		return reasonInvalidDeclaration, err.Error(), err
	}

	coreClient := rhaf.New(serviceURL, r.HTTPClient)

	return reconcileForward(ctx, coreClient, mcpSrvforwardReq, func() (string, error) {
		return r.verifyRegistrationBindings(ctx, core, coreClient, mcpSrvforwardReq)
	})
}

func (r *RHAFMCPServerReconciler) verifyRegistrationBindings(
	ctx context.Context,
	core *rhafv1alpha1.RHAFPortalCore,
	coreClient *rhaf.Client,
	mcpSrvForwardReq rhaf.ForwardRequest,
) (string, error) {
	condition := meta.FindStatusCondition(core.Status.Conditions, rhafv1alpha1.ConditionConfigValid)
	applied := core.Status.AppliedConfigRevision
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.ObservedGeneration != core.Generation ||
		applied == "" || applied != core.Status.ConfigRevision {
		return "Waiting for Core to apply its desired configuration", nil
	}

	// A referenced object can change without advancing the Core custom resource
	// generation. Check the current inputs before issuing a registration write.
	resolver := &RHAFPortalCoreReconciler{Client: r.Client, APIReader: r.APIReader, WorkloadNamespace: r.WorkloadNamespace}
	wnakuConf, reason, _, err := resolver.resolveCoreConfiguration(ctx, core)
	if err != nil {
		return "Could not resolve the desired Core configuration", err
	}
	if reason != "" || wnakuConf.Revision != applied {
		return "Waiting for Core to apply its desired configuration", nil
	}

	allowedPurposeRaw := []struct{ id, purpose string }{
		{mcpSrvForwardReq.CredentialBindings.Discovery, "discovery"},
		{mcpSrvForwardReq.CredentialBindings.Invocation, "invocation"},
	}
	for _, allowedPurpose := range allowedPurposeRaw {
		if allowedPurpose.id == "" {
			continue
		}
		wanakuBinding, ok := wnakuConf.Bindings[allowedPurpose.id]
		if !ok {
			return fmt.Sprintf("Credential binding id=%q set in RHAFMCPServer not found in wanaku bindings", allowedPurpose.id), nil
		}
		if wanakuBinding.ForwardID != mcpSrvForwardReq.Name {
			return fmt.Sprintf("RHAFMCPServer name=%q and forward_id=%q (bindings in wanaku configuration) must be equal.", mcpSrvForwardReq.Name, wanakuBinding.ForwardID), nil
		}
		if !slices.Contains(wanakuBinding.AllowedPurposes, allowedPurpose.purpose) {
			return fmt.Sprintf("Purpose=%q set credentialBindings of RHAFMCPServer %q not allowed in it's corresponding binding in wanaku", allowedPurpose.purpose, mcpSrvForwardReq.Name), nil
		}
	}
	for i, selection := range allowedPurposeRaw {
		if selection.id == "" || i > 0 && selection.id == allowedPurposeRaw[0].id {
			continue
		}
		actual, err := coreClient.GetBinding(ctx, selection.id)
		if err != nil {
			return "Could not verify the configured Core credential binding", err
		}
		expected := wnakuConf.Bindings[selection.id]
		if !expected.Matches(actual) {
			return fmt.Sprintf("Waiting for Core to load configured binding %q", selection.id), nil
		}
	}

	return "", nil
}

// readyCore uses the management Service owner to select the active installation
// and to keep the registration's Core UID tied to the Service receiving it.
func (r *RHAFMCPServerReconciler) readyCore(ctx context.Context) (*rhafv1alpha1.RHAFPortalCore, string, error) {
	service := &corev1.Service{}
	key := client.ObjectKey{Namespace: r.WorkloadNamespace, Name: coreManagementServiceName}
	if err := r.APIReader.Get(ctx, key, service); err != nil {
		return nil, "", client.IgnoreNotFound(err)
	}
	owner := metav1.GetControllerOf(service)
	if owner == nil || owner.Kind != "RHAFPortalCore" || owner.APIVersion != rhafv1alpha1.GroupVersion.String() ||
		owner.UID == "" || !service.DeletionTimestamp.IsZero() || service.Spec.Type != corev1.ServiceTypeClusterIP {
		return nil, "", nil
	}

	core := &rhafv1alpha1.RHAFPortalCore{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: owner.Name}, core); err != nil {
		return nil, "", client.IgnoreNotFound(err)
	}
	available := meta.FindStatusCondition(core.Status.Conditions, rhafv1alpha1.ConditionCoreAvailable)
	if core.UID != owner.UID || !core.DeletionTimestamp.IsZero() || available == nil ||
		available.Status != metav1.ConditionTrue || available.ObservedGeneration != core.Generation {
		return nil, "", nil
	}
	for _, port := range service.Spec.Ports {
		if port.Name == managementPortName && port.Port == managementPort(core) {
			host := service.Name + "." + service.Namespace + ".svc"

			return core, "http://" + net.JoinHostPort(host, strconv.Itoa(int(port.Port))), nil
		}
	}

	return nil, "", nil
}

func (r *RHAFMCPServerReconciler) requestsForMCPServers(ctx context.Context, _ client.Object) []reconcile.Request {
	servers := &rhafv1alpha1.RHAFMCPServerList{}
	if err := r.List(ctx, servers); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list MCP servers for Core event")

		return nil
	}

	requests := make([]reconcile.Request, 0, len(servers.Items))
	for i := range servers.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&servers.Items[i])})
	}

	return requests
}
