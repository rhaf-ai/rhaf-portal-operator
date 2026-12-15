// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"

	"github.com/go-logr/logr"
	"github.com/go-logr/zapr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

// newLogger creates the operator logger from LOG_LEVEL and LOG_FORMAT, read
// through getenv. Both are optional: the defaults are info level and the
// human-readable console format.
//
// The logger is built directly instead of with controller-runtime's zap.New:
// its production mode samples repeated messages, which drops lifecycle entries,
// and its development mode panics on a DPanic entry. The logger writes no stack
// traces, because error entries report reconcile conditions.
func newLogger(getenv func(string) string, out io.Writer) (logr.Logger, error) {
	var level zapcore.Level
	switch value := getenv("LOG_LEVEL"); value {
	case "", "info":
		level = zapcore.InfoLevel
	case "debug":
		level = zapcore.DebugLevel
	default:
		return logr.Logger{}, fmt.Errorf("LOG_LEVEL %q is not valid; use info or debug", value)
	}

	config := zap.NewProductionEncoderConfig()
	config.EncodeTime = zapcore.RFC3339TimeEncoder
	config.EncodeDuration = zapcore.StringDurationEncoder
	var encoder zapcore.Encoder
	switch value := getenv("LOG_FORMAT"); value {
	case "", "console":
		config.EncodeLevel = zapcore.CapitalLevelEncoder
		encoder = zapcore.NewConsoleEncoder(config)
	case "json":
		encoder = zapcore.NewJSONEncoder(config)
	default:
		return logr.Logger{}, fmt.Errorf("LOG_FORMAT %q is not valid; use console or json", value)
	}

	sink := zapcore.AddSync(out)
	core := zapcore.NewCore(&ctrlzap.KubeAwareEncoder{Encoder: encoder}, sink, level)

	return zapr.NewLogger(zap.New(core, zap.ErrorOutput(sink))), nil
}
