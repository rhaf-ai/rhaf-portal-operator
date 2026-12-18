// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

// Package rhaf implements the Core forward lifecycle and catalog HTTP APIs.
package rhaf

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	forwardsPath        = "/api/rhaf/v1/forwards"
	requestTimeout      = 30 * time.Second
	maxResponseSize     = 1 << 20
	internalLabelPrefix = "rhaf.internal/"
	jsonMediaType       = "application/json"
	forwardNotFound     = "forward registration not found"
)

// Forward states from the Core lifecycle contract.
const (
	StateRegistering               = "registering"
	StateActive                    = "active"
	StateFailedRegistrationCleanup = "failedRegistrationCleanup"
	StateDeleting                  = "deleting"
	StateDeleted                   = "deleted"
)

// CredentialBindings references bindings already loaded by Core.
type CredentialBindings struct {
	Discovery  string `json:"discovery,omitempty"`
	Invocation string `json:"invocation,omitempty"`
}

// ForwardRequest describes the desired configuration of one named forward.
type ForwardRequest struct {
	Name               string             `json:"name"`
	Address            string             `json:"address"`
	NamespaceBase      string             `json:"namespaceBase"`
	Labels             map[string]string  `json:"labels,omitempty"`
	CredentialBindings CredentialBindings `json:"credentialBindings,omitzero"`
}

// Forward contains the configuration, opaque identity, and lifecycle state read
// from Core. Availability, presentation details, and diagnostics do not affect
// configuration comparison.
type Forward struct {
	ForwardRequest

	RegistrationID        string `json:"registrationId"`
	State                 string `json:"state"`
	ConventionalNamespace string `json:"conventionalNamespace"`
	ProgressiveNamespace  string `json:"progressiveNamespace"`
	Available             *bool  `json:"available"`
	Message               string `json:"message"`
}

// Matches reports whether the stored desired configuration equals this request.
func (request ForwardRequest) Matches(current *Forward) bool {
	if request.Name != current.Name || request.Address != current.Address || request.NamespaceBase != current.NamespaceBase ||
		request.CredentialBindings != current.CredentialBindings {
		return false
	}

	for key, want := range request.Labels {
		if got, ok := current.Labels[key]; !ok || got != want {
			return false
		}
	}
	for key := range current.Labels {
		if _, ok := request.Labels[key]; !ok && !strings.HasPrefix(key, internalLabelPrefix) {
			return false
		}
	}

	return true
}

// StatusError reports a status outside the expected lifecycle response.
// Core response bodies are excluded from error messages. CoreError holds the
// truncated Core error message for logs.
type StatusError struct {
	Method    string
	Code      int
	CoreError string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("Core lifecycle %s returned HTTP %d", e.Method, e.Code)
}

// Client sends requests to the RHAF Core management listener.
type Client struct {
	collection string
	catalog    string
	bindings   string
	httpClient http.Client
}

// New creates a client for a Core management base URL. Pass nil to use the
// standard HTTP transport. The client does not follow redirects.
func New(baseURL string, httpClient *http.Client) *Client {
	var boundedClient http.Client
	if httpClient != nil {
		boundedClient = *httpClient
	}
	if boundedClient.Timeout <= 0 || boundedClient.Timeout > requestTimeout {
		boundedClient.Timeout = requestTimeout
	}
	boundedClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	baseURL = strings.TrimRight(baseURL, "/")

	return &Client{
		collection: baseURL + forwardsPath,
		catalog:    baseURL + "/api/rhaf/v1/catalog",
		bindings:   baseURL + "/api/v1/bindings",
		httpClient: boundedClient,
	}
}

// ForwardSummary identifies a forward or namespace-only reservation in the collection.
type ForwardSummary struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// List reads the forward collection, including namespace-only reservations.
func (c *Client) List(ctx context.Context) ([]ForwardSummary, error) {
	start := time.Now()
	forwards, err := list(ctx, c, func(entry ForwardSummary) ForwardSummary { return entry })
	values := []any{"method", http.MethodGet, "endpoint", c.collection}
	if err == nil {
		values = append(values, "count", len(forwards))
	}
	logResult(ctx, start, err, "Read Core forward collection", "Cannot read Core forward collection", 1, values...)

	return forwards, err
}

// ListVerbose reads full forward records, including namespace-only reservations.
func (c *Client) ListVerbose(ctx context.Context) ([]Forward, error) {
	return list(ctx, c, func(entry Forward) ForwardSummary {
		return ForwardSummary{Name: entry.Name, State: entry.State}
	})
}

func list[T any](ctx context.Context, c *Client, summary func(T) ForwardSummary) ([]T, error) {
	response, err := c.do(ctx, http.MethodGet, c.collection, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, newStatusError(ctx, http.MethodGet, response.StatusCode, response.Body)
	}

	var envelope struct {
		Data  []T            `json:"data"`
		Error jsontext.Value `json:"error"`
	}
	if err := jsonv2.UnmarshalRead(response.Body, &envelope); err != nil || envelope.Data == nil || envelope.Error.Kind() != 'n' {
		return nil, withCause("invalid Core forward collection envelope", err)
	}
	for _, item := range envelope.Data {
		entry := summary(item)
		if entry.Name == "" || !validForwardState(entry.State) {
			return nil, errors.New("invalid name or state in Core forward collection entry")
		}
	}

	return envelope.Data, nil
}

// Get reads a forward by name. A nil result and nil error mean confirmed absence.
func (c *Client) Get(ctx context.Context, name string) (*Forward, error) {
	return c.get(ctx, name, false)
}

// GetForDeletion reads a forward and confirms absence only on a lifecycle-specific
// 404 corroborated by the forward collection.
func (c *Client) GetForDeletion(ctx context.Context, name string) (*Forward, error) {
	return c.get(ctx, name, true)
}

func (c *Client) get(ctx context.Context, name string, forDeletion bool) (*Forward, error) {
	start := time.Now()
	endpoint := c.itemURL(name)
	values := []any{"forward", name, "method", http.MethodGet, "endpoint", endpoint}

	current, err := c.request(ctx, http.MethodGet, endpoint, name, http.StatusOK, nil, forDeletion)
	if err == nil && current == nil {
		// Core's fallback route can return the same JSON envelope as an item 404.
		// Verify that the lifecycle collection exists and agrees before acting on absence.
		err = c.verifyAbsence(ctx, name)
	}
	success := "Core forward is absent"
	if current != nil {
		success = "Read Core forward"
		values = append(values, forwardLogValues(current)...)
	}
	logResult(ctx, start, err, success, "Cannot read Core forward", 1, values...)
	if err != nil {
		return nil, err
	}

	return current, nil
}

// Create registers a new forward. A 202 cleanup response is returned as an error.
func (c *Client) Create(ctx context.Context, desired ForwardRequest) error {
	return c.write(ctx, http.MethodPost, c.collection, http.StatusCreated, desired, "Created Core forward", "Cannot create Core forward")
}

// Replace applies desired configuration to an existing forward.
func (c *Client) Replace(ctx context.Context, desired ForwardRequest) error {
	return c.write(ctx, http.MethodPut, c.itemURL(desired.Name), http.StatusOK, desired, "Replaced Core forward", "Cannot replace Core forward")
}

// Delete requests cleanup by name and reports whether Core confirmed completion
// for the observed registration. Core's DELETE API does not enforce a registration
// ID precondition. Optional callbacks run only if the DELETE returned a 404
// and the collection confirmed absence.
func (c *Client) Delete(ctx context.Context, current *Forward, onAbsent ...func()) (bool, error) {
	if current == nil || current.Name == "" || current.RegistrationID == "" || current.NamespaceBase == "" {
		return false, errors.New("delete requires an observed Core forward identity")
	}
	start := time.Now()
	endpoint := c.itemURL(current.Name)
	completed, absent, err := c.delete(ctx, endpoint, current)
	success := "Core accepted forward deletion; cleanup is pending"
	switch {
	case absent:
		success = "Core forward is already absent"
		for _, notify := range onAbsent {
			notify()
		}
	case completed:
		success = "Deleted Core forward"
	}
	logResult(ctx, start, err, success, "Cannot delete Core forward", 0,
		"forward", current.Name, "registrationId", current.RegistrationID, "method", http.MethodDelete, "endpoint", endpoint)

	return completed, err
}

// delete sends the DELETE request and reports (completed, absent). absent means
// that Core no longer has the forward.
func (c *Client) delete(ctx context.Context, endpoint string, current *Forward) (bool, bool, error) {
	response, err := c.do(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusNotFound {
		data := readBody(ctx, response.Body)
		if !isMissingEnvelope(ctx, bytes.NewReader(data), true) {
			return false, false, newStatusError(ctx, http.MethodDelete, response.StatusCode, bytes.NewReader(data))
		}
		err := c.verifyAbsence(ctx, current.Name)

		return err == nil, err == nil, err
	}

	var expectedState string
	switch response.StatusCode {
	case http.StatusOK:
		expectedState = StateDeleted
	case http.StatusAccepted:
		expectedState = StateDeleting
	default:
		return false, false, newStatusError(ctx, http.MethodDelete, response.StatusCode, response.Body)
	}

	forward, err := readForward(ctx, response.Body, current.Name, true)
	if err != nil {
		return false, false, fmt.Errorf("invalid Core lifecycle DELETE response: %w", err)
	}
	if forward.RegistrationID != current.RegistrationID || forward.NamespaceBase != current.NamespaceBase {
		return false, false, errors.New("core lifecycle DELETE returned a different registration")
	}
	if forward.State != expectedState {
		return false, false, errors.New("core lifecycle DELETE returned a state inconsistent with its status")
	}

	return forward.State == StateDeleted, false, nil
}

func (c *Client) itemURL(name string) string {
	return c.collection + "/" + url.PathEscape(name)
}

func (c *Client) write(ctx context.Context, method, endpoint string, status int, desired ForwardRequest, success, failure string) error {
	start := time.Now()
	current, err := c.writeRequest(ctx, method, endpoint, status, desired)
	values := []any{"forward", desired.Name, "method", method, "endpoint", endpoint}
	if current != nil {
		values = append(values, forwardLogValues(current)...)
	}
	if status, ok := errors.AsType[*StatusError](err); ok && status.Code == http.StatusAccepted {
		// Core is completing lifecycle work, such as cleanup of a failed registration.
		failure = "Core accepted the forward request; lifecycle work is pending"
	}
	logResult(ctx, start, err, success, failure, 0, values...)

	return err
}

func (c *Client) writeRequest(ctx context.Context, method, endpoint string, status int, desired ForwardRequest) (*Forward, error) {
	body, err := json.Marshal(desired)
	if err != nil {
		return nil, fmt.Errorf("encode Core lifecycle %s request: %w", method, err)
	}
	current, err := c.request(ctx, method, endpoint, desired.Name, status, body, false)
	if err != nil {
		return nil, err
	}
	if current.State != StateActive || !desired.Matches(current) {
		return current, fmt.Errorf("core lifecycle %s response did not confirm the desired active registration", method)
	}

	return current, nil
}

type forwardEnvelope struct {
	Data  json.RawMessage `json:"data"`
	Error json.RawMessage `json:"error"`
}

func (c *Client) do(ctx context.Context, method, endpoint string, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("build Core lifecycle %s request: %w", method, err)
	}
	request.Header.Set("Accept", jsonMediaType)
	if body != nil {
		request.Header.Set("Content-Type", jsonMediaType)
		// Leave retries of writes to the reconciler, after it reads Core state.
		request.GetBody = nil
	}

	traceRequest(ctx, request, body)
	start := time.Now()
	response, err := c.httpClient.Do(request)
	values := []any{"method", method, "endpoint", endpoint, "duration", time.Since(start).Round(time.Millisecond)}
	if err != nil {
		loggerFrom(ctx).V(1).Info("Core lifecycle request failed", append(values, "reason", err.Error())...)

		return nil, fmt.Errorf("core lifecycle %s request failed: %w", method, err)
	}
	loggerFrom(ctx).V(1).Info("Received Core lifecycle response", append(values, "statusCode", response.StatusCode)...)
	traceResponse(ctx, method, endpoint, response)

	return response, nil
}

// newStatusError reads the Core error message from the body of an unexpected response.
func newStatusError(ctx context.Context, method string, code int, body io.Reader) *StatusError {
	statusError := &StatusError{Method: method, Code: code}
	if envelope, err := readEnvelope(ctx, body, false); err == nil {
		statusError.CoreError = truncate(envelopeErrorMessage(envelope))
	}

	return statusError
}

// readBody reads at most one byte more than the response size limit, so a
// later readEnvelope call still rejects an oversize body.
func readBody(ctx context.Context, body io.Reader) []byte {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseSize+1))
	if err != nil {
		loggerFrom(ctx).V(1).Info("Cannot read Core response body", "reason", err.Error(), "bytesRead", len(data))
	}

	return data
}

func envelopeErrorMessage(envelope forwardEnvelope) string {
	var message string
	if json.Unmarshal(envelope.Error, &message) != nil {
		return ""
	}

	return message
}

func (c *Client) request(ctx context.Context, method, endpoint, name string, status int, body []byte, forDeletion bool) (*Forward, error) {
	response, err := c.do(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != status {
		var body io.Reader = response.Body
		if method == http.MethodGet && response.StatusCode == http.StatusNotFound {
			data := readBody(ctx, response.Body)
			if isMissingEnvelope(ctx, bytes.NewReader(data), forDeletion) {
				return nil, nil
			}
			body = bytes.NewReader(data)
		}

		return nil, newStatusError(ctx, method, response.StatusCode, body)
	}

	forward, err := readForward(ctx, response.Body, name, forDeletion)
	if err != nil {
		return nil, fmt.Errorf("invalid Core lifecycle %s response: %w", method, err)
	}
	allowEmptyAddress := method == http.MethodGet && (reservationState(forward.State) ||
		forDeletion && forward.State == StateDeleted)
	if forward.Address == "" && !allowEmptyAddress {
		return nil, fmt.Errorf("invalid Core lifecycle %s response: forward address is empty", method)
	}

	return forward, nil
}

func (c *Client) verifyAbsence(ctx context.Context, name string) error {
	response, err := c.do(ctx, http.MethodGet, c.collection, nil)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return newStatusError(ctx, http.MethodGet, response.StatusCode, response.Body)
	}

	decoder := jsontext.NewDecoder(response.Body)
	if token, err := decoder.ReadToken(); err != nil || token.Kind() != '{' {
		return withCause("invalid core lifecycle collection envelope", err)
	}
	var sawData, sawNullError bool
	for decoder.PeekKind() != '}' {
		key, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		switch key.String() {
		case "data":
			if err := verifyCollectionNames(ctx, decoder, name); err != nil {
				return err
			}
			sawData = true
		case "error":
			token, err := decoder.ReadToken()
			if err != nil || token.Kind() != 'n' {
				return withCause("invalid core lifecycle collection error field", err)
			}
			sawNullError = true
		default:
			if err := decoder.SkipValue(); err != nil {
				return err
			}
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return err
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) || !sawData || !sawNullError {
		if errors.Is(err, io.EOF) {
			err = nil
		}

		return withCause("invalid core lifecycle collection envelope", err)
	}

	return nil
}

// verifyCollectionNames consumes one entry at a time so memory use does not grow with the number of forwards.
func verifyCollectionNames(ctx context.Context, decoder *jsontext.Decoder, name string) error {
	if token, err := decoder.ReadToken(); err != nil || token.Kind() != '[' {
		return withCause("invalid core lifecycle collection data", err)
	}
	count := 0
	for decoder.PeekKind() != ']' {
		var entry struct {
			Name string `json:"name"`
		}
		if err := jsonv2.UnmarshalDecode(decoder, &entry); err != nil {
			return err
		}
		if entry.Name == "" {
			return errors.New("core lifecycle collection returned a forward without a name")
		}
		if entry.Name == name {
			return errors.New("core lifecycle item and collection reads disagree")
		}
		count++
	}
	_, err := decoder.ReadToken()
	loggerFrom(ctx).V(1).Info("Read Core forward collection for an absence check", "forward", name, "count", count)

	return err
}

func isMissingEnvelope(ctx context.Context, body io.Reader, forDeletion bool) bool {
	envelope, err := readEnvelope(ctx, body, forDeletion)
	if err != nil || string(envelope.Data) != "null" {
		return false
	}
	message := envelopeErrorMessage(envelope)

	return message != "" && (!forDeletion || message == forwardNotFound)
}

func readForward(ctx context.Context, body io.Reader, name string, strict bool) (*Forward, error) {
	envelope, err := readEnvelope(ctx, body, strict)
	if err != nil {
		return nil, err
	}
	var data struct {
		Forward

		Address  *string             `json:"address"`
		Bindings *CredentialBindings `json:"credentialBindings"`
	}
	if string(envelope.Error) != "null" || decodeLifecycleJSON(envelope.Data, &data, strict) != nil ||
		data.Name != name || data.Address == nil || data.NamespaceBase == "" || data.RegistrationID == "" ||
		data.Labels == nil || data.Bindings == nil {
		return nil, errors.New("invalid forward data")
	}

	if !validForwardState(data.State) {
		return nil, errors.New("invalid forward state")
	}
	data.Forward.Address = *data.Address
	data.CredentialBindings = *data.Bindings

	return &data.Forward, nil
}

func reservationState(state string) bool {
	return state == StateRegistering || state == StateFailedRegistrationCleanup || state == StateDeleting
}

func validForwardState(state string) bool {
	switch state {
	case StateRegistering, StateActive, StateFailedRegistrationCleanup, StateDeleting, StateDeleted:
		return true
	default:
		return false
	}
}

func readEnvelope(ctx context.Context, body io.Reader, strict bool) (forwardEnvelope, error) {
	var envelope forwardEnvelope
	logger := loggerFrom(ctx).V(1)
	data, err := io.ReadAll(io.LimitReader(body, maxResponseSize+1))
	if err != nil {
		logger.Info("Cannot read Core response body", "reason", err.Error(), "bytesRead", len(data))

		return envelope, errors.New("cannot read lifecycle response body")
	}
	if len(data) > maxResponseSize {
		logger.Info("Core response body exceeds the size limit", "limitBytes", maxResponseSize)

		return envelope, errors.New("cannot read lifecycle response body")
	}
	if decodeLifecycleJSON(data, &envelope, strict) != nil {
		logger.Info("Core response body is not a JSON envelope", "bytes", len(data))

		return envelope, errors.New("invalid lifecycle response envelope")
	}
	logEnvelope(ctx, envelope, len(data))

	return envelope, nil
}

func decodeLifecycleJSON(data []byte, target any, strict bool) error {
	if strict {
		return jsonv2.Unmarshal(data, target)
	}

	return json.Unmarshal(data, target)
}

// withCause adds a cause that can be nil when the failed check does not come from an error.
func withCause(message string, cause error) error {
	if cause == nil {
		return errors.New(message)
	}

	return fmt.Errorf("%s: %w", message, cause)
}
