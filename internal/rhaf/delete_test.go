// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	deletionTestName   = "kafka-dev-mcp"
	deletionTestPath   = forwardsPath + "/" + deletionTestName
	deletionNotFound   = `{"data":null,"error":"forward registration not found"}`
	deletionFallback   = `{"data":null,"error":"Not Found"}`
	deletionEmptyList  = `{"data":[],"error":null}`
	deletionListedName = `{"data":[{"name":"kafka-dev-mcp","state":"deleting"}],"error":null}`
)

func TestGetForDeletionChecksRHAFAbsence(t *testing.T) {
	completed := strings.Replace(activeForward, `"active"`, `"deleted"`, 1)
	completed = strings.Replace(completed, "http://kafka-mcp.kafka-dev.svc:8080/mcp", "", 1)
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		collection string
		wantState  string
		wantError  bool
	}{
		{name: "namespace-only completion record", status: http.StatusOK, body: completed, wantState: StateDeleted},
		{name: "confirmed absence", status: http.StatusNotFound, body: deletionNotFound, collection: deletionEmptyList},
		{name: "collection still has the forward", status: http.StatusNotFound, body: deletionNotFound, collection: deletionListedName, wantError: true},
		{name: "fallback envelope", status: http.StatusNotFound, body: deletionFallback, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := deletionTestClient(t, http.MethodGet, tc.status, tc.body, tc.collection)
			forward, err := client.GetForDeletion(t.Context(), deletionTestName)
			if (err != nil) != tc.wantError {
				t.Fatalf("GetForDeletion error = %v, want error %t", err, tc.wantError)
			}
			if tc.wantState == "" && forward != nil || tc.wantState != "" && (forward == nil || forward.State != tc.wantState) {
				t.Fatalf("GetForDeletion forward = %+v, want state %q", forward, tc.wantState)
			}
		})
	}
}

func TestDeleteRequiresConfirmedCompletion(t *testing.T) {
	current := &Forward{
		ForwardRequest: ForwardRequest{Name: deletionTestName, NamespaceBase: "kafka-dev"},
		RegistrationID: "registration-123",
	}
	completed := strings.Replace(activeForward, `"active"`, `"deleted"`, 1)
	pending := strings.Replace(activeForward, `"active"`, `"deleting"`, 1)
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		collection    string
		wantCompleted bool
		wantError     bool
	}{
		{name: "complete", status: http.StatusOK, body: completed, wantCompleted: true},
		{
			name: "namespace-only complete", status: http.StatusOK, wantCompleted: true,
			body: strings.Replace(completed, "http://kafka-mcp.kafka-dev.svc:8080/mcp", "", 1),
		},
		{name: "pending", status: http.StatusAccepted, body: pending},
		{name: "pending with successful status", status: http.StatusOK, body: pending, wantError: true},
		{name: "completed with pending status", status: http.StatusAccepted, body: completed, wantError: true},
		{name: "active with successful status", status: http.StatusOK, body: activeForward, wantError: true},
		{
			name: "different registration", status: http.StatusOK, wantError: true,
			body: strings.Replace(completed, "registration-123", "replacement", 1),
		},
		{
			name: "different namespace base", status: http.StatusOK, wantError: true,
			body: strings.Replace(completed, `"namespaceBase": "kafka-dev"`, `"namespaceBase": "other"`, 1),
		},
		{
			name: "different name", status: http.StatusOK, wantError: true,
			body: strings.Replace(completed, deletionTestName, "other-mcp", 1),
		},
		{
			name: "duplicate state", status: http.StatusOK, wantError: true,
			body: strings.Replace(completed, `"state": "deleted"`, `"state": "active", "state": "deleted"`, 1),
		},
		{
			name: "confirmed absence", status: http.StatusNotFound, body: deletionNotFound,
			collection: deletionEmptyList, wantCompleted: true,
		},
		{
			name: "absence disagrees with collection", status: http.StatusNotFound, body: deletionNotFound,
			collection: deletionListedName, wantError: true,
		},
		{name: "JSON fallback", status: http.StatusNotFound, body: deletionFallback, wantError: true},
		{name: "proxy fallback", status: http.StatusNotFound, body: "404 page not found", wantError: true},
		{name: "ownership conflict", status: http.StatusConflict, wantError: true},
		{name: "persistence failure", status: http.StatusInternalServerError, wantError: true},
		{name: "persistence timeout", status: http.StatusGatewayTimeout, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := deletionTestClient(t, http.MethodDelete, tc.status, tc.body, tc.collection)
			completed, err := client.Delete(t.Context(), current)
			if completed != tc.wantCompleted || (err != nil) != tc.wantError {
				t.Fatalf("Delete = (%t, %v), want completed %t, error %t", completed, err, tc.wantCompleted, tc.wantError)
			}
		})
	}
}

func TestDeleteRequestDeadlineDoesNotComplete(t *testing.T) {
	client := New("http://127.0.0.1", nil)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	current := &Forward{
		ForwardRequest: ForwardRequest{Name: deletionTestName, NamespaceBase: "kafka-dev"},
		RegistrationID: "registration-123",
	}
	completed, err := client.Delete(ctx, current)
	if completed || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Delete = (%t, %v), want pending and deadline exceeded", completed, err)
	}
}

func deletionTestClient(t *testing.T, method string, status int, body, collection string) *Client {
	t.Helper()
	itemReads := 0
	collectionReads := 0
	t.Cleanup(func() {
		if itemReads != 1 || (collection != "") != (collectionReads == 1) || collectionReads > 1 {
			t.Errorf("item requests = %d, collection reads = %d, want one item request and collection read %t", itemReads, collectionReads, collection != "")
		}
	})
	transport := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == forwardsPath && r.Method == http.MethodGet {
			collectionReads++
			_, _ = io.WriteString(w, collection)

			return
		}
		itemReads++
		if r.Method != method || r.URL.Path != deletionTestPath || r.Body != nil || r.Header.Get("Accept") != jsonMediaType {
			t.Errorf("unexpected item request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})

	return New("http://core.example.test", &http.Client{Transport: transport})
}
