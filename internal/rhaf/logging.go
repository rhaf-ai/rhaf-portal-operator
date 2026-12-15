// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/go-logr/logr"
	ctrl "sigs.k8s.io/controller-runtime"
)

// maxCoreErrorLength limits the Core error message copied into logs.
const maxCoreErrorLength = 256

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
