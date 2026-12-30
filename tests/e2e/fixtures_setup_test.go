// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apps "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	quarkusFixture = "qmcp"
	securedFixture = "qmcp-secured"
	camelFixture   = "camel"
	quarkusDir     = "fixture-quarkus-mcp-server"
	camelDir       = "fixture-camel-jolokia"
	quarkusImage   = "quay.io/rhaf-ai/rhaf-portal-tests-fixture-quarkus-mcp-server@sha256:18e3d078b5371c0c9437cf14adf029d072e69f338a80d51b0410d883429b4d51"
	camelImage     = "quay.io/rhaf-ai/rhaf-portal-tests-fixture-camel-jolokia@sha256:08495ca242e31c11f4e866d6651fdcf82700f6c18744f1779cd43599e6cf4e5d"
	fixtureSecret  = "fixture-token"
)

func (s *suite) fixtureRoot(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("RHAF_PORTAL_TESTS_DIR"); path != "" {
		root, err := filepath.Abs(path)
		must(t, err)
		for _, fixture := range []string{quarkusDir, camelDir} {
			info, err := os.Stat(filepath.Join(root, "fixtures", fixture, "Makefile"))
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("RHAF_PORTAL_TESTS_DIR must point to a fixture checkout with a Makefile for %s", fixture)
			}
		}
		return root
	}
	const prefix = "rhaf-portal-tests-main/fixtures/"
	archive := filepath.Join(s.temp, "fixtures.tar.gz")
	client := &http.Client{Timeout: time.Minute}
	download := func() error {
		req, err := http.NewRequestWithContext(s.ctx, http.MethodGet,
			"https://codeload.github.com/rhaf-ai/rhaf-portal-tests/tar.gz/refs/heads/main", nil)
		must(t, err)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("fixture download: %s", resp.Status)
		}
		file, err := os.Create(archive)
		must(t, err)
		_, err = io.Copy(file, resp.Body)
		must(t, file.Close())
		return err
	}
	for attempt := 0; ; attempt++ {
		err := download()
		if err == nil {
			break
		}
		if attempt == 3 || s.ctx.Err() != nil {
			t.Fatal(err)
		}
	}
	s.run(t, "tar", "-xzf", archive, "-C", s.temp, "--strip-components=1",
		prefix+quarkusDir, prefix+camelDir)
	return s.temp
}

func (s *suite) fixtureIngressDomain(t *testing.T) string {
	t.Helper()
	if domain := os.Getenv("E2E_INGRESS_DOMAIN"); domain != "" {
		return domain
	}
	if s.openshift {
		return strings.TrimSpace(string(s.kubectl(t, s.ns, "get", "ingress.config.openshift.io", "cluster", "-o", "jsonpath={.spec.domain}")))
	}
	service := os.Getenv("E2E_INGRESS_SERVICE")
	if service == "" && strings.HasPrefix(s.contextName, "kind-") {
		service = "traefik/traefik"
	}
	if service != "" {
		namespace, name, ok := strings.Cut(service, "/")
		if !ok || namespace == "" || name == "" {
			t.Fatal("E2E_INGRESS_SERVICE must be namespace/name")
		}
		ip := strings.TrimSpace(string(s.kubectl(t, namespace, "get", "svc", name, "-o", "jsonpath={.spec.clusterIP}")))
		if net.ParseIP(ip).To4() == nil {
			t.Fatalf("ingress Service %s needs an IPv4 ClusterIP or an explicit E2E_INGRESS_DOMAIN", service)
		}
		return ip + ".nip.io"
	}
	profile := option("E2E_MINIKUBE_PROFILE", s.contextName)
	return strings.TrimSpace(string(s.run(t, "minikube", "-p", profile, "ip"))) + ".nip.io"
}

func (s *suite) fixtureHostname(name string) string {
	return name + "-" + s.id + "." + s.ingressDomain
}

// Adapt the current fixture chart to read the token from the suite's Secret.
// Work on a private copy so a supplied checkout can be reused across runs.
func (s *suite) securedChart(t *testing.T, dir string) string {
	t.Helper()
	chart := filepath.Join(s.temp, "secured-chart")
	must(t, os.CopyFS(chart, os.DirFS(filepath.Join(dir, "chart"))))
	deployment := filepath.Join(chart, "templates", "deployment.yaml")
	data, err := os.ReadFile(deployment)
	must(t, err)
	const tokenValue = "              value: {{ . | quote }}"
	if !bytes.Contains(data, []byte(tokenValue)) {
		t.Fatal("fixture chart's token template changed")
	}
	ref := "              valueFrom:\n                secretKeyRef:\n                  name: " + fixtureSecret + "\n                  key: token"
	must(t, os.WriteFile(deployment, bytes.Replace(data, []byte(tokenValue), []byte(ref), 1), 0600))
	return chart
}

func (s *suite) deployFixtures(t *testing.T) {
	s.namespace(t, s.fixtures)
	secretName := s.ingressTLSSecret(t, s.fixtures)
	if s.borrowed {
		s.ingressDomain = s.fixtureIngressDomain(t)
	}
	root := s.fixtureRoot(t)
	helm, err := exec.LookPath("helm")
	must(t, err)
	wrapper, err := filepath.Abs("../../scripts/e2e-fixture-helm.sh")
	must(t, err)
	bin := filepath.Join(s.temp, "fixture-bin")
	must(t, os.Mkdir(bin, 0700))
	must(t, os.Symlink(wrapper, filepath.Join(bin, "helm")))

	// The fixture Make targets use the current OpenShift project. Give them a
	// private, single-context kubeconfig scoped to the test namespace.
	kubeconfig := filepath.Join(s.temp, "fixture-kubeconfig")
	config := s.kubectl(t, s.fixtures, "config", "view", "--minify", "--flatten", "--raw")
	must(t, os.WriteFile(kubeconfig, config, 0600))
	s.run(t, "kubectl", "--kubeconfig", kubeconfig, "config", "set-context", s.contextName, "--namespace", s.fixtures)

	target := "deploy-minikube"
	class := "nginx"
	if s.openshift {
		target, class = "deploy-openshift", "openshift-default"
	} else if strings.HasPrefix(s.contextName, "kind-") {
		class = "traefik"
	}
	for _, name := range []string{quarkusFixture, securedFixture, camelFixture} {
		dir, image := quarkusDir, option("RHAF_FIXTURE_IMAGE", quarkusImage)
		if name == camelFixture {
			dir, image = camelDir, option("RHAF_CAMEL_IMAGE", camelImage)
		}
		if name == securedFixture && s.borrowed {
			continue
		}
		dir = filepath.Join(root, "fixtures", dir)
		chart := filepath.Join(dir, "chart")
		auth := ""
		if name == securedFixture {
			s.input(t, &v1.Secret{Name: fixtureSecret, Namespace: s.fixtures, Data: map[string][]byte{"token": s.token}})
			chart = s.securedChart(t, dir)
			auth = "secret-reference"
		}
		host := s.fixtureHostname(name)
		ctx, cancel := context.WithTimeout(s.ctx, s.timeout+15*time.Second)
		cmd := command(ctx, "make", target)
		cmd.Dir = dir
		cmd.Env = append(cmd.Env,
			"KUBECONFIG="+kubeconfig, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"MAKEFLAGS=", "MFLAGS=", "MAKEOVERRIDES=", "FIXTURE_AUTH_TOKEN=",
			"INGRESS_HOST="+host, "MINIKUBE_PROFILE="+s.contextName,
			"E2E_FIXTURE_HELM="+helm, "E2E_FIXTURE_CHART="+chart,
			"E2E_FIXTURE_RELEASE="+name, "E2E_FIXTURE_IMAGE="+image,
			"E2E_FIXTURE_NAMESPACE="+s.fixtures, "E2E_FIXTURE_CONTEXT="+s.contextName,
			"E2E_FIXTURE_CLASS="+option("E2E_INGRESS_CLASS", class),
			"E2E_FIXTURE_TIMEOUT="+s.timeout.String(), "E2E_FIXTURE_AUTH="+auth,
		)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("make %s for %s: %v\n%s", target, name, err, out)
		}
		ing := &networking.Ingress{}
		if !s.get(t, s.fixtures, name, ing) || len(ing.Spec.TLS) != 1 ||
			ing.Spec.TLS[0].SecretName != "" || len(ing.Spec.TLS[0].Hosts) != 0 ||
			len(ing.Spec.Rules) != 1 || ing.Spec.Rules[0].Host != host {
			t.Fatalf("fixture %s ingress must use the default certificate for %s", name, host)
		}
		if secretName != "" {
			patch := client.MergeFrom(ing.DeepCopy())
			ing.Spec.TLS[0] = networking.IngressTLS{Hosts: []string{host}, SecretName: secretName}
			must(t, s.Patch(s.ctx, ing, patch))
		}
		s.poll(t, "ready "+name+" fixture", func() bool {
			d := &apps.Deployment{}
			return s.get(t, s.fixtures, name, d) && d.Status.ReadyReplicas == 1
		})
	}
}
