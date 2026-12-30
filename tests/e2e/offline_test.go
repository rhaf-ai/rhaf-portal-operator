// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "k8s.io/api/core/v1"
	ext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestOfflineHelm(t *testing.T) {
	t.Setenv("KUBECONFIG", "/dev/null")
	out, err := command(t.Context(), "helm", "template", "test", "../../charts/"+operatorName, "--include-crds", "--set", "logFormat=json").Output()
	must(t, err)
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	crds := map[string]ext.ResourceScope{}
	found := false
	for {
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Scope    ext.ResourceScope
				Template v1.PodTemplateSpec
			}
		}
		err = dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		must(t, err)
		switch doc.Kind {
		case "CustomResourceDefinition":
			crds[doc.Metadata.Name] = doc.Spec.Scope
		case "Deployment":
			for _, c := range doc.Spec.Template.Spec.Containers {
				for _, v := range c.Env {
					if c.Name == "manager" && v.Name == "LOG_FORMAT" && v.Value == "json" {
						found = true
					}
				}
			}
		}
	}
	if crds["rhafportalcores.rhaf.ai.redhat.com"] != ext.ClusterScoped || crds["rhafmcpservers.rhaf.ai.redhat.com"] != ext.NamespaceScoped || !found {
		t.Fatal("missing CRD scope or Helm log format override")
	}
}

func TestOfflineIngressSession(t *testing.T) {
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "offline", Version: "1"}, nil)
	mcpServer.AddTool(&mcp.Tool{
		Name: "echo", InputSchema: map[string]any{"type": "object"},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(req.Params.Arguments)}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Errorf("wrong Host %q or SNI %q", r.Host, r.TLS.ServerName)
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/mcp", http.StatusFound)
			return
		}
		// Model an ingress forwarding to the SDK server on loopback.
		r.Host = "localhost"
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	secret := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ingress", Name: "default-tls"},
		Type:       v1.SecretTypeTLS,
		Data:       map[string][]byte{v1.TLSCertKey: certificate, v1.TLSPrivateKeyKey: []byte("unused-test-key")},
	}
	configMap := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ingress", Name: "default-ca"},
		Data:       map[string]string{"ca.crt": string(certificate)},
	}
	s := &suite{ctx: t.Context(), temp: t.TempDir(), Client: fake.NewClientBuilder().WithObjects(secret, configMap).Build()}
	for _, ref := range []string{"ingress/secret/default-tls", "ingress/configmap/default-ca"} {
		s.loadIngressTrust(t, ref)
		trust, err := os.ReadFile(s.caFile)
		must(t, err)
		if !bytes.Equal(trust, certificate) {
			t.Fatalf("expected only the public certificate from %s in the trust file", ref)
		}
	}
	client := newIngressClient(t, server.Listener.Addr().String(), s.caFile)
	session, err := connectMCP(t.Context(), "https://example.com/mcp", client)
	must(t, err)
	defer func() { must(t, session.Close()) }()
	if session.InitializeResult().ProtocolVersion != mcpProtocolVersion {
		t.Fatal("unexpected protocol version")
	}
	tools, err := session.ListTools(t.Context(), nil)
	must(t, err)
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "echo" {
		t.Fatal("expected echo tool")
	}
	content := s.call(t, session, "echo", map[string]string{"value": "hello"})
	var echoed struct{ Value string }
	if len(content) != 1 || json.Unmarshal([]byte(content[0]), &echoed) != nil || echoed.Value != "hello" {
		t.Fatal("unexpected echo tool response")
	}
	resp, err := client.Get("https://example.com/redirect")
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatal("ingress client followed a redirect")
	}

	wrongHost, err := client.Get("https://wrong.example/mcp")
	if wrongHost != nil {
		wrongHost.Body.Close()
	}
	var mismatch x509.HostnameError
	if !errors.As(err, &mismatch) {
		t.Fatalf("expected a hostname mismatch, got %v", err)
	}
}

func TestOfflineIngressTLS(t *testing.T) {
	hosts := []string{"core.example.test", "fixture.example.test"}
	generated := &suite{temp: t.TempDir(), id: "offline"}
	generated.generateIngressTLS(t, hosts)
	bundle, err := os.ReadFile(generated.caFile)
	must(t, err)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		t.Fatal("missing generated trust anchor")
	}
	certFile := filepath.Join(t.TempDir(), "ingress.pem")
	combined := append(bytes.Clone(generated.ingressTLS[v1.TLSCertKey]), bundle...)
	combined = append(combined, generated.ingressTLS[v1.TLSPrivateKeyKey]...)
	must(t, os.WriteFile(certFile, combined, 0600))
	t.Setenv("E2E_TLS_CERT_FILE", certFile)
	t.Setenv("E2E_TLS_KEY_FILE", "")
	supplied := &suite{temp: t.TempDir()}
	supplied.configureIngressTLS(t, hosts)
	suppliedTrust, err := os.ReadFile(supplied.caFile)
	must(t, err)
	if !bytes.Equal(suppliedTrust, bundle) {
		t.Fatal("expected the supplied root to be used as trust material")
	}

	for _, material := range []map[string][]byte{generated.ingressTLS, supplied.ingressTLS} {
		pair, err := tls.X509KeyPair(material[v1.TLSCertKey], material[v1.TLSPrivateKeyKey])
		must(t, err)
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		must(t, err)
		for _, host := range hosts {
			_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: host})
			must(t, err)
		}
		if bytes.Contains(material[v1.TLSCertKey], []byte("PRIVATE KEY")) {
			t.Fatal("certificate chain contains a private key")
		}
	}
}
