package api

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestQuietCanceled(t *testing.T) {
	tests := []struct {
		name  string
		level zapcore.Level // lowest level the logger is on for
		err   error
		want  []zapcore.Level
	}{
		{"canceled with debug on", zapcore.DebugLevel, fmt.Errorf("agents: list: %w", context.Canceled), []zapcore.Level{zapcore.DebugLevel}},
		{"canceled with debug off", zapcore.InfoLevel, fmt.Errorf("agents: list: %w", context.Canceled), nil},
		{"deadline exceeded", zapcore.InfoLevel, context.DeadlineExceeded, []zapcore.Level{zapcore.ErrorLevel}},
		{"other error", zapcore.InfoLevel, errors.New("disk full"), []zapcore.Level{zapcore.ErrorLevel}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(tt.level)
			logger := quietCanceled(zap.New(core)).Named("api").With(zap.String("k", "v"))
			logger.Error("failed to list agents", zap.Error(tt.err))

			var got []zapcore.Level
			for _, e := range logs.All() {
				got = append(got, e.Level)
				if e.ContextMap()["k"] != "v" || e.LoggerName != "api" {
					t.Errorf("entry lost its context: %+v", e)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("levels = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("other levels are untouched", func(t *testing.T) {
		core, logs := observer.New(zapcore.InfoLevel)
		logger := quietCanceled(zap.New(core))
		logger.Warn("w", zap.Error(context.Canceled))
		logger.Info("i")
		if logs.Len() != 2 {
			t.Errorf("logged %d entries, want 2", logs.Len())
		}
	})
}

// TestCanceledRequestIsNotLoggedAsError runs a handler against a real database
// for a client that is already gone, and for one whose request ran out of time.
func TestCanceledRequestIsNotLoggedAsError(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	late, cancelLate := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelLate()

	for _, tt := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"client went away", canceled, 0},
		{"request ran out of time", late, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps := newTestDeps(t)
			core, logs := observer.New(zapcore.InfoLevel)
			h := NewAgentHandler(deps.agents, deps.policies, deps.dests, nil, deps.audit, quietCanceled(zap.New(core)))

			h.List(httptest.NewRecorder(), httptest.NewRequestWithContext(tt.ctx, "GET", "/api/v1/agents", nil))

			if got := logs.FilterLevelExact(zapcore.ErrorLevel).Len(); got != tt.want {
				t.Errorf("logged %d errors, want %d: %+v", got, tt.want, logs.All())
			}
		})
	}
}
