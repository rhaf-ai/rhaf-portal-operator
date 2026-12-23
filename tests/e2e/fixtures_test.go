// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apps "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/yaml"
)

const (
	quarkusImage = "quay.io/rhaf-ai/rhaf-portal-tests-fixture-quarkus-mcp-server@sha256:18e3d078b5371c0c9437cf14adf029d072e69f338a80d51b0410d883429b4d51"
	camelImage   = "quay.io/rhaf-ai/rhaf-portal-tests-fixture-camel-jolokia@sha256:08495ca242e31c11f4e866d6651fdcf82700f6c18744f1779cd43599e6cf4e5d"
)

// Only the public trust anchor goes to disk or into the derived test image.
func (s *suite) prepareTLS(t *testing.T, mcp, mgmt string) {
	s.namespace(t, s.fixtures)
	s.fixtureHost = "secured." + s.fixtures + ".svc"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: s.id}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	must(t, err)
	// The next assessments also need the CA. Use the suite's lifetime.
	s.caFile = filepath.Join(s.temp, "ca.crt")
	must(t, os.WriteFile(s.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	issue := func(ns, name string, serial int64, hosts []string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(t, err)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: hosts, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, &k.PublicKey, key)
		must(t, err)
		private, err := x509.MarshalPKCS8PrivateKey(k)
		must(t, err)
		s.input(t, &v1.Secret{Name: name, Namespace: ns, Type: v1.SecretTypeTLS, Data: map[string][]byte{
			"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}),
			"tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
		}})
	}
	hosts := []string{mcp}
	if mgmt != "" {
		hosts = append(hosts, mgmt)
	}
	issue(s.ns, s.id+"-tls", 2, hosts)
	issue(s.fixtures, "fixture-tls", 3, []string{s.fixtureHost})
	s.coreImage = strings.TrimSpace(string(s.run(t, "../../scripts/e2e-core-image.sh", s.coreImage, s.id, s.temp)))
	if s.coreImage == "" {
		t.Fatal("missing trusted Core image")
	}
}

func (s *suite) fixtureCharts(t *testing.T) string {
	const revision = "9e5017242141d84edc727f352402cdd7694cc9cf"
	const digest = "ed38e80fea54e413487090a844d7a4b142be859b33c10481cad2100dc44f76b6"
	client := &http.Client{Timeout: time.Minute}
	archive := filepath.Join(s.temp, "fixtures.tar.gz")
	download := func() error {
		req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, "https://codeload.github.com/rhaf-ai/rhaf-portal-tests/tar.gz/"+revision, nil)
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
		hash := sha256.New()
		_, err = io.Copy(io.MultiWriter(file, hash), resp.Body)
		must(t, file.Close())
		if err == nil && fmt.Sprintf("%x", hash.Sum(nil)) != digest {
			t.Fatal("fixture archive checksum mismatch")
		}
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
	prefix := "rhaf-portal-tests-" + revision + "/fixtures/"
	s.run(t, "tar", "-xzf", archive, "-C", s.temp, "--strip-components=1",
		prefix+"fixture-quarkus-mcp-server/chart", prefix+"fixture-camel-jolokia/chart")
	return filepath.Join(s.temp, "fixtures")
}

func (s *suite) deployFixtures(t *testing.T) {
	if s.borrowed {
		s.namespace(t, s.fixtures)
	}
	root := s.fixtureCharts(t)
	for _, name := range []string{"plain", "secured", "camel"} {
		chart, image := "fixture-quarkus-mcp-server", option("RHAF_FIXTURE_IMAGE", quarkusImage)
		if name == "camel" {
			chart, image = "fixture-camel-jolokia", option("RHAF_CAMEL_IMAGE", camelImage)
		}
		if name == "secured" && s.borrowed {
			continue
		}
		args := []string{"template", name, filepath.Join(root, chart, "chart"), "--namespace", s.fixtures, "--set", "ingress.enabled=false", "--set-string", "image=" + image}
		if name != "camel" {
			args = append(args, "--set-string", "fixtureAuthToken=")
		}
		// Render the pinned charts locally. Add references before the first Pod starts.
		rendered := s.run(t, "helm", args...)
		dep, svc := &apps.Deployment{}, &v1.Service{}
		dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(rendered), 4096)
		must(t, dec.Decode(svc))
		must(t, dec.Decode(dep))
		if svc.Kind != "Service" || dep.Kind != "Deployment" || dep.Name != name || svc.Name != name || len(dep.Spec.Template.Spec.Containers) != 1 {
			t.Fatal("unexpected fixture chart layout")
		}
		dep.Namespace = s.fixtures
		svc.Namespace = s.fixtures
		spec := &dep.Spec.Template.Spec
		c := &spec.Containers[0]
		for _, v := range c.Env {
			if v.Name == "FIXTURE_AUTH_TOKEN" {
				t.Fatal("chart rendered a literal fixture token")
			}
		}
		if name == "secured" {
			s.input(t, &v1.Secret{Name: "fixture-token", Namespace: s.fixtures, Data: map[string][]byte{"token": s.token}})
			spec.Volumes = append(spec.Volumes, v1.Volume{Name: "tls", VolumeSource: v1.VolumeSource{Secret: &v1.SecretVolumeSource{SecretName: "fixture-tls"}}})
			c.VolumeMounts = append(c.VolumeMounts, v1.VolumeMount{Name: "tls", MountPath: "/tls", ReadOnly: true})
			c.Env = append(c.Env, v1.EnvVar{Name: "FIXTURE_AUTH_TOKEN", ValueFrom: &v1.EnvVarSource{SecretKeyRef: tokenRef("fixture-token")}},
				v1.EnvVar{Name: "QUARKUS_HTTP_SSL_CERTIFICATE_FILES", Value: "/tls/tls.crt"},
				v1.EnvVar{Name: "QUARKUS_HTTP_SSL_CERTIFICATE_KEY_FILES", Value: "/tls/tls.key"},
				v1.EnvVar{Name: "QUARKUS_HTTP_INSECURE_REQUESTS", Value: "disabled"})
			c.ReadinessProbe.HTTPGet.Scheme = v1.URISchemeHTTPS
			c.ReadinessProbe.HTTPGet.Port = intstr.FromInt32(8443)
			svc.Spec.Ports = []v1.ServicePort{{Name: "https", Port: 8443, TargetPort: intstr.FromInt32(8443)}}
		}
		must(t, s.Create(s.ctx, svc))
		must(t, s.Create(s.ctx, dep))
		s.poll(t, fmt.Sprintf("ready %s fixture", name), func() bool {
			d := &apps.Deployment{}
			return s.get(t, s.fixtures, name, d) && d.Status.ReadyReplicas == 1
		})
	}
}
