// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	ext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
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

func TestOfflineResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"JSON", `{"id":2,"result":{"content":[]}}`, true},
		{"event stream", "event: message\ndata: {\"id\":2,\"result\":{}}\n\n", true},
		{"wrong ID", `{"id":3,"result":{}}`, false},
		{"tool error", `{"id":2,"result":{"isError":true}}`, false},
		{"protocol error", `{"id":2,"error":{"code":-1}}`, false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseResult([]byte(tc.body), 2)
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}

func TestOfflineIngressSession(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Errorf("wrong Host %q or SNI %q", r.Host, r.TLS.ServerName)
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/mcp", http.StatusFound)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json, text/event-stream" {
			t.Error("unexpected MCP method or headers")
		}
		var rpc struct{ Method string }
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "test-session")
			io.WriteString(w, `{"id":1,"result":{"protocolVersion":"2025-03-26"}}`)
		case "notifications/initialized":
			if r.Header.Get("Mcp-Session-Id") != "test-session" {
				t.Error("missing session ID")
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("unexpected method %q", rpc.Method)
		}
	}))
	defer server.Close()
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	must(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
	client := newIngressClient(t, server.Listener.Addr().String(), caFile)
	m := session{suite: &suite{ctx: t.Context(), timeout: 3 * time.Second}, url: "https://example.com/mcp", client: client}
	if m.rpc(t, "initialize", nil).ProtocolVersion != "2025-03-26" {
		t.Fatal("unexpected protocol version")
	}
	m.rpc(t, "notifications/initialized", nil)
	resp, err := client.Get("https://example.com/redirect")
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatal("ingress client followed a redirect")
	}
}
