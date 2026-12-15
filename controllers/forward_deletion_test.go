// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestFinalizeMCPServerRegistration(t *testing.T) {
	core := testCore()
	core.UID = "core-uid"
	core.Generation = 1
	setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionTrue, reasonAvailable, "Core is ready")
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: coreManagementServiceName, Namespace: "rhaf-system",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(core, rhafv1alpha1.GroupVersion.WithKind("RHAFPortalCore"))},
	}}
	mutateService(service, core, managementPortName, managementPort(core))
	now := metav1.Now()
	server := &rhafv1alpha1.RHAFMCPServer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "orders-mcp", Namespace: "orders", UID: "source-uid", DeletionTimestamp: &now,
			Finalizers: []string{finalizerName, "example.com/other"},
		},
		Spec: rhafv1alpha1.RHAFMCPServerSpec{Address: "http://orders-mcp/mcp", NamespaceBase: "orders"},
	}
	owned, err := desiredForward(server, core)
	if err != nil {
		t.Fatal(err)
	}
	unownedRecord := owned
	unownedRecord.Labels = forwardOwnerLabels(server, core)
	unownedRecord.Labels[operatorLabelPrefix+"source-uid"] = "previous-source-uid"
	marker := owned
	marker.Address = ""
	marker.Labels = map[string]string{}
	const registrationID = "registration"
	type step struct {
		method, suffix string
		status         int
		body           string
	}
	get := func(record rhaf.ForwardRequest, state, id string) step {
		return step{http.MethodGet, "/" + server.Name, http.StatusOK, forwardResponse(t, record, state, id)}
	}
	deleteResponse := func(status int, state, id string) step {
		return step{http.MethodDelete, "/" + server.Name, status, forwardResponse(t, owned, state, id)}
	}
	active := get(owned, rhaf.StateActive, registrationID)
	completed := deleteResponse(http.StatusOK, rhaf.StateDeleted, registrationID)
	pending := deleteResponse(http.StatusAccepted, rhaf.StateDeleting, registrationID)
	markerRead := get(marker, rhaf.StateDeleting, registrationID)
	const coreMissing = `{"data":null,"error":"forward registration not found"}`
	absent := step{http.MethodGet, "", http.StatusOK, `{"data":[],"error":null}`}
	missingRead := step{http.MethodGet, "/" + server.Name, http.StatusNotFound, coreMissing}
	missingDelete := step{http.MethodDelete, "/" + server.Name, http.StatusNotFound, coreMissing}
	for _, tt := range []struct {
		name        string
		steps       []step
		reason      string
		wantError   bool
		unavailable bool
		otherCore   bool
		retry       bool
		pruned      bool
	}{
		{name: "owned cleanup", steps: []step{active, completed}},
		{name: "read a completion record", steps: []step{get(owned, rhaf.StateDeleted, registrationID)}},
		{name: "confirmed absent on read", steps: []step{missingRead, absent}},
		{name: "confirmed absent on delete", steps: []step{active, missingDelete, absent}},
		{name: "pending cleanup", steps: []step{active, pending}, reason: reasonDeletionPending},
		{name: "resume pending marker", retry: true, steps: []step{active, pending, markerRead, completed}},
		{name: "retry after a lost response", retry: true, steps: []step{
			active, {http.MethodDelete, "/" + server.Name, 0, ""}, missingRead, absent,
		}},
		{name: "Core unavailable", unavailable: true, reason: reasonCoreUnavailable},
		{name: "Core installation changed", otherCore: true, reason: reasonDeletionConflict},
		{name: "same name different source", steps: []step{get(unownedRecord, rhaf.StateActive, registrationID)}, reason: reasonDeletionConflict},
		{name: "unproven marker", steps: []step{markerRead}, reason: reasonDeletionConflict},
		{name: "cleanup identity was not saved", steps: []step{active}, reason: reasonDeletionFailed, wantError: true, pruned: true},
		{name: "registration changed during cleanup", retry: true, steps: []step{active, pending, get(owned, rhaf.StateActive, "different")}, reason: reasonDeletionConflict},
		{name: "wrong completion identity", steps: []step{active, deleteResponse(http.StatusOK, rhaf.StateDeleted, "different")}, reason: reasonDeletionFailed, wantError: true},
		{name: "fallback 404", steps: []step{active, {http.MethodDelete, "/" + server.Name, http.StatusNotFound, `{"data":null,"error":"Not Found"}`}}, reason: reasonDeletionFailed, wantError: true},
		{name: "persistence error", steps: []step{active, {http.MethodDelete, "/" + server.Name, http.StatusInternalServerError, ""}}, reason: reasonDeletionFailed, wantError: true},
		{name: "persistence timeout", steps: []step{active, {http.MethodDelete, "/" + server.Name, http.StatusGatewayTimeout, ""}}, reason: reasonDeletionFailed, wantError: true},
		{name: "transport timeout", steps: []step{active, {http.MethodDelete, "/" + server.Name, 0, ""}}, reason: reasonDeletionFailed, wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deleting := server.DeepCopy()
			if tt.otherCore {
				deleting.Status.CleanupRegistration = &rhafv1alpha1.CleanupRegistration{CoreUID: "previous", RegistrationID: registrationID}
			}
			key := client.ObjectKeyFromObject(deleting)
			builder := fake.NewClientBuilder().WithScheme(coreTestScheme(t)).WithStatusSubresource(deleting).WithObjects(deleting)
			if !tt.unavailable {
				builder.WithObjects(core, service)
			}
			if tt.pruned {
				builder.WithInterceptorFuncs(interceptor.Funcs{SubResourcePatch: func(
					ctx context.Context, kube client.Client, subResource string, object client.Object, patch client.Patch, opts ...client.SubResourcePatchOption,
				) error {
					if object.(*rhafv1alpha1.RHAFMCPServer).Status.CleanupRegistration != nil {
						return nil
					}

					return kube.SubResource(subResource).Patch(ctx, object, patch, opts...)
				}})
			}
			kube := builder.Build()
			calls := 0
			reconciler := &RHAFMCPServerReconciler{
				Client: kube, APIReader: kube, WorkloadNamespace: service.Namespace,
				HTTPClient: &http.Client{Transport: lifecycleRoundTripper(func(req *http.Request) (*http.Response, error) {
					if calls >= len(tt.steps) {
						t.Fatalf("unexpected Core request %s %s", req.Method, req.URL.Path)
					}
					expected := tt.steps[calls]
					calls++
					if path := "/api/rhaf/v1/forwards" + expected.suffix; req.Method != expected.method || req.URL.Path != path {
						t.Fatalf("request = %s %s, want %s %s", req.Method, req.URL.Path, expected.method, path)
					}
					if req.Method == http.MethodDelete {
						saved := &rhafv1alpha1.RHAFMCPServer{}
						if err := kube.Get(t.Context(), key, saved); err != nil {
							t.Fatal(err)
						}
						want := (rhafv1alpha1.CleanupRegistration{CoreUID: core.UID, RegistrationID: registrationID})
						if saved.Status.CleanupRegistration == nil || *saved.Status.CleanupRegistration != want ||
							!slices.Contains(saved.Finalizers, finalizerName) {
							t.Fatalf("cleanup identity and finalizer were not persisted before DELETE: %+v", saved)
						}
					}
					if expected.status == 0 {
						return nil, context.DeadlineExceeded
					}

					return &http.Response{StatusCode: expected.status, Body: io.NopCloser(strings.NewReader(expected.body))}, nil
				})},
			}
			request := requestFor(deleting)
			if tt.retry {
				result, err := reconciler.Reconcile(t.Context(), request)
				if calls != 2 || (err == nil && result.RequeueAfter == 0) {
					t.Fatalf("first attempt = %+v, %v with %d requests, want a retry after two requests", result, err, calls)
				}
			}

			result, err := reconciler.Reconcile(t.Context(), request)
			if (err != nil) != tt.wantError || calls != len(tt.steps) || (result.RequeueAfter > 0) != (tt.reason != "" && !tt.wantError) {
				t.Fatalf("reconcile = %+v, %v with %d requests, want %d requests and error %t", result, err, calls, len(tt.steps), tt.wantError)
			}
			actual := &rhafv1alpha1.RHAFMCPServer{}
			if err := kube.Get(t.Context(), key, actual); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(actual.Finalizers, finalizerName) != (tt.reason != "") || !slices.Contains(actual.Finalizers, "example.com/other") {
				t.Fatalf("unexpected finalizers: %v", actual.Finalizers)
			}
			if tt.reason != "" {
				condition := meta.FindStatusCondition(actual.Status.Conditions, rhafv1alpha1.ConditionDeletionPending)
				if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != tt.reason {
					t.Fatalf("deletion condition = %+v, want True/%s", condition, tt.reason)
				}
			} else if tt.retry {
				condition := meta.FindStatusCondition(actual.Status.Conditions, rhafv1alpha1.ConditionDeletionPending)
				if condition == nil || condition.Status != metav1.ConditionFalse {
					t.Fatalf("deletion condition = %+v, want False after completion", condition)
				}
			}
		})
	}
}
