// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"unicode/utf8"

	"go.uber.org/zap/zapcore"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func captureLogs(t *testing.T) (context.Context, func() []map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	logger := zap.New(zap.WriteTo(&buf), zap.UseDevMode(true), zap.JSONEncoder()).WithValues("RHAFMCPServer", "team-a/kafka")

	return ctrl.LoggerInto(t.Context(), logger), func() []map[string]any {
		t.Helper()
		var entries []map[string]any
		decoder := json.NewDecoder(&buf)
		for {
			var entry map[string]any
			err := decoder.Decode(&entry)
			if errors.Is(err, io.EOF) {
				return entries
			}
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries, entry)
		}
	}
}

func findEntry(t *testing.T, entries []map[string]any, message string) map[string]any {
	t.Helper()
	for _, entry := range entries {
		if entry["msg"] == message {
			return entry
		}
	}
	t.Fatalf("no log entry %q in %v", message, entries)

	return nil
}

func TestLifecycleCallsLogOutcome(t *testing.T) {
	desired := ForwardRequest{
		Name: "kafka-dev-mcp", Address: "http://kafka-mcp.kafka-dev.svc:8080/mcp", NamespaceBase: "kafka-dev",
		Labels: map[string]string{"rhaf.portal/product-id": "kafka"}, CredentialBindings: CredentialBindings{Discovery: "kafka-token"},
	}
	current := &Forward{ForwardRequest: desired, RegistrationID: "registration-123"}
	conflict := `{"data":null,"error":"namespace base kafka-dev is owned by another forward"}`
	deleteCall := func(want bool) func(context.Context, *Client) error {
		return func(ctx context.Context, c *Client) error {
			completed, err := c.Delete(ctx, current)
			if err == nil && completed != want {
				return errors.New("unexpected Delete completion result")
			}
			return err
		}
	}
	getCall := func(ctx context.Context, c *Client) error {
		_, err := c.Get(ctx, desired.Name)
		return err
	}
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		collection  string
		wantErr     bool
		call        func(context.Context, *Client) error
		wantMessage string
		wantLevel   string
		wantFields  map[string]any
	}{
		{
			name: "create", status: http.StatusCreated, body: activeForward,
			call:        func(ctx context.Context, c *Client) error { return c.Create(ctx, desired) },
			wantMessage: "Created Core forward", wantLevel: "info",
			wantFields: map[string]any{"method": http.MethodPost, "registrationId": "registration-123"},
		},
		{
			name: "replace", status: http.StatusOK, body: activeForward,
			call:        func(ctx context.Context, c *Client) error { return c.Replace(ctx, desired) },
			wantMessage: "Replaced Core forward", wantLevel: "info",
			wantFields: map[string]any{"method": http.MethodPut, "endpoint": "http://core.test/api/rhaf/v1/forwards/kafka-dev-mcp"},
		},
		{
			name: "delete completed", status: http.StatusOK, body: strings.Replace(activeForward, `"active"`, `"deleted"`, 1),
			call:        deleteCall(true),
			wantMessage: "Deleted Core forward", wantLevel: "info",
			wantFields: map[string]any{"method": http.MethodDelete, "registrationId": "registration-123"},
		},
		{
			name: "delete pending", status: http.StatusAccepted, body: strings.Replace(activeForward, `"active"`, `"deleting"`, 1),
			call:        deleteCall(false),
			wantMessage: "Core accepted forward deletion; cleanup is pending", wantLevel: "info",
		},
		{
			name: "delete already absent", status: http.StatusNotFound, body: deletionNotFound, collection: deletionEmptyList,
			call:        deleteCall(true),
			wantMessage: "Core forward is already absent", wantLevel: "info",
		},
		{
			name: "delete fallback 404", status: http.StatusNotFound, body: deletionFallback, wantErr: true,
			call:        deleteCall(false),
			wantMessage: "Cannot delete Core forward", wantLevel: "info",
			wantFields: map[string]any{"statusCode": float64(http.StatusNotFound), "coreError": "Not Found"},
		},
		{
			name: "read", status: http.StatusOK, body: activeForward, call: getCall,
			wantMessage: "Read Core forward", wantLevel: "debug",
			wantFields: map[string]any{"state": StateActive},
		},
		{
			name: "read absent", status: http.StatusNotFound, body: deletionNotFound, collection: deletionEmptyList, call: getCall,
			wantMessage: "Core forward is absent", wantLevel: "debug",
		},
		{
			name: "read 404 without a missing envelope", status: http.StatusNotFound, body: `{"data":{},"error":"gateway route missing"}`,
			wantErr: true, call: getCall,
			wantMessage: "Cannot read Core forward", wantLevel: "info",
			wantFields: map[string]any{"statusCode": float64(http.StatusNotFound), "coreError": "gateway route missing"},
		},
		{
			name: "create pending cleanup", status: http.StatusAccepted, wantErr: true,
			body:        strings.Replace(activeForward, `"active"`, `"failedRegistrationCleanup"`, 1),
			call:        func(ctx context.Context, c *Client) error { return c.Create(ctx, desired) },
			wantMessage: "Core accepted the forward request; lifecycle work is pending", wantLevel: "info",
			wantFields: map[string]any{"statusCode": float64(http.StatusAccepted)},
		},
		{
			name: "create conflict", status: http.StatusConflict, body: conflict, wantErr: true,
			call:        func(ctx context.Context, c *Client) error { return c.Create(ctx, desired) },
			wantMessage: "Cannot create Core forward", wantLevel: "info",
			wantFields: map[string]any{
				"statusCode": float64(http.StatusConflict),
				"coreError":  "namespace base kafka-dev is owned by another forward",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == forwardsPath {
					_, _ = io.WriteString(w, tc.collection)
					return
				}
				w.Header().Set("X-Core-Secret", "header-must-not-be-logged")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			ctx, readLogs := captureLogs(t)
			err := tc.call(ctx, New("http://core.test", &http.Client{Transport: transport}))
			if (err != nil) != tc.wantErr {
				t.Fatalf("call error = %v, want error %t", err, tc.wantErr)
			}
			entries := readLogs()
			for _, entry := range entries {
				line, _ := json.Marshal(entry)
				if strings.Contains(string(line), "header-must-not-be-logged") || strings.Contains(string(line), "conventionalNamespace") {
					t.Errorf("log entry includes a response header or body field: %s", line)
				}
			}

			entry := findEntry(t, entries, tc.wantMessage)
			if entry["level"] != tc.wantLevel {
				t.Errorf("level = %v, want %s", entry["level"], tc.wantLevel)
			}
			if entry["forward"] != desired.Name || entry["RHAFMCPServer"] != "team-a/kafka" || entry["duration"] == nil {
				t.Errorf("entry %v lacks the forward name, reconcile context, or duration", entry)
			}
			for key, want := range tc.wantFields {
				if entry[key] != want {
					t.Errorf("%s = %v, want %v", key, entry[key], want)
				}
			}

			response := findEntry(t, entries, "Received Core lifecycle response")
			if response["level"] != "debug" || response["statusCode"] != float64(tc.status) || response["endpoint"] == nil {
				t.Errorf("request entry = %v, want debug level with status %d and endpoint", response, tc.status)
			}
		})
	}
}

func TestStatusErrorTruncatesCoreMessage(t *testing.T) {
	// The one-byte prefix puts the cut inside a two-byte rune.
	message := "x" + strings.Repeat("é", maxCoreErrorLength)
	transport := handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"data":null,"error":"`+message+`"}`)
	})
	_, err := New("http://core.test", &http.Client{Transport: transport}).List(t.Context())

	var statusError *StatusError
	if !errors.As(err, &statusError) {
		t.Fatalf("List error = %v, want StatusError", err)
	}
	if len(statusError.CoreError) > maxCoreErrorLength+len("...") || !strings.HasSuffix(statusError.CoreError, "...") ||
		!utf8.ValidString(statusError.CoreError) {
		t.Errorf("CoreError = %q (%d bytes), want valid UTF-8 of at most %d bytes with a truncation marker",
			statusError.CoreError, len(statusError.CoreError), maxCoreErrorLength+3)
	}
	if strings.Contains(err.Error(), "é") {
		t.Errorf("Error() = %q includes the Core response body", err.Error())
	}
}

type closeRecorder struct {
	io.Reader

	closed bool
}

func (body *closeRecorder) Close() error {
	body.closed = true

	return nil
}

func TestTraceLogsReproducibleHTTPExchange(t *testing.T) {
	desired := ForwardRequest{
		Name: "kafka-dev-mcp", Address: "http://kafka-mcp.kafka-dev.svc:8080/mcp", NamespaceBase: "kafka-dev",
		Labels: map[string]string{"rhaf.portal/product-id": "kafka"}, CredentialBindings: CredentialBindings{Discovery: "kafka-token"},
	}
	wantBody, err := json.Marshal(desired)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		verbosity zapcore.Level
		wantTrace bool
	}{
		{name: "trace", verbosity: zapcore.Level(-traceVerbosity), wantTrace: true},
		{name: "debug", verbosity: zapcore.DebugLevel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body *closeRecorder
			transport := lifecycleTransport(func(*http.Request) (*http.Response, error) {
				body = &closeRecorder{Reader: strings.NewReader(activeForward)}
				return &http.Response{
					StatusCode: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
				}, nil
			})
			var buf bytes.Buffer
			logger := zap.New(zap.WriteTo(&buf), zap.JSONEncoder(), zap.Level(tc.verbosity))
			ctx := ctrl.LoggerInto(t.Context(), logger)

			if err := New("http://core.test", &http.Client{Transport: transport}).Create(ctx, desired); err != nil {
				t.Fatalf("Create after tracing the response = %v", err)
			}
			if !body.closed {
				t.Error("the original response body was not closed")
			}
			if strings.Contains(buf.String(), "Core HTTP") != tc.wantTrace {
				t.Fatalf("trace entries present = %t, want %t:\n%s", !tc.wantTrace, tc.wantTrace, buf.String())
			}
			if !tc.wantTrace {
				return
			}

			var request, response map[string]any
			for line := range strings.Lines(buf.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatal(err)
				}
				switch entry["msg"] {
				case "Sending Core HTTP request":
					request = entry
				case "Received Core HTTP response":
					response = entry
				}
			}
			wantCurl := "curl -sS -i --compressed -A 'Go-http-client/1.1' -X POST -H 'Accept: application/json' -H 'Content-Type: application/json' --data-raw '" +
				string(wantBody) + "' 'http://core.test/api/rhaf/v1/forwards'"
			if request["curl"] != wantCurl || request["body"] != string(wantBody) {
				t.Errorf("request entry = %v, want curl %s", request, wantCurl)
			}
			if response["body"] != activeForward || response["statusCode"] != float64(http.StatusCreated) || response["headers"] == nil ||
				response["method"] != http.MethodPost || response["bodyTruncated"] != false {
				t.Errorf("response entry = %v, want the full response", response)
			}
		})
	}
}

type lifecycleTransport func(*http.Request) (*http.Response, error)

func (fn lifecycleTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestShellQuoteRoundTrips(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is not available")
	}
	value := `{"labels":{"owner":"o'brien"},"cmd":"$(id) ` + "`id`" + ` \n"}`
	output, err := exec.CommandContext(t.Context(), shell, "-c", "printf %s "+shellQuote(value)).Output()
	if err != nil || string(output) != value {
		t.Errorf("sh printed %q, %v; want %q", output, err, value)
	}
}

// Trace reads the response body before the client does. The client must still
// see the same bytes: the size limit and the Core error message still apply.
func TestTraceKeepsResponseLimitsAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		wantCoreError string
		wantTruncated bool
	}{
		{name: "oversize body", status: http.StatusOK, body: activeForward + strings.Repeat(" ", maxResponseSize), wantTruncated: true},
		{name: "conflict", status: http.StatusConflict, body: `{"data":null,"error":"namespace base is taken"}`, wantCoreError: "namespace base is taken"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			var buf bytes.Buffer
			ctx := ctrl.LoggerInto(t.Context(), zap.New(zap.WriteTo(&buf), zap.JSONEncoder(), zap.Level(zapcore.Level(-traceVerbosity))))
			_, err := New("http://core.test", &http.Client{Transport: transport}).Get(ctx, "kafka-dev-mcp")
			if err == nil {
				t.Fatal("Get succeeded, want an error")
			}
			if statusError, ok := errors.AsType[*StatusError](err); ok != (tc.wantCoreError != "") ||
				ok && statusError.CoreError != tc.wantCoreError {
				t.Errorf("Get error = %#v, want Core error %q", err, tc.wantCoreError)
			}

			var response map[string]any
			for line := range strings.Lines(buf.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatal(err)
				}
				if entry["msg"] == "Received Core HTTP response" {
					response = entry
				}
			}
			body, _ := response["body"].(string)
			if response["bodyTruncated"] != tc.wantTruncated || len(body) > maxResponseSize {
				t.Errorf("trace entry has bodyTruncated = %v and %d body bytes, want truncated %t within the limit",
					response["bodyTruncated"], len(body), tc.wantTruncated)
			}
		})
	}
}
