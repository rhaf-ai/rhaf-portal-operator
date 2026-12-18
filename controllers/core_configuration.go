// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
)

const (
	rhafConfigFile      = "rhaf.yaml"
	productCatalogFile  = "catalog.json"
	reasonInvalidConfig = "InvalidConfiguration"
	reasonSecretMissing = "SecretNotFound"
	reasonSecretKey     = "SecretKeyNotFound"
	bindingEnvPrefix    = "RHAF_BINDING_"
)

type coreConfiguration struct {
	Files    map[string]string
	Env      []corev1.EnvVar
	Revision string
	Bindings map[string]configuredBinding
}

type configuredBinding = rhaf.Binding

type configurationError struct {
	reason  string
	message string
	cause   error
}

func (e *configurationError) Error() string {
	if e.cause == nil {
		return e.message
	}

	return e.message + ": " + e.cause.Error()
}

func (e *configurationError) Unwrap() error { return e.cause }

func invalidConfig(message string) error {
	return invalidConfigCause(message, nil)
}

// invalidConfigCause keeps the underlying error, if any, so the condition message and the logs show it.
func invalidConfigCause(message string, cause error) error {
	return &configurationError{reasonInvalidConfig, message, cause}
}

// withCause adds a cause that can be nil when the failed check does not come from an error.
func withCause(message string, cause error) error {
	if cause == nil {
		return errors.New(message)
	}

	return fmt.Errorf("%s: %w", message, cause)
}

func (r *RHAFPortalCoreReconciler) resolveCoreConfiguration(
	ctx context.Context, core *rhafv1alpha1.RHAFPortalCore,
) (coreConfiguration, string, string, error) {
	config, err := r.loadCoreConfiguration(ctx, core)
	if invalid, ok := errors.AsType[*configurationError](err); ok {
		return coreConfiguration{}, invalid.reason, invalid.Error(), nil
	}

	return config, "", "", err
}

func (r *RHAFPortalCoreReconciler) loadCoreConfiguration(
	ctx context.Context, core *rhafv1alpha1.RHAFPortalCore,
) (coreConfiguration, error) {
	files, wanaku, err := r.configurationFiles(ctx, core)
	if err != nil {
		return coreConfiguration{}, err
	}
	portalCoreEnvs := coreEnvironment(core.Spec.Env)
	portalCoreEnvsSecretFrom, err := r.configurationSecrets(ctx, portalCoreEnvs)
	if err != nil {
		return coreConfiguration{}, err
	}
	logger := ctrl.LoggerFrom(ctx).V(traceVerbosity)
	for name, refSecret := range portalCoreEnvsSecretFrom {
		logger.Info("Core environment variable references a Secret key", "env", name,
			"secret", refSecret.selector.Name, "secretKey", refSecret.selector.Key)
	}
	var key []byte
	if len(portalCoreEnvsSecretFrom) > 0 {
		key, err = r.configurationHMACKey(ctx)
		if err != nil {
			return coreConfiguration{}, err
		}
	}
	bindings, aliases, err := renderBindings(ctx, wanaku, portalCoreEnvsSecretFrom, key)
	if err != nil {
		return coreConfiguration{}, err
	}
	portalCoreEnvs = append(portalCoreEnvs, aliases...)
	wanakuJSON, err := json.Marshal(wanaku)
	if err != nil {
		return coreConfiguration{}, invalidConfigCause("Invalid Wanaku configuration. Use JSON-compatible keys and values", err)
	}
	files[wanakuConfigFile] = string(wanakuJSON)

	// Raw credential bytes are passed only into HMAC. The pod annotation is a
	// digest over the resulting fingerprints and the non-secret pod inputs.
	fingerprints := make(map[string]string, len(portalCoreEnvsSecretFrom))
	for name, input := range portalCoreEnvsSecretFrom {
		fingerprints[name] = configHMAC(key, input.data)
	}
	payload, err := json.Marshal(struct {
		Files        map[string]string `json:"files"`
		Env          []corev1.EnvVar   `json:"env"`
		Fingerprints map[string]string `json:"fingerprints"`
	}{files, portalCoreEnvs, fingerprints})
	if err != nil {
		return coreConfiguration{}, fmt.Errorf("encode Core configuration revision: %w", err)
	}
	sum := sha256.Sum256(payload)

	return coreConfiguration{Files: files, Env: portalCoreEnvs, Revision: hex.EncodeToString(sum[:]), Bindings: bindings}, nil
}

func (r *RHAFPortalCoreReconciler) configurationFiles(
	ctx context.Context, core *rhafv1alpha1.RHAFPortalCore,
) (map[string]string, map[string]any, error) {
	wanaku := map[string]any{}
	inputs := make(map[string]*corev1.ConfigMap)
	if core.Spec.WanakuConfig != nil {
		content, err := r.readConfigMapKey(ctx, inputs, core.Spec.WanakuConfig.ConfigMapRef)
		if err != nil {
			return nil, nil, err
		}
		if wanaku, err = parseConfiguration(content); err != nil {
			return nil, nil, invalidConfigCause("Wanaku configuration must be a YAML mapping", err)
		}
	}
	if err := applyWanakuDefaults(wanaku); err != nil {
		return nil, nil, err
	}
	files, err := r.renderRHAFSettings(ctx, core, inputs)

	return files, wanaku, err
}

func (r *RHAFPortalCoreReconciler) readConfigMapKey(
	ctx context.Context, inputs map[string]*corev1.ConfigMap, reference rhafv1alpha1.ConfigMapKeyReference,
) (string, error) {
	configMap, cached := inputs[reference.Name]
	if !cached {
		configMap = &corev1.ConfigMap{}
		err := r.APIReader.Get(ctx, types.NamespacedName{Name: reference.Name, Namespace: r.WorkloadNamespace}, configMap)
		if apierrors.IsNotFound(err) {
			return "", &configurationError{reasonConfigMapNotFound, fmt.Sprintf("ConfigMap %q does not exist", reference.Name), nil}
		}
		if err != nil {
			return "", fmt.Errorf("get ConfigMap %q: %w", reference.Name, err)
		}
		inputs[reference.Name] = configMap
	}
	if configMap.Labels[renderedConfigurationLabel] == "true" {
		return "", invalidConfig(fmt.Sprintf("ConfigMap %q is generated by the operator and cannot be a configuration source", reference.Name))
	}
	if content, ok := configMap.Data[reference.Key]; ok {
		return content, nil
	}
	if content, ok := configMap.BinaryData[reference.Key]; ok {
		return string(content), nil
	}

	return "", &configurationError{reasonConfigMapKeyNotFound, fmt.Sprintf("ConfigMap %q has no key %q", reference.Name, reference.Key), nil}
}

func parseConfiguration(content string) (map[string]any, error) {
	decoder := yaml.NewDecoder(strings.NewReader(content))
	var node yaml.Node
	if err := decoder.Decode(&node); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, withCause("configuration must contain one YAML document", err)
	}
	// The Core files have no timestamp type. In particular Wanaku metadata
	// uses strings, and quoting an ISO date should not change the result.
	preserveTimestampStrings(&node)
	var raw any
	if err := node.Decode(&raw); err != nil {
		return nil, err
	}
	mapping, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("configuration must be a YAML mapping")
	}

	return mapping, nil
}

func preserveTimestampStrings(node *yaml.Node) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!timestamp" {
		node.Tag = "!!str"
	}
	for _, child := range node.Content {
		preserveTimestampStrings(child)
	}
}

func (r *RHAFPortalCoreReconciler) renderRHAFSettings(
	ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, inputs map[string]*corev1.ConfigMap,
) (map[string]string, error) {
	settings := map[string]any{}
	if core.Spec.RhafConfig != nil {
		content, err := r.readConfigMapKey(ctx, inputs, core.Spec.RhafConfig.ConfigMapRef)
		if err != nil {
			return nil, err
		}
		if settings, err = parseConfiguration(content); err != nil {
			return nil, invalidConfigCause("RHAF configuration must be a YAML mapping", err)
		}
		if err := validateRHAFSettings(settings); err != nil {
			return nil, err
		}
	}
	files := make(map[string]string, 3)
	if core.Spec.ProductCatalog != nil {
		content, err := r.readConfigMapKey(ctx, inputs, core.Spec.ProductCatalog.ConfigMapRef)
		if err != nil {
			return nil, err
		}
		catalog, err := renderProductCatalog(content)
		if err != nil {
			return nil, err
		}
		files[productCatalogFile] = catalog
		settings["catalog"] = map[string]string{"path": productCatalogFile}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode RHAF settings: %w", err)
	}
	files[rhafConfigFile] = string(data)

	return files, nil
}

func validateRHAFSettings(settings map[string]any) error {
	for key := range settings {
		switch key {
		case "catalog":
			return invalidConfig("Use spec.productCatalog to set the catalog")
		case "search":
		default:
			return invalidConfig("RHAF configuration contains an unsupported field")
		}
	}
	raw, set := settings["search"]
	if !set {
		return nil
	}
	search, valid := raw.(map[string]any)
	if !valid {
		return invalidConfig("RHAF search must be a mapping")
	}
	if len(search) == 0 {
		delete(settings, "search")

		return nil
	}
	limit, valid := positiveYAMLInteger(search["max_results"])
	if !valid || len(search) != 1 {
		return invalidConfig("RHAF search allows only the positive integer max_results")
	}
	// Explicit defaults and omitted settings have the same effect.
	if limit == 50 {
		delete(settings, "search")
	}

	return nil
}

func positiveYAMLInteger(raw any) (uint64, bool) {
	switch value := raw.(type) {
	case int:
		if value > 0 {
			return uint64(value), true
		}
	case int64:
		if value > 0 {
			return uint64(value), true
		}
	case uint64:
		return value, value > 0
	}

	return 0, false
}

type productCatalogSettings struct {
	Products []struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
		Links       []struct {
			Label string `json:"label"`
			URL   string `json:"url"`
		} `json:"links,omitempty"`
	} `json:"products"`
}

func renderProductCatalog(content string) (string, error) {
	input, err := parseConfiguration(content)
	if err != nil {
		return "", invalidConfigCause("Invalid product catalog. The products list is required", err)
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return "", invalidConfigCause("Invalid product catalog. Use JSON-compatible keys and values", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(inputJSON))
	decoder.DisallowUnknownFields()
	var catalog productCatalogSettings
	if err := decoder.Decode(&catalog); err != nil || catalog.Products == nil {
		return "", invalidConfigCause("Invalid product catalog. The products list is required", err)
	}
	ids := make(map[string]bool, len(catalog.Products))
	for i, product := range catalog.Products {
		if strings.TrimSpace(product.ID) == "" || strings.TrimSpace(product.DisplayName) == "" || ids[product.ID] {
			return "", invalidConfig(fmt.Sprintf("Product catalog entry %d must have a unique ID and a display name", i))
		}
		ids[product.ID] = true
		for j, link := range product.Links {
			u, err := url.Parse(link.URL)
			if err != nil || !validCatalogURL(u, link.URL) || strings.TrimSpace(link.Label) == "" {
				// Drop the url.Error wrapper: it contains the address, which can contain user information.
				return "", invalidConfigCause(fmt.Sprintf("Product catalog entry %d link %d must have a label and an absolute HTTP(S) URL", i, j), errors.Unwrap(err))
			}
		}
	}
	data, err := json.Marshal(catalog)
	if err != nil {
		return "", fmt.Errorf("encode product catalog: %w", err)
	}

	return string(data), nil
}

func validCatalogURL(u *url.URL, raw string) bool {
	return u.Hostname() != "" && u.User == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		!strings.ContainsAny(raw, " \\\t\r\n")
}

func applyWanakuDefaults(wanaku map[string]any) error {
	governance, err := configurationMapping(wanaku, "governance")
	if err != nil {
		return err
	}
	defaults, err := configurationMapping(governance, "default")
	if err != nil {
		return err
	}
	for name, value := range map[string]string{"mode": "audit", "no_match": "allow", "on_failure": "allow", "audit_level": "basic"} {
		if _, exists := defaults[name]; !exists {
			defaults[name] = value
		}
	}
	audit, err := configurationMapping(wanaku, "audit")
	if err != nil {
		return err
	}
	for name, value := range map[string]bool{"capture_payloads": false, "include_default_redaction_rules": true} {
		if configured, exists := audit[name]; exists && configured != value {
			return invalidConfig("Wanaku audit requires payload capture disabled and default redaction enabled")
		}
		audit[name] = value
	}
	if _, exists := audit["ingestion_enabled"]; !exists {
		audit["ingestion_enabled"] = false
	}

	return nil
}

func configurationMapping(parent map[string]any, name string) (map[string]any, error) {
	if value, ok := parent[name]; ok {
		mapping, mapped := value.(map[string]any)
		if !mapped {
			return nil, invalidConfig(fmt.Sprintf("Wanaku %s must be a mapping", name))
		}

		return mapping, nil
	}
	mapping := map[string]any{}
	parent[name] = mapping

	return mapping, nil
}

type referencedSecret struct {
	selector corev1.SecretKeySelector
	data     []byte
}

func (r *RHAFPortalCoreReconciler) configurationSecrets(
	ctx context.Context, envs []corev1.EnvVar,
) (map[string]referencedSecret, error) {
	portalCoreEnvs := make(map[string]referencedSecret)
	seen := make(map[string]bool, len(envs))
	secrets := make(map[string]*corev1.Secret)
	for _, entry := range envs {
		if seen[entry.Name] || strings.HasPrefix(entry.Name, bindingEnvPrefix) {
			return nil, invalidConfig("Core environment variable names must be unique and must not use the RHAF_BINDING_ prefix")
		}
		seen[entry.Name] = true
		if entry.Name == "WANAKU_AUDIT_CAPTURE_PAYLOADS" {
			return nil, invalidConfig("Core environment cannot override the Wanaku audit payload setting")
		}
		if entry.ValueFrom == nil || entry.ValueFrom.SecretKeyRef == nil {
			continue
		}
		reference := entry.ValueFrom.SecretKeyRef
		if reference.Name == configurationKeyName {
			return nil, invalidConfig(fmt.Sprintf("Cannot use the secret %q to project into portal-core", configurationKeyName))
		}
		secret, err := r.readConfigurationSecret(ctx, secrets, reference)
		if err != nil {
			return nil, err
		}
		if secret == nil {
			continue
		}
		data, exists := secret.Data[reference.Key]
		if !exists {
			if requiredSecretKey(reference) {
				return nil, &configurationError{reasonSecretKey, fmt.Sprintf("Secret %q has no key %q", reference.Name, reference.Key), nil}
			}

			continue
		}
		portalCoreEnvs[entry.Name] = referencedSecret{selector: *reference.DeepCopy(), data: data}
	}

	return portalCoreEnvs, nil
}

func requiredSecretKey(reference *corev1.SecretKeySelector) bool {
	return reference.Optional == nil || !*reference.Optional
}

func (r *RHAFPortalCoreReconciler) readConfigurationSecret(
	ctx context.Context, secrets map[string]*corev1.Secret, reference *corev1.SecretKeySelector,
) (*corev1.Secret, error) {
	secret, cached := secrets[reference.Name]
	if !cached {
		secret = &corev1.Secret{}
		err := r.APIReader.Get(ctx, types.NamespacedName{Name: reference.Name, Namespace: r.WorkloadNamespace}, secret)
		if apierrors.IsNotFound(err) {
			secret = nil
		} else if err != nil {
			return nil, fmt.Errorf("get Secret %q: %w", reference.Name, err)
		}
		secrets[reference.Name] = secret
	}
	if secret == nil && requiredSecretKey(reference) {
		return nil, &configurationError{reasonSecretMissing, fmt.Sprintf("Secret %q does not exist", reference.Name), nil}
	}

	return secret, nil
}

func configHMAC(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)

	return hex.EncodeToString(mac.Sum(nil))
}

func renderBindings(
	ctx context.Context, wanaku map[string]any, portalCoreEnvsSecretFrom map[string]referencedSecret, key []byte,
) (map[string]configuredBinding, []corev1.EnvVar, error) {
	bindings := map[string]configuredBinding{}
	var aliases []corev1.EnvVar
	bindingsRawSection, exists := wanaku["bindings"]
	if !exists {
		return bindings, aliases, nil
	}
	bindingsEntries, ok := bindingsRawSection.([]any)
	if !ok {
		return nil, nil, invalidConfig("Wanaku bindings must be a list")
	}
	for i, bindingEntry := range bindingsEntries {
		bindingItem, ok := bindingEntry.(map[string]any)
		if !ok {
			return nil, nil, invalidConfig(fmt.Sprintf("Wanaku binding %d must be a mapping", i))
		}
		id, _ := bindingItem["id"].(string)
		binding, err := parseConfiguredBinding(bindingItem)
		if !validBindingID(id) || err != nil {
			return nil, nil, invalidConfigCause(fmt.Sprintf("Invalid Wanaku binding id=%q at index %d", id, i), err)
		}
		if _, duplicate := bindings[id]; duplicate {
			return nil, nil, invalidConfig(fmt.Sprintf("Duplicate Wanaku binding id=%q at index %d", id, i))
		}
		var generated []corev1.EnvVar
		binding.SecretRefs, generated, err = bindingAliases(ctx, id, binding.SecretRefs, portalCoreEnvsSecretFrom, key)
		if err != nil {
			return nil, nil, invalidConfigCause(fmt.Sprintf("Wanaku binding %q must use env: references backed by required Secret keys in spec.env", id), err)
		}
		bindingItem["secretRefs"] = binding.SecretRefs
		bindingItem["origin"] = binding.Origin
		bindings[id] = binding
		aliases = append(aliases, generated...)
	}

	return bindings, aliases, nil
}

func validBindingID(id string) bool {
	return id != "" && id != "." && id != ".." && strings.IndexFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-_.~", r)
	}) == -1
}

func parseConfiguredBinding(item map[string]any) (configuredBinding, error) {
	if !normalizeBindingAliases(item, "forward_id", "forwardId") ||
		!normalizeBindingAliases(item, "allowed_purposes", "allowedPurposes") ||
		!normalizeBindingAliases(item, "secret_refs", "secretRefs") {
		return configuredBinding{}, errors.New("binding sets both the snake_case and camelCase form of a field")
	}
	if restrictions, ok := item["restrictions"].(map[string]any); ok {
		if !normalizeBindingAliases(restrictions, "governedItems", "governed_items") {
			return configuredBinding{}, errors.New("binding restrictions set both governedItems and governed_items")
		}
	}
	if cache, ok := item["cache"].(map[string]any); ok {
		if !normalizeBindingAliases(cache, "max_ttl_seconds", "maxTtlSeconds") {
			return configuredBinding{}, errors.New("binding cache sets both max_ttl_seconds and maxTtlSeconds")
		}
	}
	data, err := json.Marshal(item)
	if err != nil {
		return configuredBinding{}, fmt.Errorf("encode binding: %w", err)
	}
	var binding configuredBinding
	if err := json.Unmarshal(data, &binding); err != nil {
		return configuredBinding{}, fmt.Errorf("decode binding: %w", err)
	}
	if strings.TrimSpace(binding.ForwardID) == "" {
		return configuredBinding{}, errors.New("binding forward_id is required")
	}
	origin, err := normalizedHTTPSOrigin(binding.Origin)
	if err != nil {
		return configuredBinding{}, err
	}
	if !validBindingPurposes(binding.AllowedPurposes) {
		return configuredBinding{}, errors.New("binding allowed_purposes must contain only discovery or invocation")
	}
	if len(binding.SecretRefs) != bindingReferenceCount(item["mechanism"]) {
		return configuredBinding{}, errors.New("binding secret_refs count does not match the mechanism type")
	}
	binding.Origin = origin

	return binding, nil
}

func normalizeBindingAliases(object map[string]any, alias, canonical string) bool {
	value, exists := object[alias]
	if !exists {
		return true
	}
	if _, duplicate := object[canonical]; duplicate {
		return false
	}
	object[canonical] = value
	delete(object, alias)

	return true
}

func normalizedHTTPSOrigin(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		// Drop the url.Error wrapper: it contains the address, which can contain user information.
		return "", fmt.Errorf("binding origin is not a valid URL: %w", errors.Unwrap(err))
	}
	if u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("binding origin must be an https URL with a host")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	} else {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", fmt.Errorf("invalid binding origin port: %w", err)
		}
		port = strconv.FormatUint(number, 10)
	}

	return "https://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

func validBindingPurposes(purposes []string) bool {
	if len(purposes) == 0 {
		return false
	}
	for _, purpose := range purposes {
		if purpose != "discovery" && purpose != "invocation" {
			return false
		}
	}

	return true
}

func bindingReferenceCount(value any) int {
	mechanism, _ := value.(map[string]any)
	switch mechanism["type"] {
	case "bearer":
		return 1
	case "named_header":
		if header, _ := mechanism["header"].(string); header != "" {
			return 1
		}
	case "basic":
		const basicCredentialParts = 2

		return basicCredentialParts
	}

	return -1
}

// bindingAliases logs only names and indexes at trace level. It never logs a
// reference value, because a misconfigured reference can contain a credential.
func bindingAliases(
	ctx context.Context, id string, bindingSecretRefs []string, portalCoreEnvsSecretFrom map[string]referencedSecret, key []byte,
) ([]string, []corev1.EnvVar, error) {
	logger := ctrl.LoggerFrom(ctx).V(traceVerbosity).WithValues("binding", id)
	logger.Info("Resolving binding secret references", "count", len(bindingSecretRefs))
	rewritten := make([]string, len(bindingSecretRefs))
	aliases := make([]corev1.EnvVar, len(bindingSecretRefs))
	for i, ref := range bindingSecretRefs {
		envName, env := strings.CutPrefix(ref, "env:")
		if !env {
			logger.Info("Rejected binding secret reference without the env: prefix", "index", i)

			return nil, nil, fmt.Errorf("secret reference %q does not use the env: prefix", ref)
		}
		logger.Info("Checking binding secret reference", "index", i, "env", envName)
		envNameFromPortalCore, found := portalCoreEnvsSecretFrom[envName]
		if !found {
			logger.Info("Rejected binding secret reference to an environment variable not in spec.env", "index", i, "env", envName)

			return nil, nil, fmt.Errorf("environment variable %q is not mapped to a required Secret key in spec.env", envName)
		}
		if !requiredSecretKey(&envNameFromPortalCore.selector) {
			logger.Info("Rejected binding secret reference to an optional Secret key", "index", i, "env", envName,
				"secret", envNameFromPortalCore.selector.Name, "secretKey", envNameFromPortalCore.selector.Key)

			return nil, nil, fmt.Errorf("222 environment variable %q is not mapped to a required Secret key in spec.env", envName)
		}
		context := fmt.Sprintf("binding:%d:%s:%d:%s:%s:%s", len(id), id, i, envNameFromPortalCore.selector.Name, envNameFromPortalCore.selector.Key, configHMAC(key, envNameFromPortalCore.data))
		alias := bindingEnvPrefix + configHMAC(key, []byte(context))[:32]
		rewritten[i] = "env:" + alias
		aliases[i] = corev1.EnvVar{
			Name:      alias,
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: envNameFromPortalCore.selector.DeepCopy()},
		}
		logger.Info("Resolved binding secret reference", "index", i, "env", envName,
			"secret", envNameFromPortalCore.selector.Name, "secretKey", envNameFromPortalCore.selector.Key, "alias", alias)
	}

	return rewritten, aliases, nil
}
