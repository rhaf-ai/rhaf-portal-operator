// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	renderedConfigurationLabel = "rhaf.ai.redhat.com/rendered-config"
	configurationKeyName       = "rhaf-core-config-revision-key"
	configurationKeyField      = "key"
	configurationKeySize       = 32
)

func configurationConfigMapName(revision string) string {
	return "rhaf-core-config-" + revision
}

func (r *RHAFPortalCoreReconciler) configurationHMACKey(ctx context.Context) ([]byte, error) {
	key := client.ObjectKey{Namespace: r.WorkloadNamespace, Name: configurationKeyName}
	secret := &corev1.Secret{}
	err := r.APIReader.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		// Keep the signing key across restarts. A concurrent reconcile can win creation.
		value := make([]byte, configurationKeySize)
		_, _ = rand.Read(value) // crypto/rand.Read always fills the buffer.
		secret = &corev1.Secret{
			Name: key.Name, Namespace: key.Namespace,
			Immutable: new(true),
			Data:      map[string][]byte{configurationKeyField: value},
		}
		err = r.Create(ctx, secret)
		if apierrors.IsAlreadyExists(err) {
			err = r.APIReader.Get(ctx, key, secret)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read or initialize the Core configuration revision key: %w", err)
	}
	value := secret.Data[configurationKeyField]
	if len(value) != configurationKeySize {
		return nil, errors.New("invalid length for the Core configuration revision key")
	}

	return value, nil
}

func (r *RHAFPortalCoreReconciler) publishCoreConfiguration(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, config coreConfiguration) error {
	key := client.ObjectKey{Namespace: r.WorkloadNamespace, Name: configurationConfigMapName(config.Revision)}
	output := &corev1.ConfigMap{}
	err := r.APIReader.Get(ctx, key, output)
	if apierrors.IsNotFound(err) {
		output = &corev1.ConfigMap{
			Name: key.Name, Namespace: key.Namespace,
			Labels:    map[string]string{renderedConfigurationLabel: "true"},
			Immutable: new(true),
			Data:      config.Files,
		}
		if err := controllerutil.SetControllerReference(core, output, r.Scheme()); err != nil {
			return err
		}
		err = r.Create(ctx, output)
		if apierrors.IsAlreadyExists(err) {
			err = r.APIReader.Get(ctx, key, output)
		}
	}
	if err != nil {
		return fmt.Errorf("publish Core configuration %q: %w", key.Name, err)
	}
	if !metav1.IsControlledBy(output, core) || output.Immutable == nil || !*output.Immutable ||
		!maps.Equal(output.Data, config.Files) || !output.DeletionTimestamp.IsZero() {
		return fmt.Errorf("config map %q does not match the operator's rendered configuration", key.Name)
	}

	return nil
}

// Remove old snapshots only after the new template is available. Own references
// restrict cleanup to this installation, even when other objects share the label.
func (r *RHAFPortalCoreReconciler) pruneCoreConfigurations(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore) error {
	active := configurationConfigMapName(core.Status.AppliedConfigRevision)
	configs := &corev1.ConfigMapList{}
	if err := r.APIReader.List(ctx, configs, client.InNamespace(r.WorkloadNamespace),
		client.MatchingLabels{renderedConfigurationLabel: "true"}); err != nil {
		return fmt.Errorf("list rendered Core configurations: %w", err)
	}
	for i := range configs.Items {
		config := &configs.Items[i]
		if config.Name == active || !metav1.IsControlledBy(config, core) {
			continue
		}
		if err := r.Delete(ctx, config, client.Preconditions{UID: &config.UID}); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete obsolete Core configuration: %w", err)
		}
	}

	return nil
}
