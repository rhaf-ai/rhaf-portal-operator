// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNewLogger(t *testing.T) {
	for _, tc := range []struct {
		name      string
		env       map[string]string
		wantDebug bool
		wantTrace string
		wantJSON  bool
		wantError string
	}{
		{name: "defaults"},
		{name: "explicit info console", env: map[string]string{"LOG_LEVEL": "info", "LOG_FORMAT": "console"}},
		{name: "debug", env: map[string]string{"LOG_LEVEL": "debug"}, wantDebug: true},
		{name: "json", env: map[string]string{"LOG_FORMAT": "json"}, wantJSON: true},
		{name: "trace console", env: map[string]string{"LOG_LEVEL": "trace"}, wantDebug: true, wantTrace: "\tTRACE\t"},
		{
			name: "trace json", env: map[string]string{"LOG_LEVEL": "trace", "LOG_FORMAT": "json"},
			wantDebug: true, wantTrace: `"level":"trace"`, wantJSON: true,
		},
		{name: "invalid level", env: map[string]string{"LOG_LEVEL": "verbose"}, wantError: "LOG_LEVEL"},
		{name: "level is case-sensitive", env: map[string]string{"LOG_LEVEL": "DEBUG"}, wantError: "LOG_LEVEL"},
		{name: "invalid format", env: map[string]string{"LOG_FORMAT": "text"}, wantError: "LOG_FORMAT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger, err := newLogger(func(key string) string { return tc.env[key] }, &buf)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("newLogger error = %v, want an error about %s", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			logger.Info("info entry", "forward", "kafka-dev-mcp", "duration", 14*time.Millisecond)
			logger.V(1).Info("debug entry")
			logger.V(2).Info("trace entry")
			logger.Error(nil, "error entry")
			output := buf.String()
			lines := strings.Split(strings.TrimSpace(output), "\n")

			if strings.Contains(output, "debug entry") != tc.wantDebug {
				t.Errorf("debug entry present = %t, want %t:\n%s", !tc.wantDebug, tc.wantDebug, output)
			}
			wantLines := 2
			if tc.wantDebug {
				wantLines++
			}
			if tc.wantTrace != "" && len(lines) > 2 {
				wantLines++
				if traceLine := lines[2]; !strings.Contains(traceLine, "trace entry") || !strings.Contains(traceLine, tc.wantTrace) {
					t.Errorf("trace line = %s, want level %s", traceLine, tc.wantTrace)
				}
			}
			if len(lines) != wantLines {
				t.Errorf("got %d lines, want %d without stack traces:\n%s", len(lines), wantLines, output)
			}
			if !strings.Contains(lines[0], "kafka-dev-mcp") || !strings.Contains(lines[0], `"14ms"`) {
				t.Errorf("info entry lacks its fields or a readable duration: %s", lines[0])
			}
			if json.Valid([]byte(lines[0])) != tc.wantJSON {
				t.Errorf("first line JSON = %t, want %t: %s", !tc.wantJSON, tc.wantJSON, lines[0])
			}
		})
	}
}

func TestNewLoggerDoesNotSampleRepeatedEntries(t *testing.T) {
	var buf bytes.Buffer
	logger, err := newLogger(func(string) string { return "" }, &buf)
	if err != nil {
		t.Fatal(err)
	}
	const entries = 250
	for range entries {
		logger.Info("Created Core forward")
	}
	if got := strings.Count(buf.String(), "Created Core forward"); got != entries {
		t.Errorf("logged %d of %d repeated entries", got, entries)
	}
}
