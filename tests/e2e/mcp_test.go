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
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	api "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	apps "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type result struct {
	ProtocolVersion string
	Tools           []struct {
		Name        string
		InputSchema struct {
			Properties struct{ Limit struct{ Maximum int } }
		}
	}
	Content []struct{ Text string }
	IsError bool
}

type session struct {
	suite   *suite
	url, id string
	client  *http.Client
	next    int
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
		config.RootCAs = x509.NewCertPool()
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

func (s *suite) session(t *testing.T, base string) *session {
	m := &session{suite: s, url: "https://" + s.host + "/" + base + "/mcp", client: s.ingressClient(t)}
	params := map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]string{}, "clientInfo": map[string]string{"name": "operator-e2e", "version": "1"}}
	if m.rpc(t, "initialize", params).ProtocolVersion != "2025-03-26" {
		t.Fatal("protocol negotiation failed")
	}
	m.rpc(t, "notifications/initialized", nil)
	return m
}

func (m *session) rpc(t *testing.T, method string, params any) result {
	t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	notification := method == "notifications/initialized"
	if !notification {
		m.next++
		req["id"] = m.next
	}
	if params != nil {
		req["params"] = params
	}
	data, err := json.Marshal(req)
	must(t, err)
	s := m.suite
	var resp *http.Response
	s.poll(t, "HTTPS "+method, func() bool {
		post, err := http.NewRequestWithContext(s.ctx, http.MethodPost, m.url, bytes.NewReader(data))
		must(t, err)
		post.Header.Set("Content-Type", "application/json")
		post.Header.Set("Accept", "application/json, text/event-stream")
		post.Header.Set("MCP-Protocol-Version", "2025-03-26")
		if m.id != "" {
			post.Header.Set("Mcp-Session-Id", m.id)
		}
		resp, err = m.client.Do(post)
		if err != nil {
			if method == "initialize" {
				return false
			}
			t.Fatalf("%s: %v", method, err)
		}
		if method == "initialize" && (resp.StatusCode == 404 || resp.StatusCode == 503 || resp.StatusCode == 502) {
			resp.Body.Close()
			return false
		}
		return true
	})
	defer resp.Body.Close()
	if notification && resp.StatusCode == 202 {
		return result{}
	}
	if notification || resp.StatusCode != 200 {
		t.Fatalf("%s: HTTP %d", method, resp.StatusCode)
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		m.id = id
	}
	body, err := io.ReadAll(resp.Body)
	must(t, err)
	r, err := parseResult(body, m.next)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return r
}

func parseResult(body []byte, id int) (result, error) {
	var response struct {
		ID     int
		Result *result
		Error  json.RawMessage
	}
	if !json.Valid(body) {
		for _, line := range bytes.Split(body, []byte("\n")) {
			if payload, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				var event struct{ ID int }
				if json.Unmarshal(payload, &event) == nil && event.ID == id {
					body = payload
					break
				}
			}
		}
	}
	if json.Unmarshal(body, &response) != nil || response.ID != id || response.Result == nil || response.Result.IsError || len(response.Error) > 0 {
		return result{}, fmt.Errorf("expected successful MCP response to request %d", id)
	}
	return *response.Result, nil
}

func (m *session) call(t *testing.T, name string, args map[string]string) result {
	return m.rpc(t, "tools/call", map[string]any{"name": name, "arguments": args})
}

func (s *suite) exercise(t *testing.T, kind string) {
	name := s.id + "-" + kind
	spec := api.RHAFMCPServerSpec{NamespaceBase: name, Address: "http://plain." + s.fixtures + ".svc:8181/mcp", Labels: map[string]string{"rhaf.portal/collection-id": "internal"}}
	switch kind {
	case "secured":
		binding := s.id
		spec.Address = "https://" + s.fixtureHost + ":8443/mcp"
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
	case "camel":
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
		for _, tool := range m.rpc(t, "tools/list", nil).Tools {
			tools[tool.Name] = true
		}
		if kind == "camel" {
			return tools["listMBeans"] && tools["readMBeanAttribute"]
		}
		return tools["read_state"]
	})
	if kind == "camel" {
		for _, item := range m.call(t, "listMBeans", map[string]string{}).Content {
			if strings.HasPrefix(item.Text, "org.apache.camel:") && strings.Contains(item.Text, "type=routes") {
				for _, state := range m.call(t, "readMBeanAttribute", map[string]string{"mbean": item.Text, "attribute": "State"}).Content {
					if state.Text == "Started" {
						return
					}
				}
			}
		}
		t.Fatal("no Started Camel route")
	}
	response := m.call(t, "read_state", map[string]string{"target": s.id})
	var state struct{ Target string }
	if len(response.Content) == 0 || json.Unmarshal([]byte(response.Content[0].Text), &state) != nil || state.Target != s.id {
		t.Fatal("unexpected read_state target")
	}
	if kind == "plain" || !s.borrowed {
		s.verifyFixture(t, kind, false)
	}
	if kind == "plain" && !s.borrowed {
		progressive := s.session(t, spec.NamespaceBase+"-progressive")
		for _, tool := range progressive.rpc(t, "tools/list", nil).Tools {
			if tool.Name == "search" && tool.InputSchema.Properties.Limit.Maximum == 25 {
				return
			}
		}
		t.Fatal("search tool did not advertise limit 25")
	}
}

func (s *suite) verifyFixture(t *testing.T, kind string, anonymous bool) {
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	port := int32(8181)
	protocol := "http://"
	if kind == "secured" {
		port = 8443
		protocol = "https://"
		pem, err := os.ReadFile(s.caFile)
		must(t, err)
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(pem)
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: s.fixtureHost, MinVersion: tls.VersionTLS12}}
	}
	addr := protocol + s.forward(t, s.fixtures, kind, port)
	req, err := http.NewRequestWithContext(s.ctx, "GET", addr+"/control/state", nil)
	must(t, err)
	if anonymous {
		req, err = http.NewRequestWithContext(s.ctx, "POST", addr+"/mcp", strings.NewReader("{}"))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
	} else if kind == "secured" {
		req.Header.Set("Authorization", "Bearer "+string(s.token))
	}
	resp, err := client.Do(req)
	must(t, err)
	defer resp.Body.Close()
	if anonymous {
		if resp.StatusCode != 401 {
			t.Fatalf("expected 401, got %d", resp.StatusCode)
		}
		return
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
	for _, name := range []string{"plain", "secured", "camel"} {
		if s.borrowed && name == "secured" {
			continue
		}
		d := &apps.Deployment{}
		if !s.get(t, s.fixtures, name, d) || d.Status.ReadyReplicas != 1 {
			t.Fatalf("upstream %s unavailable after finalization", name)
		}
	}
}
