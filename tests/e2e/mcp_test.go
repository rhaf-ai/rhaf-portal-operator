// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	api "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	apps "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Import trust material through the Kubernetes API rather than the HTTPS endpoint under test.
func (s *suite) loadIngressTrust(t *testing.T, ref string) {
	t.Helper()
	parts := strings.Split(ref, "/")
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		t.Fatal("E2E_INGRESS_TRUST_SOURCE must be namespace/type/name with type configmap or secret")
	}
	namespace, kind, name := parts[0], parts[1], parts[2]
	var data []byte
	switch kind {
	case "configmap":
		configMap := &v1.ConfigMap{}
		if !s.get(t, namespace, name, configMap) {
			t.Fatalf("ingress trust ConfigMap %s/%s was not found", namespace, name)
		}
		data = []byte(configMap.Data["ca.crt"])
	case "secret":
		secret := &v1.Secret{}
		if !s.get(t, namespace, name, secret) {
			t.Fatalf("ingress trust Secret %s/%s was not found", namespace, name)
		}
		data = secret.Data["ca.crt"]
		if len(data) == 0 {
			data = secret.Data[v1.TLSCertKey]
		}
	default:
		t.Fatalf("unsupported ingress trust source type %q, want configmap or secret", kind)
	}
	var trust []byte
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			cert, err := x509.ParseCertificate(block.Bytes)
			must(t, err)
			trust = append(trust, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})...)
		}
	}
	if len(trust) == 0 {
		t.Fatalf("ingress trust source %s contains no public certificates", ref)
	}

	s.caFile = filepath.Join(s.temp, "ingress-trust.crt")
	must(t, os.WriteFile(s.caFile, trust, 0600))
}

func (s *suite) ingressClient(t *testing.T) *http.Client {
	t.Helper()
	var target string
	if svc := os.Getenv("E2E_INGRESS_SERVICE"); svc != "" {
		ns, name, ok := strings.Cut(svc, "/")
		if !ok || ns == "" || name == "" {
			t.Fatal("E2E_INGRESS_SERVICE must be namespace/name")
		}
		target = s.forward(t, ns, name, 443)
	} else if ip := os.Getenv("E2E_INGRESS_IP"); ip != "" {
		target = net.JoinHostPort(strings.Trim(ip, "[]"), "443")
	}
	return newIngressClient(t, target, s.caFile)
}

func newIngressClient(t *testing.T, target, caFile string) *http.Client {
	t.Helper()
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		must(t, err)
		config.RootCAs, err = x509.SystemCertPool()
		must(t, err)
		if !config.RootCAs.AppendCertsFromPEM(pem) {
			t.Fatal("no certificates in ingress CA file")
		}
	}
	transport := &http.Transport{TLSClientConfig: config}
	if target != "" {
		// Override only the TCP destination. Host and TLS SNI use the Ingress name.
		var dialer net.Dialer
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, target)
		}
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (s *suite) checkManagementIngress(t *testing.T, host string) {
	client := s.ingressClient(t)
	s.poll(t, "management HTTPS on "+host, func() bool {
		req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, "https://"+host+"/api/rhaf/v1/forwards", nil)
		must(t, err)
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

const mcpProtocolVersion = "2025-03-26"

func connectMCP(ctx context.Context, endpoint string, httpClient *http.Client) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "operator-e2e", Version: "1"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1,
	}, &mcp.ClientSessionOptions{ProtocolVersion: mcpProtocolVersion})
}

func (s *suite) session(t *testing.T, base string) *mcp.ClientSession {
	t.Helper()
	client := s.ingressClient(t)
	endpoint := "https://" + s.host + "/" + base + "/mcp"
	var session *mcp.ClientSession
	s.poll(t, "MCP initialization at "+endpoint, func() bool {
		ctx, cancel := context.WithTimeout(s.ctx, client.Timeout)
		defer cancel()
		var err error
		session, err = connectMCP(ctx, endpoint, client)
		if err != nil {
			t.Log(err)
		}
		return err == nil
	})
	t.Cleanup(func() { _ = session.Close() })
	if session.InitializeResult().ProtocolVersion != mcpProtocolVersion {
		t.Fatal("protocol negotiation failed")
	}
	return session
}

func (s *suite) call(t *testing.T, session *mcp.ClientSession, name string, args map[string]string) []string {
	t.Helper()
	result, err := session.CallTool(s.ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	must(t, err)
	if result.IsError {
		t.Fatalf("MCP tool %s returned an error", name)
	}
	var texts []string
	for _, item := range result.Content {
		if content, ok := item.(*mcp.TextContent); ok {
			texts = append(texts, content.Text)
		}
	}
	return texts
}

func (s *suite) exercise(t *testing.T, kind string) {
	name := s.id + "-" + kind
	spec := api.RHAFMCPServerSpec{NamespaceBase: name, Address: "http://" + quarkusFixture + "." + s.fixtures + ".svc:8181/mcp", Labels: map[string]string{"rhaf.portal/collection-id": "internal"}}
	switch kind {
	case securedFixture:
		binding := s.id
		spec.Address = "https://" + s.fixtureHostname(securedFixture) + "/mcp"
		if s.borrowed {
			name = os.Getenv("E2E_AUTH_FORWARD")
			binding = os.Getenv("E2E_AUTH_BINDING")
			spec.Address = os.Getenv("E2E_AUTH_URL")
			upstream, err := url.Parse(spec.Address)
			if binding == "" || name == "" || err != nil || upstream.Scheme != "https" || upstream.Hostname() == "" || upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" {
				t.Error("existing Core needs E2E_AUTH_FORWARD, E2E_AUTH_BINDING and E2E_AUTH_URL for authenticated coverage")
				return
			}
		} else {
			s.verifyFixture(t, kind, true)
		}
		spec.CredentialBindings = &api.CredentialBindings{Discovery: binding, Invocation: binding}
	case camelFixture:
		spec.Address = "http://camel." + s.fixtures + ".svc:8779/mcp"
		spec.Labels = map[string]string{"rhaf.portal/product-id": "fixture-camel-jolokia"}
	}
	management := rhaf.New("http://"+s.forward(t, s.ns, "rhaf-core-management", s.core.Spec.Management.Port), http.DefaultClient)
	before, err := management.Get(s.ctx, name)
	must(t, err)
	if before != nil {
		t.Fatal("existing forward name collision")
	}
	server := &api.RHAFMCPServer{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.fixtures}, Spec: spec}
	must(t, s.Create(s.ctx, server))
	s.servers = append(s.servers, server)
	last := ""
	s.poll(t, "Registered=True for "+kind, func() bool {
		live := &api.RHAFMCPServer{}
		if !s.get(t, s.fixtures, name, live) || live.UID != server.UID {
			t.Fatal("MCP declaration changed identity")
		}
		for _, c := range live.Status.Conditions {
			if c.Type == "Registered" && c.Reason != last {
				last = c.Reason
				t.Logf("Registered=%s (%s)", c.Status, last)
			}
		}
		return live.Status.ObservedGeneration == live.Generation && condition(live.Status.Conditions, live.Generation, "Registered", metav1.ConditionTrue, "Registered")
	})
	list, err := management.List(s.ctx)
	must(t, err)
	active := false
	for _, f := range list {
		if f.Name == name && f.State == rhaf.StateActive {
			active = true
		}
	}
	actual, err := management.Get(s.ctx, name)
	must(t, err)
	if !active || actual == nil || actual.Address != spec.Address || actual.NamespaceBase != spec.NamespaceBase || actual.Labels["rhaf.operator/source-uid"] != string(server.UID) {
		t.Fatal("forward differs from declaration")
	}
	for k, v := range spec.Labels {
		if actual.Labels[k] != v {
			t.Fatal("missing user label")
		}
	}
	m := s.session(t, spec.NamespaceBase+"-all")
	tools := map[string]bool{}
	s.poll(t, "tool discovery for "+kind, func() bool {
		for tool, err := range m.Tools(s.ctx, nil) {
			must(t, err)
			tools[tool.Name] = true
		}
		if kind == camelFixture {
			return tools["listMBeans"] && tools["readMBeanAttribute"]
		}
		return tools["read_state"]
	})
	if kind == camelFixture {
		for _, item := range s.call(t, m, "listMBeans", map[string]string{}) {
			if strings.HasPrefix(item, "org.apache.camel:") && strings.Contains(item, "type=routes") {
				for _, state := range s.call(t, m, "readMBeanAttribute", map[string]string{"mbean": item, "attribute": "State"}) {
					if state == "Started" {
						return
					}
				}
			}
		}
		t.Fatal("no Started Camel route")
	}
	response := s.call(t, m, "read_state", map[string]string{"target": s.id})
	var state struct{ Target string }
	if len(response) == 0 || json.Unmarshal([]byte(response[0]), &state) != nil || state.Target != s.id {
		t.Fatal("unexpected read_state target")
	}
	if kind == quarkusFixture || !s.borrowed {
		s.verifyFixture(t, kind, false)
	}
	if kind == quarkusFixture && !s.borrowed {
		progressive := s.session(t, spec.NamespaceBase+"-progressive")
		for tool, err := range progressive.Tools(s.ctx, nil) {
			must(t, err)
			if tool.Name != "search" {
				continue
			}
			var schema struct {
				Properties struct{ Limit struct{ Maximum int } }
			}
			data, err := json.Marshal(tool.InputSchema)
			must(t, err)
			must(t, json.Unmarshal(data, &schema))
			if schema.Properties.Limit.Maximum == 25 {
				return
			}
		}
		t.Fatal("search tool did not advertise limit 25")
	}
}

func (s *suite) verifyFixture(t *testing.T, kind string, anonymous bool) {
	t.Helper()
	if anonymous {
		client := s.ingressClient(t)
		s.poll(t, "secured fixture HTTPS", func() bool {
			req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, "https://"+s.fixtureHostname(kind)+"/mcp", strings.NewReader("{}"))
			must(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Log(err)
				return false
			}
			defer resp.Body.Close()
			return resp.StatusCode == http.StatusUnauthorized
		})
		return
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	addr := "http://" + s.forward(t, s.fixtures, kind, 8181)
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, addr+"/control/state", nil)
	must(t, err)
	if kind == securedFixture {
		req.Header.Set("Authorization", "Bearer "+string(s.token))
	}
	resp, err := client.Do(req)
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fixture control state returned HTTP %d", resp.StatusCode)
	}
	var state struct {
		Observations []struct{ Tool, Target, Outcome string }
	}
	must(t, json.NewDecoder(resp.Body).Decode(&state))
	for _, o := range state.Observations {
		if o.Tool == "read_state" && o.Target == s.id && o.Outcome == "success" {
			return
		}
	}
	t.Fatal("fixture did not observe the call")
}

// Verify the operator completes cleanup while the upstream and Core are live.
func (s *suite) finalize(t *testing.T) {
	management := rhaf.New("http://"+s.forward(t, s.ns, "rhaf-core-management", s.core.Spec.Management.Port), http.DefaultClient)
	for len(s.servers) > 0 {
		server := s.servers[0]
		s.remove(t, server)
		s.servers = s.servers[1:]
		forward, err := management.GetForDeletion(s.ctx, server.Name)
		must(t, err)
		if forward != nil && forward.State != rhaf.StateDeleted {
			t.Fatalf("registration %s survived its CR", server.Name)
		}
	}
	for _, name := range []string{quarkusFixture, securedFixture, camelFixture} {
		if s.borrowed && name == securedFixture {
			continue
		}
		d := &apps.Deployment{}
		if !s.get(t, s.fixtures, name, d) || d.Status.ReadyReplicas != 1 {
			t.Fatalf("upstream %s unavailable after finalization", name)
		}
	}
}
