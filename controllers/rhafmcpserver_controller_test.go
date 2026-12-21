// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func TestMCPServerReportsMissingCore(t *testing.T) {
	server := &rhafv1alpha1.RHAFMCPServer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kafka-dev-mcp", Namespace: "kafka-dev-environment", UID: "server-uid", Generation: 1,
		},
		Spec: rhafv1alpha1.RHAFMCPServerSpec{
			Address: "http://kafka-mcp.kafka-dev.svc:8080/mcp", NamespaceBase: "kafka-dev",
		},
	}
	kubeClient := fake.NewClientBuilder().WithScheme(coreTestScheme(t)).WithObjects(server).
		WithStatusSubresource(server).Build()
	reconciler := &RHAFMCPServerReconciler{Client: kubeClient, APIReader: kubeClient}
	if _, err := reconciler.Reconcile(t.Context(), requestFor(server)); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(server), server); err != nil {
		t.Fatal(err)
	}
	condition := meta.FindStatusCondition(server.Status.Conditions, rhafv1alpha1.ConditionRegistered)
	if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != "CoreUnavailable" {
		t.Fatalf("Registered condition = %+v, want False/CoreUnavailable", condition)
	}
}

type lifecycleRoundTripper func(*http.Request) (*http.Response, error)

func (fn lifecycleRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestMCPServerLifecycle(t *testing.T) {
	const (
		address        = "http://kafka-mcp.kafka-dev.svc:8080/mcp"
		name           = "kafka-dev-mcp"
		base           = "kafka-dev"
		namespace      = "kafka-dev-environment"
		registrationID = "opaque-core-id"
	)
	owner := map[string]string{
		"rhaf.operator/core-uid": "core-uid", "rhaf.operator/source-uid": "server-uid",
		"rhaf.operator/source-kind": "RHAFMCPServer", "rhaf.operator/source-namespace": namespace,
		"rhaf.operator/source-name": name, "rhaf.operator/strategy": "explicit",
	}
	configured := rhaf.ForwardRequest{
		Name: name, Address: address, NamespaceBase: base, Labels: maps.Clone(owner),
	}
	configured.Labels["rhaf.portal/product-id"] = "kafka"
	stored := configured
	stored.Labels = maps.Clone(configured.Labels)
	stored.Labels["rhaf.internal/state"] = "core-owned"
	old := stored
	old.Address = "http://old.kafka-dev.svc:8080/mcp"
	oldBindings := stored
	oldBindings.CredentialBindings.Invocation = "different-token"
	oldLabels := stored
	oldLabels.Labels = maps.Clone(stored.Labels)
	oldLabels.Labels["previous-label"] = ""
	explicit := stored
	explicit.Labels = map[string]string{"rhaf.portal/product-id": "kafka"}
	previousSource := stored
	previousSource.Labels = maps.Clone(stored.Labels)
	previousSource.Labels["rhaf.operator/source-uid"] = "previous-uid"
	previousCore := stored
	previousCore.Labels = maps.Clone(stored.Labels)
	previousCore.Labels["rhaf.operator/core-uid"] = "previous-core-uid"
	otherBase := stored
	otherBase.NamespaceBase = "different"

	type step struct {
		method     string
		status     int
		body       string
		collection bool
	}
	read := func(forward rhaf.ForwardRequest) step {
		return step{http.MethodGet, http.StatusOK, forwardResponse(t, forward, "active", registrationID), false}
	}
	write := func(method string, status int) step {
		return step{method, status, forwardResponse(t, stored, "active", registrationID), false}
	}
	missing := step{http.MethodGet, http.StatusNotFound, `{"data":null,"error":"forward not found"}`, false}
	readOriginal := step{http.MethodGet, http.StatusOK, forwardResponse(t, old, "active", "original-core-id"), false}
	created := write(http.MethodPost, http.StatusCreated)
	replaced := write(http.MethodPut, http.StatusOK)
	conflict := step{http.MethodPost, http.StatusConflict, `{"data":null,"error":"conflict"}`, false}
	failed := step{http.MethodPut, http.StatusBadGateway, `{"data":null,"error":"discovery failed"}`, false}
	cleanup := stored
	cleanup.Labels = map[string]string{}
	accepted := step{http.MethodPost, http.StatusAccepted, forwardResponse(t, cleanup, "failedRegistrationCleanup", registrationID), false}
	pending := step{http.MethodGet, http.StatusOK, forwardResponse(t, cleanup, "failedRegistrationCleanup", registrationID), false}
	timeout := step{http.MethodPut, 0, "", false}
	routeMissing := step{http.MethodGet, http.StatusNotFound, "not found", false}
	emptyCollection := step{http.MethodGet, http.StatusOK, `{"data":[],"error":null}`, true}
	listed := step{http.MethodGet, http.StatusOK, `{"data":[{"name":"other"},{"name":"kafka-dev-mcp"}],"error":null}`, true}
	liveFallback := step{http.MethodGet, http.StatusNotFound, `{"data":null,"error":"Not Found"}`, false}
	liveFallbackCollection := liveFallback
	liveFallbackCollection.collection = true

	tests := []struct {
		name   string
		steps  []step
		reason string
		retry  bool
	}{
		{"create", []step{missing, emptyCollection, created}, reasonRegistered, false},
		{"collection contains requested forward", []step{missing, listed}, reasonRegistrationFailed, true},
		{"no rediscovery for unchanged unavailable endpoint", []step{read(stored)}, reasonRegistered, false},
		{"address drift", []step{read(old), replaced}, reasonRegistered, false},
		{"binding drift", []step{read(oldBindings), replaced}, reasonRegistered, false},
		{"user label drift", []step{read(oldLabels), replaced}, reasonRegistered, false},
		{"explicit registration", []step{read(explicit), replaced}, reasonRegistered, false},
		{"previous endpoint resource", []step{read(previousSource), replaced}, reasonRegistered, false},
		{"previous Core installation", []step{read(previousCore), replaced}, reasonRegistered, false},
		{"immutable base", []step{read(otherBase)}, reasonImmutableNamespaceBase, false},
		{"create conflict, desired state already present", []step{missing, emptyCollection, conflict, read(stored)}, reasonRegistered, false},
		{"create conflict, different owner", []step{missing, emptyCollection, conflict, read(explicit)}, reasonRegistrationConflict, true},
		{"create conflict, same owner with drift", []step{missing, emptyCollection, conflict, read(old)}, reasonRegistrationConflict, true},
		{"create conflict, reserved base", []step{missing, emptyCollection, conflict, missing, emptyCollection}, reasonRegistrationConflict, true},
		{"creation cleanup", []step{missing, emptyCollection, accepted, pending}, reasonRegistrationPending, true},
		{"failed replacement preserves prior config", []step{read(old), failed, read(old)}, reasonReplacementFailed, true},
		{"replacement response lost after commit", []step{read(old), timeout, read(stored)}, reasonRegistered, false},
		{"new registration matches after lost response", []step{readOriginal, timeout, read(stored)}, reasonRegistered, false},
		{"new registration differs after lost response", []step{readOriginal, timeout, read(old)}, reasonReplacementFailed, true},
		{"replacement response lost before commit", []step{read(old), timeout, read(old)}, reasonReplacementFailed, true},
		{"unrelated missing route", []step{routeMissing}, reasonRegistrationFailed, true},
		{"live Core fallback must not trigger create", []step{liveFallback, liveFallbackCollection}, reasonRegistrationFailed, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := &rhafv1alpha1.RHAFMCPServer{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: "server-uid", Generation: 2},
				Spec: rhafv1alpha1.RHAFMCPServerSpec{
					Address: address, NamespaceBase: base, Labels: map[string]string{"rhaf.portal/product-id": "kafka"},
				},
			}
			core := testCore()
			core.UID = "core-uid"
			core.Generation = 3
			core.Spec.Management.Port = 9090
			setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionTrue, reasonAvailable, "Core is ready")
			service := &corev1.Service{}
			service.Name, service.Namespace = coreManagementServiceName, "rhaf-system"
			service.OwnerReferences = []metav1.OwnerReference{
				*metav1.NewControllerRef(core, rhafv1alpha1.GroupVersion.WithKind("RHAFPortalCore")),
			}
			mutateService(service, core, managementPortName, managementPort(core))

			kubeClient := fake.NewClientBuilder().WithScheme(coreTestScheme(t)).
				WithObjects(server, core, service).WithStatusSubresource(server).Build()
			var calls []string
			httpClient := &http.Client{Transport: lifecycleRoundTripper(func(r *http.Request) (*http.Response, error) {
				index := len(calls)
				calls = append(calls, r.Method)
				if index >= len(tt.steps) {
					t.Fatalf("unexpected Core request %s %s", r.Method, r.URL.Path)
				}
				expected := tt.steps[index]
				path := "/api/rhaf/v1/forwards"
				if r.Method != http.MethodPost && !expected.collection {
					path += "/" + name
				}
				if r.Method != expected.method || r.URL.String() != "http://rhaf-core-management.rhaf-system.svc:9090"+path {
					t.Fatalf("Core request %d = %s %s, want %s %s", index, r.Method, r.URL, expected.method, path)
				}
				if r.Method != http.MethodGet {
					saved := &rhafv1alpha1.RHAFMCPServer{}
					if err := kubeClient.Get(r.Context(), client.ObjectKeyFromObject(server), saved); err != nil {
						t.Fatal(err)
					}
					if !slices.Contains(saved.Finalizers, finalizerName) {
						t.Fatal("sent a registration request before persisting the finalizer")
					}
					var submitted rhaf.ForwardRequest
					if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
						t.Fatalf("decode request: %v", err)
					}
					got := &rhaf.Forward{ForwardRequest: submitted}
					if !configured.Matches(got) || !maps.Equal(configured.Labels, submitted.Labels) {
						t.Fatalf("write body = %+v, want %+v", submitted, configured)
					}
				}
				if expected.status == 0 {
					return nil, errors.New("simulated lost response")
				}

				return &http.Response{
					StatusCode: expected.status, Body: io.NopCloser(strings.NewReader(expected.body)),
					Header: http.Header{"Content-Type": {"application/json"}},
				}, nil
			})}
			controller := &RHAFMCPServerReconciler{
				Client: kubeClient, APIReader: kubeClient, WorkloadNamespace: service.Namespace, HTTPClient: httpClient,
			}
			result, err := controller.Reconcile(t.Context(), requestFor(server))
			wantMethods := make([]string, 0, len(tt.steps))
			for _, step := range tt.steps {
				wantMethods = append(wantMethods, step.method)
			}
			if !slices.Equal(calls, wantMethods) || (err != nil) != tt.retry || result.RequeueAfter != 0 {
				t.Fatalf("methods = %v, result = %+v, error = %v, want methods %v and retry via error = %v",
					calls, result, err, wantMethods, tt.retry)
			}

			if err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(server), server); err != nil {
				t.Fatal(err)
			}
			status := metav1.ConditionFalse
			if tt.reason == reasonRegistered {
				status = metav1.ConditionTrue
			}
			condition := meta.FindStatusCondition(server.Status.Conditions, rhafv1alpha1.ConditionRegistered)
			if condition == nil || condition.Status != status || condition.Reason != tt.reason ||
				condition.ObservedGeneration != server.Generation || server.Status.ObservedGeneration != server.Generation {
				t.Fatalf("status = %+v, want Registered %s/%s at generation %d", server.Status, status, tt.reason, server.Generation)
			}
		})
	}
}

func TestMCPServerChecksAppliedBindingsBeforeRegistration(t *testing.T) {
	const (
		namespace = "rhaf-system"
		bindingID = "inventory-token"
		forwardID = "inventory"
	)
	for _, tt := range []struct {
		name       string
		unapplied  bool
		rotated    bool
		undeclared bool
		mismatched bool
		existing   bool
		wantReads  int
		wantWrites int
	}{
		{name: "both purposes read the binding once", wantReads: 1, wantWrites: 1},
		{name: "deployment still serves previous revision", unapplied: true},
		{name: "secret changed before Core reconciled", rotated: true},
		{name: "binding absent from source", undeclared: true},
		{name: "Core still exposes previous binding definition", mismatched: true, wantReads: 1},
		{name: "existing unchanged registration needs no binding read", existing: true, unapplied: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			core := testCore()
			core.Spec.WanakuConfig = &rhafv1alpha1.RHAFPortalCoreWanakuConfigSpec{
				ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "source", Key: "wanaku"},
			}
			core.Spec.Env = []corev1.EnvVar{{
				Name: "INVENTORY_TOKEN",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "credentials"},
					Key:                  "token",
				}},
			}}
			source := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: namespace},
				Data: map[string]string{"wanaku": `bindings:
- id: inventory-token
  forwardId: inventory
  origin: https://inventory.example.org
  mechanism: {type: bearer}
  secretRefs: [env:INVENTORY_TOKEN]
  allowedPurposes: [discovery, invocation]
`},
			}
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "credentials", Namespace: namespace},
				Data:       map[string][]byte{"token": []byte("fixture-token")},
			}
			kubeClient := fake.NewClientBuilder().WithScheme(coreTestScheme(t)).WithObjects(source, secret).Build()
			resolver := &RHAFPortalCoreReconciler{Client: kubeClient, APIReader: kubeClient, WorkloadNamespace: namespace}
			configuration, reason, message, err := resolver.resolveCoreConfiguration(t.Context(), core)
			if err != nil || reason != "" {
				t.Fatalf("resolve Core configuration: %s %s %v", reason, message, err)
			}
			core.Status.ConfigRevision = configuration.Revision
			core.Status.AppliedConfigRevision = configuration.Revision
			setCondition(core, rhafv1alpha1.ConditionConfigValid, metav1.ConditionTrue, reasonValid, "Core config is valid")
			if tt.unapplied {
				core.Status.AppliedConfigRevision = "previous"
			}
			if tt.rotated {
				secret.Data["token"] = []byte("rotated-fixture-token")
				if err := kubeClient.Update(t.Context(), secret); err != nil {
					t.Fatal(err)
				}
			}
			mcpSrvForwardReq := rhaf.ForwardRequest{
				Name: forwardID, Address: "https://inventory.example.org/mcp", NamespaceBase: forwardID,
				Labels:             map[string]string{},
				CredentialBindings: rhaf.CredentialBindings{Discovery: bindingID, Invocation: bindingID},
			}
			if tt.undeclared {
				mcpSrvForwardReq.CredentialBindings.Invocation = "unknown"
			}
			live := configuration.Bindings[bindingID]
			if tt.mismatched {
				live.SecretRefs = []string{"env:OLD_REF"}
			}
			bindingResponse, err := json.Marshal(map[string]any{"data": live, "error": nil})
			if err != nil {
				t.Fatal(err)
			}
			var bindingReads, writes int
			coreClient := rhaf.New("http://core.test", &http.Client{Transport: lifecycleRoundTripper(func(req *http.Request) (*http.Response, error) {
				status, body := 0, ""
				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/api/rhaf/v1/forwards/"+forwardID:
					if tt.existing {
						status, body = http.StatusOK, forwardResponse(t, mcpSrvForwardReq, "active", "id")
					} else {
						status, body = http.StatusNotFound, `{"data":null,"error":"forward registration not found"}`
					}
				case req.Method == http.MethodGet && req.URL.Path == "/api/rhaf/v1/forwards":
					status, body = http.StatusOK, `{"data":[],"error":null}`
				case req.Method == http.MethodGet && req.URL.Path == "/api/v1/bindings/"+bindingID:
					bindingReads++
					status, body = http.StatusOK, string(bindingResponse)
				case req.Method == http.MethodPost && req.URL.Path == "/api/rhaf/v1/forwards":
					writes++
					status, body = http.StatusCreated, forwardResponse(t, mcpSrvForwardReq, "active", "id")
				default:
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
				}

				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})})
			controller := &RHAFMCPServerReconciler{Client: kubeClient, APIReader: kubeClient, WorkloadNamespace: namespace}
			got, message, err := reconcileForward(t.Context(), coreClient, mcpSrvForwardReq, func() (string, error) {
				return controller.verifyRegistrationBindings(t.Context(), core, coreClient, mcpSrvForwardReq)
			})
			want := reasonWaitingForBindings
			if tt.wantWrites > 0 || tt.existing {
				want = reasonRegistered
			}
			if err != nil || got != want || bindingReads != tt.wantReads || writes != tt.wantWrites {
				t.Fatalf("reason %s (%s), %d binding reads, %d writes, error %v, want %s, %d binding reads, %d writes",
					got, message, bindingReads, writes, err, want, tt.wantReads, tt.wantWrites)
			}
		})
	}
}

func forwardResponse(t *testing.T, config rhaf.ForwardRequest, state, registrationID string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"name": config.Name, "address": config.Address, "namespaceBase": config.NamespaceBase,
			"labels": config.Labels, "credentialBindings": config.CredentialBindings, "state": state,
			"available": false, "message": "Upstream is unavailable", "registrationId": registrationID,
			"conventionalNamespace": config.NamespaceBase + "-all", "progressiveNamespace": config.NamespaceBase + "-progressive",
		},
		"error": nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	return string(payload)
}

func TestMCPServerBindingCompatibility(t *testing.T) {
	for _, tt := range []struct {
		name           string
		nested         *rhafv1alpha1.CredentialBindings
		invocation     string
		wantInvocation string
		invalid        bool
	}{
		{name: "existing flat fields", invocation: "invoke", wantInvocation: "invoke"},
		{name: "complementary fields", nested: &rhafv1alpha1.CredentialBindings{Invocation: "invoke"}, wantInvocation: "invoke"},
		{name: "repeated identical fields", nested: &rhafv1alpha1.CredentialBindings{Discovery: "discover"}},
		{name: "conflicting fields", nested: &rhafv1alpha1.CredentialBindings{Discovery: "other"}, invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bindings, err := forwardBindings(rhafv1alpha1.RHAFMCPServerSpec{
				CredentialBindings: tt.nested, DiscoveryCredentialBindingID: "discover", InvocationCredentialBindingID: tt.invocation,
			})
			if (err != nil) != tt.invalid {
				t.Fatalf("binding validation error = %v, want invalid = %v", err, tt.invalid)
			}
			if !tt.invalid && (bindings.Discovery != "discover" || bindings.Invocation != tt.wantInvocation) {
				t.Fatalf("got bindings %+v, want discover/%s", bindings, tt.wantInvocation)
			}
		})
	}
}

func TestMCPServerReconcileLogsStartAndEnd(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deleting bool
		step     string
	}{
		{name: "registration", step: "Reconciled Core registration"},
		{name: "deletion", deleting: true, step: "Core forward cleanup is not complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &rhafv1alpha1.RHAFMCPServer{
				ObjectMeta: metav1.ObjectMeta{Name: "kafka-dev-mcp", Namespace: "kafka-dev-environment", Generation: 1},
				Spec:       rhafv1alpha1.RHAFMCPServerSpec{Address: "http://kafka-mcp.kafka-dev.svc:8080/mcp", NamespaceBase: "kafka-dev"},
			}
			if tc.deleting {
				now := metav1.Now()
				server.DeletionTimestamp = &now
				server.Finalizers = []string{finalizerName}
			}
			kubeClient := fake.NewClientBuilder().WithScheme(coreTestScheme(t)).WithObjects(server).
				WithStatusSubresource(server).Build()
			var buf bytes.Buffer
			ctx := ctrl.LoggerInto(t.Context(), zap.New(zap.WriteTo(&buf), zap.UseDevMode(true), zap.JSONEncoder()))
			reconciler := &RHAFMCPServerReconciler{Client: kubeClient, APIReader: kubeClient}
			if _, err := reconciler.Reconcile(ctx, requestFor(server)); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			var messages []string
			for _, entry := range readEntries(t, &buf) {
				messages = append(messages, entry.Msg)
			}
			want := []string{
				"Reconciling RHAFMCPServer",
				"Core management Service is not ready",
				tc.step,
				"Finished reconciling RHAFMCPServer",
			}
			var next int
			for _, message := range messages {
				if next < len(want) && message == want[next] {
					next++
				}
			}
			if next != len(want) || messages[0] != want[0] || messages[len(messages)-1] != want[len(want)-1] {
				t.Errorf("log messages = %q, want start, %q in order, and end", messages, want)
			}
		})
	}
}
