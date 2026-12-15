// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDelete(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status, exit int
		want         string
	}{
		{"complete", 200, 0, "deleted"},
		{"accepted", 202, 0, "cleanup pending"},
		{"absent before delete", 0, 3, "is absent"},
		{"absent during delete", 404, 3, "is absent"},
		{"conflict", 409, 1, "use get"},
		{"server failure", 500, 1, "logs"},
		{"timeout", 504, 1, "use list"},
		{"transport failure", -1, 1, "--core-url"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == testCollection:
					_, _ = io.WriteString(w, `{"data":[],"error":null}`)
					return
				case r.Method == http.MethodGet && r.URL.Path == testCollection+"/tools":
					reads.Add(1)
					if tc.status != 0 {
						_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, testForward)
						return
					}
				case r.Method == http.MethodDelete && r.URL.Path == testCollection+"/tools":
					deletes.Add(1)
					if reads.Load() != 1 {
						t.Error("DELETE without a single preflight read")
					}
					if tc.status == -1 {
						panic(http.ErrAbortHandler)
					}
					if tc.status != 404 && tc.status != 0 {
						w.WriteHeader(tc.status)
						switch tc.status {
						case 200, 202:
							state := "deleted"
							if tc.status == 202 {
								state = "deleting"
							}
							_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, strings.Replace(testForward, "active", state, 1))
						default:
							_, _ = io.WriteString(w, `{"data":null,"error":"failed"}`)
						}
						return
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"data":null,"error":"forward registration not found"}`)
			}))
			defer server.Close()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"delete", "tools", "--core-url", server.URL}, &stdout, &stderr)
			output, other := stdout.String(), stderr.String()
			if tc.exit != 0 {
				output, other = other, output
			}
			if code != tc.exit || other != "" || !strings.Contains(strings.ToLower(output), tc.want) {
				t.Errorf("exit = %d, stdout = %q, stderr = %q, want exit %d and %q", code, stdout.String(), stderr.String(), tc.exit, tc.want)
			}
			if got := deletes.Load(); got > 1 || (got == 1) != (tc.status != 0) {
				t.Errorf("DELETE count = %d", got)
			}
		})
	}
}

const detailedForward = `{"name":"tools","address":"http://upstream.example.test/mcp","namespaceBase":"demo",
 "conventionalNamespace":"demo-all","progressiveNamespace":"demo-progressive","registrationId":"id-1",
 "labels":{"zone":"west","app":"example"},"credentialBindings":{"invocation":"invoke-ref","discovery":"discover-ref"},
 "state":"active","available":true,"message":"ready"}`

func TestVerboseReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testCollection:
			_, _ = fmt.Fprintf(w, `{"data":[%s,%s],"error":null}`, detailedForward, testReservation)
		case testCollection + "/tools":
			_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, detailedForward)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"get", "tools", "--verbose"}, []string{`Registration ID: "id-1"`, "demo-all", "demo-progressive", `"app"="example" "zone"="west"`, `discovery="discover-ref" invocation="invoke-ref"`, "Available: true", `Message: "ready"`}},
		{[]string{"list", "--verbose"}, []string{"NAME STATE ADDRESS NAMESPACE BASE AVAILABLE REGISTRATION ID", `"cleanup" failedRegistrationCleanup - "reserved" - "id-2"`, `"tools" active "` + testAddress + `" "demo" true "id-1"`}},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append(tc.args, "--core-url", server.URL), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("%v exit = %d, stderr = %q", tc.args, code, stderr.String())
		}
		output := strings.Join(strings.Fields(stdout.String()), " ")
		for _, want := range tc.want {
			_, rest, ok := strings.Cut(output, want)
			if !ok {
				t.Fatalf("stdout = %q, want %q", stdout.String(), want)
			}
			output = rest
		}
	}
}

func TestWriteMetadata(t *testing.T) {
	for _, tc := range []struct {
		command, method  string
		flags            []string
		labels, bindings map[string]any
	}{
		{"create", "POST", []string{"--label", "a=x=y", "--label", "b=z", "--discovery-binding", "d", "--invocation-binding", "i"}, map[string]any{"a": "x=y", "b": "z"}, map[string]any{"discovery": "d", "invocation": "i"}},
		{"replace", "PUT", []string{"--label", "new=value", "--discovery-binding", "d"}, map[string]any{"new": "value"}, map[string]any{"discovery": "d", "invocation": "invoke-ref"}},
		{"replace", "PUT", []string{"--invocation-binding", "i"}, map[string]any{"app": "example", "zone": "west"}, map[string]any{"discovery": "discover-ref", "invocation": "i"}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && tc.command == "replace" {
					_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, detailedForward)
					return
				}
				want := map[string]any{"name": "tools", "address": testAddress, "namespaceBase": "demo", "labels": tc.labels, "credentialBindings": tc.bindings}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) || r.Method != tc.method {
					t.Errorf("%s body = %v, want %s %v, error = %v", r.Method, body, tc.method, want, err)
				}
				if tc.command == "create" {
					w.WriteHeader(http.StatusCreated)
				}
				want["registrationId"] = "id-1"
				want["state"] = "active"
				_ = json.NewEncoder(w).Encode(map[string]any{"data": want, "error": nil})
			}))
			defer server.Close()
			args := []string{tc.command, "tools", "--core-url", server.URL, "--address", testAddress, "--namespace-base", "demo"}
			var stderr bytes.Buffer
			if code := run(t.Context(), append(args, tc.flags...), io.Discard, &stderr); code != 0 {
				t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
			}
		})
	}
}

func TestInvalidCommandFlags(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("unexpected %s", r.URL.Path) }))
	defer server.Close()
	check := func(args ...string) {
		t.Helper()
		var stderr bytes.Buffer
		if code := run(t.Context(), append(args, "--core-url", server.URL), io.Discard, &stderr); code != 2 || stderr.Len() == 0 {
			t.Errorf("args = %v, exit = %d, stderr = %q", args, code, stderr.String())
		}
	}
	check("catalog", "tools")
	check("delete")
	check("delete", "tools", "--verbose")
	check("catalog", "--verbose")
	for _, command := range []string{"list", "get tools", "delete tools", "catalog"} {
		for _, flag := range []string{"--label=k=v", "--discovery-binding=d", "--invocation-binding=i", "--address=" + testAddress, "--namespace-base=demo"} {
			check(append(strings.Fields(command), flag)...)
		}
	}
	for _, command := range []string{"create", "replace"} {
		for _, flag := range []string{"--verbose", "--label=missing", "--label==value"} {
			check(command, "tools", "--address", testAddress, "--namespace-base", "demo", flag)
		}
	}
}

func TestCatalog(t *testing.T) {
	for _, tc := range []struct {
		status, data string
		want         []string
	}{
		{"loaded", `{"status":"loaded","message":null,"products":[
 {"id":"tools","displayName":"Tool Kit","links":[{"label":"Docs","url":"https://example.test/docs"},{"label":"Help","url":"https://example.test/help"}]},
 {"id":"other","displayName":"Another Product","links":[]}]}`, []string{"tools", "Tool Kit", "Docs", "https://example.test/docs", "Help", "https://example.test/help", "other", "Another Product"}},
		{"absent", `{"status":"absent","message":null,"products":[]}`, nil},
		{"invalid", `{"status":"invalid","message":"Catalog validation failed","products":[]}`, []string{"Catalog validation failed"}},
	} {
		t.Run(tc.status, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/rhaf/v1/catalog" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, tc.data)
			}))
			defer server.Close()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"catalog", "--core-url", server.URL}, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
			}
			for _, want := range append(tc.want, "Status: "+tc.status, "Message:") {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
			}
		})
	}
}

func TestDefaultReadOutput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testCollection {
			// The summary path must not decode the rest of each forward.
			_, _ = io.WriteString(w, `{"data":[{"name":"tools","state":"active","available":"unknown","labels":5}],"error":null}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, detailedForward)
	}))
	defer server.Close()
	for command, want := range map[string]string{
		"list":      "NAME     STATE\n\"tools\"  active\n",
		"get tools": "Name: \"tools\"\nState: active\nAddress: \"" + testAddress + "\"\nNamespace base: \"demo\"\n",
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), append(strings.Fields(command), "--core-url", server.URL), &stdout, &stderr); code != 0 || stdout.String() != want || stderr.Len() != 0 {
			t.Errorf("%s exit = %d, stdout = %q, stderr = %q, want %q", command, code, stdout.String(), stderr.String(), want)
		}
	}
}

func TestGetReportsOutputFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":%s,"error":null}`, detailedForward)
	}))
	defer server.Close()
	var stderr bytes.Buffer
	code := run(t.Context(), []string{"get", "tools", "--verbose", "--core-url", server.URL}, failingOutput{}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "test stdout write failure") {
		t.Errorf("exit = %d, stderr = %q", code, stderr.String())
	}
}

func TestCatalogServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/rhaf/v1/catalog" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"data":null,"error":"catalog read failed"}`)
	}))
	defer server.Close()

	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"catalog", "--core-url", server.URL}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "catalog failed") ||
		!strings.Contains(stderr.String(), "HTTP 500") {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}
