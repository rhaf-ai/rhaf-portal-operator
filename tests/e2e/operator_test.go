// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	api "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	admission "k8s.io/api/admissionregistration/v1"
	apps "k8s.io/api/apps/v1"
	coordination "k8s.io/api/coordination/v1"
	v1 "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	rbac "k8s.io/api/rbac/v1"
	ext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const operatorName = "rhaf-portal-operator"

func (s *suite) helm(t *testing.T, args ...string) []byte {
	return s.run(t, "helm", append([]string{"--kube-context", s.contextName, "--namespace", s.ns}, args...)...)
}

// OpenShift grants new service accounts pull access within their own project.
// Copy the image tag into the disposable namespace without changing source RBAC.
func (s *suite) stageOperatorImage(t *testing.T) {
	t.Helper()
	registry := os.Getenv("OPENSHIFT_INTERNAL_REGISTRY")
	if registry == "" || !strings.HasPrefix(s.operatorImage, registry+"/") {
		return
	}
	source := strings.TrimPrefix(s.operatorImage, registry+"/")
	project, image, ok := strings.Cut(source, "/")
	if !ok || project == s.ns || strings.Contains(image, "@") {
		return
	}
	target := s.ns + "/" + operatorName + ":candidate"
	s.run(t, "oc", "--context", s.contextName, "tag", "--source=istag", source, target)
	s.operatorImage = registry + "/" + target
}

func (s *suite) operator(t *testing.T) {
	scopes := map[string]ext.ResourceScope{"rhafportalcores.rhaf.ai.redhat.com": ext.ClusterScoped, "rhafmcpservers.rhaf.ai.redhat.com": ext.NamespaceScoped}
	if !s.existing {
		for name := range scopes {
			s.absent(t, "", name, &ext.CustomResourceDefinition{})
		}
		s.absent(t, "", "singleton.rhaf.ai.redhat.com", &admission.ValidatingAdmissionPolicy{})
		s.absent(t, "", "singleton.rhaf.ai.redhat.com", &admission.ValidatingAdmissionPolicyBinding{})
		s.absent(t, "", "rhaf-portal-operator.rhaf.ai.redhat.com", &rbac.ClusterRoleBinding{})
		deps := &apps.DeploymentList{}
		must(t, s.List(s.ctx, deps, client.MatchingLabels{"app.kubernetes.io/name": operatorName}))
		if len(deps.Items) > 0 {
			t.Fatal("operator already installed")
		}
		s.namespace(t, s.ns)
		s.stageOperatorImage(t)
		args := []string{"install", s.release, "../../charts/" + operatorName, "--wait", "--timeout", s.timeout.String(),
			"--set-string", "image=" + s.operatorImage, "--set", "imagePullPolicy=IfNotPresent,logLevel=info,logFormat=json,serviceAccount.name=e2e-manager"}
		if path := os.Getenv("E2E_HELM_VALUES"); path != "" {
			args = append(args, "-f", path)
		}
		// The namespace was created exclusively for this release. Recover partial installs too.
		defer func() {
			if !s.installed {
				for name := range scopes {
					crd := &ext.CustomResourceDefinition{}
					if s.get(t, "", name, crd) {
						s.crds = append(s.crds, crd)
					}
				}
			}
		}()
		s.helm(t, args...)
		s.installed = true
	}
	for name, scope := range scopes {
		crd := &ext.CustomResourceDefinition{}
		if !s.get(t, "", name, crd) {
			t.Fatalf("missing CRD %s", name)
		}
		if !s.existing {
			s.crds = append(s.crds, crd)
		}
		established, served := false, false
		for _, c := range crd.Status.Conditions {
			if c.Type == ext.Established && c.Status == ext.ConditionTrue {
				established = true
			}
		}
		for _, v := range crd.Spec.Versions {
			if v.Name == api.GroupVersion.Version && v.Served {
				served = true
			}
		}
		if !served || !established || crd.Spec.Scope != scope {
			t.Fatalf("unexpected scope or unavailable CRD %s", name)
		}
	}
	s.verifyInstalled(t)
	bad := &api.RHAFMCPServer{ObjectMeta: metav1.ObjectMeta{Name: s.id, Namespace: s.ns}, Spec: api.RHAFMCPServerSpec{Address: "http://example.test/mcp", NamespaceBase: "INVALID"}}
	err := s.Create(s.ctx, bad, client.DryRunAll)
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "namespaceBase") {
		t.Fatalf("expected namespaceBase validation, got %v", err)
	}
	lease := &coordination.Lease{}
	var first *metav1.MicroTime
	s.poll(t, "leader Lease renewal", func() bool {
		if !s.get(t, s.ns, operatorName, lease) || lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity == "" || lease.Spec.RenewTime == nil {
			return false
		}
		if first == nil {
			first = lease.Spec.RenewTime.DeepCopy()
		}
		return lease.Spec.RenewTime.After(first.Time)
	})
}

func (s *suite) verifyInstalled(t *testing.T) {
	var status struct{ Info struct{ Status string } }
	must(t, json.Unmarshal(s.helm(t, "status", s.release, "-o", "json"), &status))
	if status.Info.Status != "deployed" {
		t.Fatalf("Helm release status %s", status.Info.Status)
	}
	var values struct {
		Image, ImagePullPolicy, LogFormat, LogLevel string
		ServiceAccount                              struct{ Name string }
		Resources                                   v1.ResourceRequirements
	}
	must(t, json.Unmarshal(s.helm(t, "get", "values", s.release, "--all", "-o", "json"), &values))
	if !s.existing && (values.Image != s.operatorImage || values.LogFormat != "json" || values.LogLevel != "info" || values.ServiceAccount.Name != "e2e-manager" || values.ImagePullPolicy != "IfNotPresent") {
		t.Fatal("Helm overrides were ignored")
	}
	labels := client.MatchingLabels{"app.kubernetes.io/instance": s.release, "app.kubernetes.io/name": operatorName}
	deps := &apps.DeploymentList{}
	must(t, s.List(s.ctx, deps, client.InNamespace(s.ns), labels))
	if len(deps.Items) != 1 || deps.Items[0].Status.AvailableReplicas != 1 {
		t.Fatal("expected one available operator")
	}
	pod := s.readyPod(t, labels)
	c := pod.Spec.Containers[0]
	settings := map[string]string{}
	for _, v := range c.Env {
		settings[v.Name] = v.Value
	}
	if c.Image != values.Image || string(c.ImagePullPolicy) != values.ImagePullPolicy || settings["LOG_FORMAT"] != values.LogFormat || settings["LOG_LEVEL"] != values.LogLevel ||
		(values.ServiceAccount.Name != "" && pod.Spec.ServiceAccountName != values.ServiceAccount.Name) {
		t.Fatal("operator Pod differs from Helm values")
	}
	for k, v := range values.Resources.Requests {
		if !c.Resources.Requests[k].Equal(v) {
			t.Fatalf("request %s differs", k)
		}
	}
	for k, v := range values.Resources.Limits {
		if !c.Resources.Limits[k].Equal(v) {
			t.Fatalf("limit %s differs", k)
		}
	}
	for path, probe := range map[string]*v1.Probe{"/readyz": c.ReadinessProbe, "/healthz": c.LivenessProbe} {
		if probe == nil || probe.HTTPGet == nil || probe.HTTPGet.Path != path || probe.HTTPGet.Port.StrVal != "healthz" {
			t.Fatalf("missing operator probe %s", path)
		}
	}
	if s.borrowed {
		current := &api.RHAFPortalCore{}
		if !s.get(t, "", s.core.Name, current) || current.UID != s.core.UID || current.Generation != s.core.Generation {
			t.Fatal("existing Core changed during test")
		}
	}
}

// Exercise the existing-installation path without taking ownership of the release.
func (s *suite) checkExisting(t *testing.T) {
	existing := *s
	existing.existing = true
	existing.borrowed = s.core != nil
	existing.operator(t)
	if s.core != nil {
		existing.workload(t)
		if existing.pod.UID != s.pod.UID || existing.pvc.UID != s.pvc.UID {
			t.Fatal("existing Core restarted or lost its data volume")
		}
	}
}

func (s *suite) readyPod(t *testing.T, labels client.MatchingLabels) *v1.Pod {
	var ready *v1.Pod
	s.poll(t, "one Ready Pod", func() bool {
		list := &v1.PodList{}
		must(t, s.List(s.ctx, list, client.InNamespace(s.ns), labels))
		if len(list.Items) != 1 {
			return false
		}
		ready = &list.Items[0]
		for _, c := range ready.Status.Conditions {
			if c.Type == v1.PodReady && c.Status == v1.ConditionTrue && ready.DeletionTimestamp == nil {
				return true
			}
		}
		return false
	})
	return ready
}

func (s *suite) remove(t *testing.T, obj client.Object) {
	t.Helper()
	key := client.ObjectKeyFromObject(obj)
	uid := obj.GetUID()
	if uid == "" {
		t.Fatalf("missing ownership for %s", key)
	}
	must(t, client.IgnoreNotFound(s.Delete(s.ctx, obj, client.Preconditions{UID: &uid})))
	s.poll(t, "deletion of "+key.String(), func() bool { return !s.get(t, key.Namespace, key.Name, obj) })
}

func (s *suite) cleanup(t *testing.T) {
	// Stop if any finalizer is stuck. Removing its dependencies makes recovery harder.
	for _, server := range s.servers {
		s.remove(t, server)
	}
	if s.core != nil && !s.borrowed {
		s.remove(t, s.core)
		s.poll(t, "Core workload deletion", func() bool {
			if s.get(t, s.ns, "rhaf-core", &apps.Deployment{}) {
				return false
			}
			for _, name := range []string{"rhaf-core-management", "rhaf-core-mcp"} {
				if s.get(t, s.ns, name, &v1.Service{}) || s.get(t, s.ns, name, &networking.Ingress{}) {
					return false
				}
			}
			pods := &v1.PodList{}
			must(t, s.List(s.ctx, pods, client.InNamespace(s.ns), coreLabels()))
			return len(pods.Items) == 0
		})
		pvc := &v1.PersistentVolumeClaim{}
		found := s.get(t, s.ns, "rhaf-core-data", pvc)
		if s.pvc != nil && (!found || s.pvc.UID != pvc.UID) {
			t.Fatal("Core did not retain the same PVC")
		}
		if found && s.pvc != nil {
			s.remove(t, s.pvc)
		}
	}
	for _, obj := range s.inputs {
		s.remove(t, obj)
	}
	if !s.existing && len(s.namespaces) > 0 {
		// A second release may have won the singleton after preflight.
		binding := &rbac.ClusterRoleBinding{}
		if s.get(t, "", "rhaf-portal-operator.rhaf.ai.redhat.com", binding) &&
			(binding.Annotations["meta.helm.sh/release-namespace"] != s.ns || binding.Annotations["meta.helm.sh/release-name"] != s.release) {
			t.Fatal("singleton belongs to another release, preserving cluster resources")
		}
		cores, servers := &api.RHAFPortalCoreList{}, &api.RHAFMCPServerList{}
		for _, crd := range s.crds {
			if crd.Spec.Scope == ext.ClusterScoped {
				must(t, s.List(s.ctx, cores))
			} else {
				must(t, s.List(s.ctx, servers))
			}
		}
		if len(cores.Items)+len(servers.Items) != 0 {
			t.Fatal("other RHAF resources present, preserving installation")
		}
		s.helm(t, "uninstall", s.release, "--ignore-not-found", "--wait", "--timeout", s.timeout.String())
		for _, crd := range s.crds {
			s.remove(t, crd)
		}
	}
	for _, ns := range s.namespaces {
		s.remove(t, ns)
	}
}
