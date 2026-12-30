// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	discovery "k8s.io/api/discovery/v1"
	networking "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const coreBase = "quay.io/rhaf-ai/rhaf-portal-core@sha256:e22b5c54002be4cf48440944643f6e640a2ff106dde464265856fb48ae995d42"

func coreLabels() client.MatchingLabels {
	return client.MatchingLabels{"app.kubernetes.io/name": "rhaf-portal-core"}
}

func condition(cs []metav1.Condition, generation int64, name string, status metav1.ConditionStatus, reason string) bool {
	c := meta.FindStatusCondition(cs, name)
	return c != nil && c.ObservedGeneration == generation && c.Status == status && (reason == "" || c.Reason == reason)
}

func (s *suite) readCore(t *testing.T) *api.RHAFPortalCore {
	core := &api.RHAFPortalCore{}
	if !s.get(t, "", s.core.Name, core) || core.UID != s.core.UID || core.Generation != s.core.Generation {
		t.Fatal("Core identity or generation changed")
	}
	return core
}

func (s *suite) configure(t *testing.T) {
	cores := &api.RHAFPortalCoreList{}
	must(t, s.List(s.ctx, cores))
	s.openshift = bytes.Contains(s.kubectl(t, s.ns, "api-versions"), []byte("config.openshift.io/"))
	if len(cores.Items) > 0 {
		if !s.existing || len(cores.Items) != 1 {
			t.Fatal("ambiguous Core ownership")
		}
		s.borrowed = true
		s.core = &cores.Items[0]
		if s.profile == "full" {
			s.loadConfiguredIngressTrust(t)
		}
		return
	}
	servers := &api.RHAFMCPServerList{}
	must(t, s.List(s.ctx, servers))
	if len(servers.Items) != 0 {
		t.Fatal("existing MCP declarations present")
	}
	s.absent(t, s.ns, "rhaf-core-data", &v1.PersistentVolumeClaim{})
	s.absent(t, s.ns, "rhaf-core", &apps.Deployment{})
	for _, name := range []string{"rhaf-core-management", "rhaf-core-mcp"} {
		s.absent(t, s.ns, name, &v1.Service{})
		s.absent(t, s.ns, name, &networking.Ingress{})
	}
	mcp, mgmt := "mcp."+s.id+".example.test", ""
	var secretName string
	if s.profile == "full" {
		s.ingressDomain = s.fixtureIngressDomain(t)
		mcp = s.fixtureHostname("mcp")
		if strings.HasPrefix(s.contextName, "kind-") && os.Getenv("E2E_INGRESS_SERVICE") == "traefik/traefik" {
			mgmt = s.fixtureHostname("mgmt")
		}
		hosts := []string{mcp, s.fixtureHostname(quarkusFixture), s.fixtureHostname(securedFixture), s.fixtureHostname(camelFixture)}
		if mgmt != "" {
			hosts = append(hosts, mgmt)
		}
		if os.Getenv("E2E_TLS_CERT_FILE") != "" {
			s.loadConfiguredIngressTrust(t)
		}
		s.configureIngressTLS(t, hosts)
		secretName = s.ingressTLSSecret(t, s.ns)
		if s.caFile != "" {
			if s.openshift && os.Getenv("E2E_PORTAL_CORE_IMAGE") == "" {
				t.Fatal("set E2E_PORTAL_CORE_IMAGE to publish Core with the private ingress CA")
			}
			ca, err := os.ReadFile(s.caFile)
			must(t, err)
			buildDir := t.TempDir()
			must(t, os.WriteFile(filepath.Join(buildDir, "ca.crt"), ca, 0600))
			s.coreImage = strings.TrimSpace(string(s.run(t, "../../scripts/e2e-core-image.sh", s.coreImage, buildDir)))
			s.coreImage = option("E2E_PORTAL_CORE_PULL_IMAGE", s.coreImage)
		}
	}
	ingress := func(host string) *api.RHAFPortalCoreIngressSpec {
		i := &api.RHAFPortalCoreIngressSpec{Enabled: new(host != "")}
		if host != "" {
			i.Hosts = []string{host}
			if secretName != "" {
				i.TLS = &api.RHAFPortalCoreIngressTLSSpec{SecretName: &secretName}
			}
			if class := os.Getenv("E2E_INGRESS_CLASS"); class != "" {
				i.ClassName = &class
			}
		}
		return i
	}
	core := &api.RHAFPortalCore{ObjectMeta: metav1.ObjectMeta{Name: s.id}}
	spec := &core.Spec
	spec.Image = s.coreImage
	spec.Storage.StorageClassName = os.Getenv("RHAF_STORAGE_CLASS")
	spec.Management.Ingress = ingress(mgmt)
	spec.MCP.Ingress = ingress(mcp)
	if !s.openshift {
		spec.PodSecurityContext = &v1.PodSecurityContext{FSGroup: new(int64(1001))}
	}
	spec.WanakuConfig = &api.RHAFPortalCoreWanakuConfigSpec{ConfigMapRef: api.ConfigMapKeyReference{Name: s.id, Key: "wanaku.yaml"}}
	spec.RhafConfig = &api.RHAFPortalCoreConfigSource{ConfigMapRef: api.ConfigMapKeyReference{Name: s.id + "-rhaf", Key: "rhaf.yaml"}}
	spec.Env = []v1.EnvVar{
		{Name: "E2E_MARKER", ValueFrom: &v1.EnvVarSource{ConfigMapKeyRef: &v1.ConfigMapKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: s.id}, Key: "marker"}}},
		{Name: "INTERNAL_TEST_Q_MCP", ValueFrom: &v1.EnvVarSource{SecretKeyRef: tokenRef(s.id)}},
	}
	must(t, s.Create(s.ctx, core))
	s.core = core
	invalid := func(reason string) {
		s.poll(t, reason, func() bool {
			c := s.readCore(t)
			return c.Status.ObservedGeneration == c.Generation && condition(c.Status.Conditions, c.Generation, "ConfigValid", metav1.ConditionFalse, reason)
		})
		s.absent(t, s.ns, "rhaf-core", &apps.Deployment{})
	}
	invalid("ConfigMapNotFound")
	source := &v1.ConfigMap{Name: s.id, Namespace: s.ns, Data: map[string]string{"marker": s.id}}
	s.input(t, source)
	invalid("ConfigMapKeyNotFound")
	s.input(t, &v1.ConfigMap{Name: s.id + "-rhaf", Namespace: s.ns, Data: map[string]string{"rhaf.yaml": "search: {max_results: 25}"}})
	source.Data["wanaku.yaml"] = s.wanaku(s.id)
	must(t, s.Update(s.ctx, source))
	invalid("SecretNotFound")
	s.input(t, &v1.Secret{Name: s.id, Namespace: s.ns, Data: map[string][]byte{"token": s.token}})
}

func tokenRef(name string) *v1.SecretKeySelector {
	return &v1.SecretKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: name}, Key: "token"}
}

func (s *suite) wanaku(namespace string) string {
	config := fmt.Sprintf(`namespaces: [{name: %s}]
governance:
  default: {mode: audit}
audit:
  max_records: 10000
  capture_payloads: false
  include_default_redaction_rules: true
  ingestion_enabled: false
`, namespace)
	if s.profile == "full" {
		config += fmt.Sprintf(`bindings:
- id: %s
  forward_id: %s-%s
  origin: https://%s
  mechanism: {type: bearer}
  secret_refs: ['env:INTERNAL_TEST_Q_MCP']
  allowed_purposes: [discovery, invocation]
`, s.id, s.id, securedFixture, s.fixtureHostname(securedFixture))
	}
	return config
}

func (s *suite) available(t *testing.T, previous string) {
	s.poll(t, "available current Core revision", func() bool {
		c := s.readCore(t)
		return c.Status.ObservedGeneration == c.Generation && c.Status.ConfigRevision != "" && c.Status.ConfigRevision != previous && c.Status.ConfigRevision == c.Status.AppliedConfigRevision &&
			condition(c.Status.Conditions, c.Generation, "ConfigValid", metav1.ConditionTrue, "") && condition(c.Status.Conditions, c.Generation, "CoreAvailable", metav1.ConditionTrue, "")
	})
	s.pod = s.readyPod(t, coreLabels())
	if s.pod.Annotations["rhaf.ai.redhat.com/config-revision"] != s.readCore(t).Status.AppliedConfigRevision {
		t.Fatal("Ready Pod has stale revision")
	}
}

func (s *suite) workload(t *testing.T) {
	s.available(t, "")
	d := &apps.Deployment{}
	if !s.get(t, s.ns, "rhaf-core", d) || !metav1.IsControlledBy(d, s.core) || d.Spec.Strategy.Type != apps.RecreateDeploymentStrategyType || d.Status.ReadyReplicas != 1 || s.pod.Spec.Containers[0].Image != s.core.Spec.Image {
		t.Fatal("unexpected Core Deployment or image")
	}
	pvc := &v1.PersistentVolumeClaim{}
	if !s.get(t, s.ns, "rhaf-core-data", pvc) || pvc.Status.Phase != v1.ClaimBound {
		t.Fatal("Core PVC is not bound")
	}
	s.pvc = pvc
	s.host = s.route(t, "mcp", s.core.Spec.MCP.Port, s.core.Spec.MCP.Ingress, "IngressConfigured")
	managementHost := s.route(t, "management", s.core.Spec.Management.Port, s.core.Spec.Management.Ingress, "ManagementIngressConfigured")
	if s.profile == "full" {
		if s.host == "" {
			t.Fatal("full profile requires rhaf-core-mcp ingress")
		}
		if managementHost != "" {
			s.checkManagementIngress(t, managementHost)
		}
	}
}

func (s *suite) route(t *testing.T, portName string, port int32, spec *api.RHAFPortalCoreIngressSpec, cond string) string {
	name := "rhaf-core-" + portName
	svc := &v1.Service{}
	if !s.get(t, s.ns, name, svc) || !metav1.IsControlledBy(svc, s.core) || len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != port || svc.Spec.Ports[0].Name != portName {
		t.Fatalf("invalid Service %s", name)
	}
	s.poll(t, "ready endpoint for "+name, func() bool {
		endpoints := &discovery.EndpointSliceList{}
		must(t, s.List(s.ctx, endpoints, client.InNamespace(s.ns), client.MatchingLabels{discovery.LabelServiceName: name}))
		for _, slice := range endpoints.Items {
			for _, ep := range slice.Endpoints {
				if ep.TargetRef != nil && ep.TargetRef.UID == s.pod.UID && ep.Conditions.Ready != nil && *ep.Conditions.Ready {
					return true
				}
			}
		}
		return false
	})
	c := s.readCore(t)
	ing := &networking.Ingress{}
	if spec == nil || (spec.Enabled != nil && !*spec.Enabled) {
		s.absent(t, s.ns, name, ing)
		if !condition(c.Status.Conditions, c.Generation, cond, metav1.ConditionFalse, "Disabled") {
			t.Fatalf("missing Disabled condition for %s", name)
		}
		return ""
	}
	if !condition(c.Status.Conditions, c.Generation, cond, metav1.ConditionTrue, "") || !s.get(t, s.ns, name, ing) || !metav1.IsControlledBy(ing, c) || len(ing.Spec.TLS) != 1 || len(ing.Spec.Rules) == 0 || len(ing.Spec.Rules) != len(spec.Hosts) {
		t.Fatalf("invalid Ingress %s", name)
	}
	if spec.ClassName != nil && (ing.Spec.IngressClassName == nil || *ing.Spec.IngressClassName != *spec.ClassName) {
		t.Fatal("wrong ingress class")
	}
	if !s.borrowed && spec.TLS == nil && (ing.Spec.TLS[0].SecretName != "" || len(ing.Spec.TLS[0].Hosts) != 0) {
		t.Fatal("expected the default ingress certificate")
	}
	if spec.TLS != nil && spec.TLS.SecretName != nil &&
		(ing.Spec.TLS[0].SecretName != *spec.TLS.SecretName || !slices.Equal(ing.Spec.TLS[0].Hosts, spec.Hosts)) {
		t.Fatal("wrong ingress TLS Secret")
	}
	for _, rule := range ing.Spec.Rules {
		if !slices.Contains(spec.Hosts, rule.Host) || rule.HTTP == nil || len(rule.HTTP.Paths) != 1 {
			t.Fatal("wrong ingress host or path count")
		}
		p := rule.HTTP.Paths[0]
		if p.Path != "/" || p.PathType == nil || *p.PathType != networking.PathTypePrefix || p.Backend.Service == nil || p.Backend.Service.Name != name || p.Backend.Service.Port.Name != portName {
			t.Fatal("wrong ingress backend")
		}
	}
	host := ing.Spec.Rules[0].Host
	if s.profile == "full" && (host == "" || strings.HasPrefix(host, "*.")) {
		t.Fatalf("Ingress %s needs a concrete hostname in its first rule for HTTPS", name)
	}
	t.Logf("Ingress %s host %s", name, host)
	return host
}

func (s *suite) rollout(t *testing.T) {
	if s.borrowed {
		s.checkMounted(t)
		t.Log("verified installed configuration, preserving existing Core")
		return
	}
	s.checkRuntime(t, s.id)
	old := s.pod
	config := &v1.ConfigMap{}
	must(t, s.Get(s.ctx, client.ObjectKey{Namespace: s.ns, Name: s.id}, config))
	config.Data["wanaku.yaml"] = s.wanaku(s.id + "-next")
	must(t, s.Update(s.ctx, config))
	s.available(t, old.Annotations["rhaf.ai.redhat.com/config-revision"])
	if old.UID == s.pod.UID {
		t.Fatal("expected replacement Pod")
	}
	pvc := &v1.PersistentVolumeClaim{}
	if !s.get(t, s.ns, "rhaf-core-data", pvc) || s.pvc.UID != pvc.UID {
		t.Fatal("PVC changed on rollout")
	}
	s.checkRuntime(t, s.id+"-next")
}

func (s *suite) checkMounted(t *testing.T) *v1.ConfigMap {
	exec := func(args ...string) []byte {
		return s.kubectl(t, s.ns, append([]string{"exec", s.pod.Name, "-c", "core", "--"}, args...)...)
	}
	const dir = "/etc/rhaf-portal/config"
	mounted := slices.ContainsFunc(s.pod.Spec.Containers[0].VolumeMounts, func(m v1.VolumeMount) bool { return m.MountPath == dir && m.ReadOnly })
	if !mounted {
		t.Fatal("missing read-only configuration mount")
	}
	if !s.borrowed && string(bytes.TrimSpace(exec("printenv", "E2E_MARKER"))) != s.id {
		t.Fatal("incorrect ConfigMap environment value")
	}
	config := &v1.ConfigMap{}
	if !s.get(t, s.ns, "rhaf-core-config-"+s.pod.Annotations["rhaf.ai.redhat.com/config-revision"], config) || config.Immutable == nil || !*config.Immutable || !metav1.IsControlledBy(config, s.core) {
		t.Fatal("invalid rendered ConfigMap")
	}
	for _, key := range []string{"wanaku", "rhaf"} {
		file := key + ".yaml"
		data := exec("cat", dir+"/"+file)
		if string(data) != config.Data[file] || (!s.borrowed && bytes.Contains(data, s.token)) || !slices.Contains(s.pod.Spec.Containers[0].Args, "--"+key+"-config="+dir+"/"+file) {
			t.Fatalf("wrong or unsafe %s", file)
		}
	}
	return config
}

func (s *suite) checkRuntime(t *testing.T, namespace string) {
	config := s.checkMounted(t)
	var settings struct {
		Search struct {
			Max int `json:"max_results"`
		}
	}
	must(t, json.Unmarshal([]byte(config.Data["rhaf.yaml"]), &settings))
	if settings.Search.Max != 25 {
		t.Fatal("wrong search maximum")
	}
	var w struct {
		Audit struct {
			Max     int   `json:"max_records"`
			Capture *bool `json:"capture_payloads"`
			Redact  bool  `json:"include_default_redaction_rules"`
			Ingest  *bool `json:"ingestion_enabled"`
		}
		Governance struct{ Default struct{ Mode string } }
	}
	must(t, json.Unmarshal([]byte(config.Data["wanaku.yaml"]), &w))
	if w.Governance.Default.Mode != "audit" || w.Audit.Max != 10000 || !w.Audit.Redact || w.Audit.Capture == nil || *w.Audit.Capture || w.Audit.Ingest == nil || *w.Audit.Ingest {
		t.Fatal("wrong Wanaku settings")
	}
	addr := s.forward(t, s.ns, "rhaf-core-management", s.core.Spec.Management.Port)
	httpClient := &http.Client{Timeout: 10 * time.Second}
	resp, err := httpClient.Get("http://" + addr + "/api/v1/namespaces/" + namespace)
	must(t, err)
	defer resp.Body.Close()
	var result struct{ Data struct{ Name string } }
	must(t, json.NewDecoder(resp.Body).Decode(&result))
	if resp.StatusCode != 200 || result.Data.Name != namespace {
		t.Fatal("Core did not load new bootstrap namespace")
	}
}
