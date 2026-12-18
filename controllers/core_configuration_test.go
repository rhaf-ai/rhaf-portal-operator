// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestRenderCoreConfigurationAndRotateReferencedKey(t *testing.T) {
	core := testCore()
	core.Spec.WanakuConfig = &rhafv1alpha1.RHAFPortalCoreWanakuConfigSpec{
		ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "source", Key: "wanaku"},
	}
	core.Spec.RhafConfig = &rhafv1alpha1.RHAFPortalCoreConfigSource{
		ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "source", Key: "rhaf"},
	}
	core.Spec.ProductCatalog = &rhafv1alpha1.RHAFPortalCoreConfigSource{
		ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "source", Key: "catalog"},
	}
	core.Spec.Env = []corev1.EnvVar{{
		Name: "TOKEN",
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "credential"}, Key: "token",
		}},
	}}
	source := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: "test"},
		Data: map[string]string{
			"rhaf":    "search: {max_results: 25}",
			"catalog": "products: [{id: inventory, displayName: Inventory}]",
			"wanaku": `namespaces: [{name: inventory, labels: {enabled: on, release: 2026-12-17}}]
bindings:
- id: token
  forward_id: inventory
  origin: https://Inventory.example.org
  mechanism: {type: bearer}
  secret_refs: ['env:TOKEN']
  allowed_purposes: [discovery, invocation]
  restrictions: {governedItems: [read]}
  cache: {max_ttl_seconds: 10}
`,
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "test"},
		Data:       map[string][]byte{"token": []byte("first-credential")},
	}
	hmac := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: configurationKeyName, Namespace: "test"},
		Data:       map[string][]byte{configurationKeyField: bytes.Repeat([]byte{1}, configurationKeySize)},
	}
	reconciler, kube := newCoreReconciler(t, source, secret, hmac)
	reader := &countConfigMapReads{Reader: kube}
	reconciler.APIReader = reader
	before := loadTestConfiguration(t, reconciler, core)
	if reader.count != 1 {
		t.Fatalf("read a shared ConfigMap %d times per configuration resolution, want 1", reader.count)
	}
	binding := before.Bindings["token"]
	if binding.ID != "token" || binding.ForwardID != "inventory" || binding.Origin != "https://inventory.example.org:443" ||
		binding.Mechanism.Type != "bearer" || !reflect.DeepEqual(binding.Restrictions.GovernedItems, []string{"read"}) ||
		binding.Cache.MaxTTLSeconds == nil || *binding.Cache.MaxTTLSeconds != 10 {
		t.Fatalf("unexpected binding: %+v", binding)
	}
	if len(before.Env) != 2 || !strings.HasPrefix(before.Env[1].Name, bindingEnvPrefix) ||
		!reflect.DeepEqual(before.Env[1].ValueFrom.SecretKeyRef, core.Spec.Env[0].ValueFrom.SecretKeyRef) ||
		!reflect.DeepEqual(binding.SecretRefs, []string{"env:" + before.Env[1].Name}) {
		t.Fatalf("unexpected binding environment configuration: %+v", before.Env)
	}
	if before.Files[rhafConfigFile] != `{"catalog":{"path":"catalog.json"},"search":{"max_results":25}}` ||
		before.Files[productCatalogFile] != `{"products":[{"id":"inventory","displayName":"Inventory"}]}` ||
		!strings.Contains(before.Files[wanakuConfigFile], `"labels":{"enabled":"on","release":"2026-12-17"}`) ||
		!strings.Contains(before.Files[wanakuConfigFile], `"default":{"audit_level":"basic","mode":"audit","no_match":"allow","on_failure":"allow"}`) ||
		!strings.Contains(before.Files[wanakuConfigFile], `"audit":{"capture_payloads":false,"include_default_redaction_rules":true,"ingestion_enabled":false}`) {
		t.Fatalf("unexpected rendered files: %+v", before.Files)
	}
	for _, file := range before.Files {
		if strings.Contains(file, "first-credential") {
			t.Fatal("rendered file contains the credential")
		}
	}

	secret = &corev1.Secret{}
	if err := kube.Get(t.Context(), client.ObjectKey{Name: "credential", Namespace: "test"}, secret); err != nil {
		t.Fatal(err)
	}
	secret.Data["unused"] = []byte("irrelevant")
	secret.Labels = map[string]string{"version": "2"}
	if err := kube.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	if afterMetadata := loadTestConfiguration(t, reconciler, core); !reflect.DeepEqual(before, afterMetadata) {
		t.Fatal("an unused Secret key or metadata changed the effective configuration")
	}
	secret.Data["token"] = []byte("rotated-credential")
	if err := kube.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	after := loadTestConfiguration(t, reconciler, core)
	if before.Revision == after.Revision || after.Bindings["token"].SecretRefs[0] == binding.SecretRefs[0] ||
		after.Bindings["token"].ID != binding.ID || after.Bindings["token"].ForwardID != binding.ForwardID {
		t.Fatal("rotating a credential must change revision and env reference while preserving binding and forward IDs")
	}
	if strings.Contains(after.Files[wanakuConfigFile], "rotated-credential") {
		t.Fatal("rendered configuration contains the rotated credential")
	}
	delete(secret.Data, "token")
	if err := kube.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	_, reason, message, err := reconciler.resolveCoreConfiguration(t.Context(), core)
	if err != nil || reason != reasonSecretKey || message != `Secret "credential" has no key "token"` {
		t.Fatalf("missing key reason = %q, message = %q, error = %v", reason, message, err)
	}
}

func TestRenderRHAFSettingsRejectsInvalidInput(t *testing.T) {
	core := testCore()
	core.Spec.RhafConfig = &rhafv1alpha1.RHAFPortalCoreConfigSource{
		ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "source", Key: "rhaf"},
	}
	for _, content := range []string{
		"search: {max_results: 0}",
		"search: {max_results: null}",
		"search: {max_results: 25.0}",
		"search: {max_results: 18446744073709551616}",
		"search: {max_results: 1, max_results: 2}",
		"search: {max_results: 1}\n---\nsearch: {max_results: 2}",
		"Search: {max_results: 10}",
		"search: {max_results: 10, unknown: 0}",
		"catalog: {path: /unmanaged/catalog.json}",
	} {
		config := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: "test"},
			Data:       map[string]string{"rhaf": content},
		}
		reconciler, _ := newCoreReconciler(t, config)
		_, reason, _, err := reconciler.resolveCoreConfiguration(t.Context(), core)
		if err != nil || reason != reasonInvalidConfig {
			t.Fatalf("configuration %q: reason = %q, error = %v", content, reason, err)
		}
	}
	config := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: "test"},
		Data:       map[string]string{"rhaf": "search: {max_results: 18446744073709551615}"},
	}
	reconciler, _ := newCoreReconciler(t, config)
	settings := loadTestConfiguration(t, reconciler, core)
	if got := settings.Files[rhafConfigFile]; got != `{"search":{"max_results":18446744073709551615}}` {
		t.Fatalf("u64 configuration changed when rendering: %s", got)
	}
}

type countConfigMapReads struct {
	client.Reader
	count int
}

func (r *countConfigMapReads) Get(ctx context.Context, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
	if _, ok := object.(*corev1.ConfigMap); ok {
		r.count++
	}
	return r.Reader.Get(ctx, key, object, options...)
}

func loadTestConfiguration(t *testing.T, reconciler *RHAFPortalCoreReconciler, core *rhafv1alpha1.RHAFPortalCore) coreConfiguration {
	t.Helper()
	config, reason, message, err := reconciler.resolveCoreConfiguration(t.Context(), core)
	if err != nil || reason != "" {
		t.Fatalf("load configuration: %s %s %v", reason, message, err)
	}

	return config
}

func TestRenderWanakuAuditPreservesIssueBaseline(t *testing.T) {
	for _, content := range []string{
		"audit: {capture_payloads: true}",
		"audit: {include_default_redaction_rules: false}",
		"audit: {capture_payloads: null}",
	} {
		core := testCore()
		core.Spec.WanakuConfig = &rhafv1alpha1.RHAFPortalCoreWanakuConfigSpec{
			ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "source", Key: "wanaku"},
		}
		config := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: "test"},
			Data:       map[string]string{"wanaku": content},
		}
		reconciler, _ := newCoreReconciler(t, config)
		_, reason, _, err := reconciler.resolveCoreConfiguration(t.Context(), core)
		if err != nil || reason != reasonInvalidConfig {
			t.Fatalf("configuration %q: reason = %q, error = %v", content, reason, err)
		}
	}
	core := testCore()
	core.Spec.Env = []corev1.EnvVar{{Name: "WANAKU_AUDIT_CAPTURE_PAYLOADS", Value: "true"}}
	reconciler, _ := newCoreReconciler(t)
	_, reason, _, err := reconciler.resolveCoreConfiguration(t.Context(), core)
	if err != nil || reason != reasonInvalidConfig {
		t.Fatalf("audit environment override: reason = %q, error = %v", reason, err)
	}
}

func TestRenderBindingsReportsInvalidAndDuplicateBindingsSeparately(t *testing.T) {
	const binding = `
  - id: %s
    forward_id: %[1]s
    origin: %s
    mechanism: {type: bearer}
    secret_refs: ['env:TOKEN']
    allowed_purposes: [discovery, invocation]`
	inputs := map[string]referencedSecret{"TOKEN": {
		selector: corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "credential"}, Key: "token"},
		data:     []byte("credential"),
	}}
	key := bytes.Repeat([]byte{1}, configurationKeySize)
	for name, test := range map[string]struct {
		bindings string
		message  string
	}{
		"unique bindings": {
			bindings: fmt.Sprintf(binding, "first", "https://first.example.org") +
				fmt.Sprintf(binding, "second", "https://second.example.org"),
		},
		"plain HTTP origin is invalid, not duplicate": {
			bindings: fmt.Sprintf(binding, "internal-test-q-mcp", "http://quarkus-mcp-server:8181/mcp") +
				fmt.Sprintf(binding, "second", "https://second.example.org"),
			message: `Invalid Wanaku binding id="internal-test-q-mcp" at index 0: binding origin must be an https URL with a host`,
		},
		"repeated id is duplicate": {
			bindings: fmt.Sprintf(binding, "same", "https://first.example.org") +
				fmt.Sprintf(binding, "same", "https://second.example.org"),
			message: `Duplicate Wanaku binding id="same" at index 1`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wanaku, err := parseConfiguration("bindings:" + test.bindings)
			if err != nil {
				t.Fatalf("parse configuration: %v", err)
			}
			rendered, _, err := renderBindings(context.Background(), wanaku, inputs, key)
			if test.message == "" {
				if err != nil || len(rendered) != 2 {
					t.Fatalf("renderBindings() = %d bindings, %v; want 2 bindings", len(rendered), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("renderBindings() error = %v; want %q", err, test.message)
			}
		})
	}
}
