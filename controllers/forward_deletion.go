// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"fmt"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	reasonDeletionPending  = "CoreCleanupPending"
	reasonDeletionConflict = "CoreCleanupConflict"
	reasonDeletionFailed   = "CoreCleanupFailed"
)

func (r *RHAFMCPServerReconciler) finalizeRegistration(ctx context.Context, server *rhafv1alpha1.RHAFMCPServer) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(server, finalizerName) {
		return ctrl.Result{}, nil
	}

	reason, message, err := r.deleteRegistration(ctx, server)
	if reason == "" {
		ctrl.LoggerFrom(ctx).V(1).Info("Core forward cleanup is complete")
		if meta.FindStatusCondition(server.Status.Conditions, rhafv1alpha1.ConditionDeletionPending) != nil {
			if err := r.setCleanupCondition(ctx, server, metav1.ConditionFalse, "CoreCleanupComplete", "Core confirmed forward cleanup", nil); err != nil {
				return ctrl.Result{}, err
			}
		}

		return ctrl.Result{}, removeResourceFinalizer(ctx, r.Client, server)
	}

	cleanupValues := []any{"result", reason, "message", message}
	if err != nil {
		cleanupValues = append(cleanupValues, "error", err.Error())
	}
	ctrl.LoggerFrom(ctx).V(1).Info("Core forward cleanup is not complete", cleanupValues...)
	if patchErr := r.setCleanupCondition(ctx, server, metav1.ConditionTrue, reason, message, err); patchErr != nil || err != nil {
		return ctrl.Result{}, errors.Join(err, patchErr)
	}

	return ctrl.Result{RequeueAfter: unavailableRequeue}, nil
}

func (r *RHAFMCPServerReconciler) setCleanupCondition(
	ctx context.Context, server *rhafv1alpha1.RHAFMCPServer, status metav1.ConditionStatus, reason, message string, cause error,
) error {
	original := server.DeepCopy()
	if !meta.SetStatusCondition(&server.Status.Conditions, metav1.Condition{
		Type: rhafv1alpha1.ConditionDeletionPending, Status: status, Reason: reason, Message: message, ObservedGeneration: server.Generation,
	}) {
		return nil
	}
	if err := r.patchCleanupStatus(ctx, server, original); err != nil {
		return err
	}
	logConditionChanges(ctx, original.Status.Conditions, server.Status.Conditions, cause)

	return nil
}

func (r *RHAFMCPServerReconciler) deleteRegistration(ctx context.Context, server *rhafv1alpha1.RHAFMCPServer) (string, string, error) {
	core, serviceURL, err := r.readyCore(ctx)
	if err != nil || core == nil {
		if err == nil {
			ctrl.LoggerFrom(ctx).V(1).Info("Core management Service is not ready")
		}

		return reasonCoreUnavailable, "Waiting for the Core management Service to become ready", err
	}
	ctrl.LoggerFrom(ctx).V(1).Info("Resolved the Core management Service", "core", core.Name, "serviceURL", serviceURL)
	cleanup := server.Status.CleanupRegistration
	if cleanup != nil && cleanup.CoreUID != core.UID {
		return reasonDeletionConflict, "The Core management Service belongs to a different Core installation", nil
	}

	coreClient := rhaf.New(serviceURL, r.HTTPClient)
	current, err := coreClient.GetForDeletion(ctx, server.Name)
	if err != nil {
		return reasonDeletionFailed, "Could not confirm the Core forward state for deletion", err
	}
	if current == nil {
		return "", "", nil
	}
	if !ownsForwardForDeletion(server, core, current) {
		return reasonDeletionConflict, "The Core forward does not match the endpoint's owned registration", nil
	}
	if current.State == rhaf.StateDeleted {
		return "", "", nil
	}
	if cleanup == nil {
		identity := rhafv1alpha1.CleanupRegistration{CoreUID: core.UID, RegistrationID: current.RegistrationID}
		if err := r.recordCleanupRegistration(ctx, server, identity); err != nil {
			return reasonDeletionFailed, "Could not record the owned registration before cleanup", err
		}
	}

	completed, err := coreClient.Delete(ctx, current)
	if err != nil {
		return reasonDeletionFailed, "Core did not confirm deletion of the owned registration", err
	}
	if !completed {
		return reasonDeletionPending, "Waiting for Core to complete forward cleanup", nil
	}

	return "", "", nil
}

func (r *RHAFMCPServerReconciler) recordCleanupRegistration(
	ctx context.Context, server *rhafv1alpha1.RHAFMCPServer, identity rhafv1alpha1.CleanupRegistration,
) error {
	// Record and verify the identity before Core can remove the forward and its labels.
	updated := server.DeepCopy()
	updated.Status.CleanupRegistration = &identity
	if err := r.patchCleanupStatus(ctx, updated, server); err != nil {
		return err
	}
	saved := &rhafv1alpha1.RHAFMCPServer{}
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(server), saved); err != nil {
		return fmt.Errorf("read saved cleanup identity: %w", err)
	}
	if saved.UID != server.UID || !controllerutil.ContainsFinalizer(saved, finalizerName) ||
		saved.Status.CleanupRegistration == nil || *saved.Status.CleanupRegistration != identity {
		return errors.New("endpoint no longer holds the finalizer and verified cleanup identity")
	}
	*server = *saved

	return nil
}

func ownsForwardForDeletion(server *rhafv1alpha1.RHAFMCPServer, core *rhafv1alpha1.RHAFPortalCore, forward *rhaf.Forward) bool {
	if cleanup := server.Status.CleanupRegistration; cleanup != nil {
		if cleanup.RegistrationID != forward.RegistrationID {
			return false
		}
		// A persisted deletion marker can outlive the forward that carried the source labels.
		if len(forward.Labels) == 0 && (forward.State == rhaf.StateDeleting || forward.State == rhaf.StateDeleted) {
			return true
		}
	}
	for key, value := range forwardOwnerLabels(server, core) {
		if forward.Labels[key] != value {
			return false
		}
	}

	return true
}

func (r *RHAFMCPServerReconciler) patchCleanupStatus(ctx context.Context, server, original *rhafv1alpha1.RHAFMCPServer) error {
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, server, patch); err != nil {
		return fmt.Errorf("update forward cleanup status: %w", err)
	}

	return nil
}
