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

// traceLevel is the zap level of logr verbosity 2. At this level the Core
// client logs each full HTTP request and response.
const traceLevel = zapcore.Level(-2)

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
	case "trace":
		level = traceLevel
	default:
		return logr.Logger{}, fmt.Errorf("LOG_LEVEL %q is not valid; use info, debug, or trace", value)
	}

	config := zap.NewProductionEncoderConfig()
	config.EncodeTime = zapcore.RFC3339TimeEncoder
	config.EncodeDuration = zapcore.StringDurationEncoder
	var encoder zapcore.Encoder
	switch value := getenv("LOG_FORMAT"); value {
	case "", "console":
		config.EncodeLevel = levelEncoder("TRACE", zapcore.CapitalLevelEncoder)
		encoder = zapcore.NewConsoleEncoder(config)
	case "json":
		config.EncodeLevel = levelEncoder("trace", zapcore.LowercaseLevelEncoder)
		encoder = zapcore.NewJSONEncoder(config)
	default:
		return logr.Logger{}, fmt.Errorf("LOG_FORMAT %q is not valid; use console or json", value)
	}

	sink := zapcore.AddSync(out)
	core := zapcore.NewCore(&ctrlzap.KubeAwareEncoder{Encoder: encoder}, sink, level)

	return zapr.NewLogger(zap.New(core, zap.ErrorOutput(sink))), nil
}

// levelEncoder names traceLevel, which zap otherwise writes as LEVEL(-2).
func levelEncoder(trace string, encode zapcore.LevelEncoder) zapcore.LevelEncoder {
	return func(level zapcore.Level, out zapcore.PrimitiveArrayEncoder) {
		if level == traceLevel {
			out.AppendString(trace)

			return
		}
		encode(level, out)
	}
}
