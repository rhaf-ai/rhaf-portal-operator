// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	ctrl "sigs.k8s.io/controller-runtime"
)

// maxCoreErrorLength limits the Core error message copied into logs.
const maxCoreErrorLength = 256

// goUserAgent is the User-Agent that the Go HTTP/1.1 transport sends by default.
const goUserAgent = "Go-http-client/1.1"

// traceVerbosity is the logr verbosity of the full HTTP exchange. LOG_LEVEL=trace enables it.
const traceVerbosity = 2

// loggerFrom returns the reconcile logger from ctx, so lifecycle entries carry
// the controller, object, and reconcile ID of the caller.
func loggerFrom(ctx context.Context) logr.Logger {
	return ctrl.LoggerFrom(ctx).WithName("rhaf")
}

// logResult logs the outcome of one lifecycle operation. A failure is logged at
// info level with the HTTP status and Core error message when they are known.
// A success is logged at the given verbosity: 0 for changes, 1 for reads.
func logResult(ctx context.Context, start time.Time, err error, success, failure string, successLevel int, values ...any) {
	values = append(values, "duration", time.Since(start).Round(time.Millisecond))
	logger := loggerFrom(ctx)
	if err == nil {
		logger.V(successLevel).Info(success, values...)

		return
	}

	if status, ok := errors.AsType[*StatusError](err); ok {
		values = append(values, "statusCode", status.Code)
		if status.CoreError != "" {
			values = append(values, "coreError", status.CoreError)
		}
	}
	logger.Info(failure, append(values, "reason", err.Error())...)
}

// forwardLogValues returns the fields of a forward that are safe to log.
// Credential bindings are references to bindings loaded by Core, not secrets.
func forwardLogValues(forward *Forward) []any {
	return []any{
		"registrationId", forward.RegistrationID,
		"state", forward.State,
		"address", forward.Address,
		"namespaceBase", forward.NamespaceBase,
		"labels", forward.Labels,
		"discoveryBinding", forward.CredentialBindings.Discovery,
		"invocationBinding", forward.CredentialBindings.Invocation,
	}
}

// logEnvelope logs the envelope shape and the Core error message at debug
// level. The data payload is not logged because it can contain fields outside
// this contract.
func logEnvelope(ctx context.Context, envelope forwardEnvelope, size int) {
	values := []any{
		"bytes", size,
		"hasData", len(envelope.Data) > 0 && string(envelope.Data) != "null",
		"hasError", len(envelope.Error) > 0 && string(envelope.Error) != "null",
	}
	if message := envelopeErrorMessage(envelope); message != "" {
		values = append(values, "coreError", truncate(message))
	}
	loggerFrom(ctx).V(1).Info("Read Core response envelope", values...)
}

func truncate(message string) string {
	if len(message) <= maxCoreErrorLength {
		return message
	}

	return strings.ToValidUTF8(message[:maxCoreErrorLength], "") + "..."
}

// traceRequest logs the request with the headers that the client sets, and a
// curl command that sends an equivalent request. The Go transport also adds
// Host, Content-Length, User-Agent, and Accept-Encoding; the curl command sets
// the same User-Agent and asks for compression. Trace entries include headers
// and bodies, so enable them only to debug.
func traceRequest(ctx context.Context, request *http.Request, body []byte) {
	logger := loggerFrom(ctx).V(traceVerbosity)
	if !logger.Enabled() {
		return
	}
	logger.Info("Sending Core HTTP request", "method", request.Method, "url", request.URL.String(),
		"headers", request.Header, "body", string(body), "curl", curlCommand(request, body))
}

// traceResponse logs the full response. It reads at most one byte more than
// the response size limit and keeps the body readable for the caller. Closing
// the body still closes the original response body.
func traceResponse(ctx context.Context, method, endpoint string, response *http.Response) {
	logger := loggerFrom(ctx).V(traceVerbosity)
	if !logger.Enabled() {
		return
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseSize+1))
	body := data
	if len(body) > maxResponseSize {
		body = body[:maxResponseSize]
	}
	// Go removes Content-Encoding from Header when it decompresses a gzip body.
	values := []any{
		"method", method, "url", endpoint, "statusCode", response.StatusCode,
		"headers", response.Header, "uncompressed", response.Uncompressed, "body", string(body),
		"bodyTruncated", len(data) > maxResponseSize,
	}
	if err != nil {
		values = append(values, "readError", err.Error())
	}
	logger.Info("Received Core HTTP response", values...)
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(data), response.Body), response.Body}
}

// curlCommand returns a shell command that sends an equivalent request with curl.
func curlCommand(request *http.Request, body []byte) string {
	command := []string{"curl", "-sS", "-i", "--compressed", "-A", shellQuote(goUserAgent), "-X", request.Method}
	for _, name := range slices.Sorted(maps.Keys(request.Header)) {
		for _, value := range request.Header[name] {
			command = append(command, "-H", shellQuote(name+": "+value))
		}
	}
	if body != nil {
		command = append(command, "--data-raw", shellQuote(string(body)))
	}

	return strings.Join(append(command, shellQuote(request.URL.String())), " ")
}

// shellQuote quotes value for a POSIX shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
