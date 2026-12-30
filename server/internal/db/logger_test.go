package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	gormlogger "gorm.io/gorm/logger"
)

func TestZapGORMLogger_CanceledQueryIsNotAnError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want zapcore.Level
	}{
		{"canceled", fmt.Errorf("query: %w", context.Canceled), zapcore.DebugLevel},
		{"deadline exceeded", context.DeadlineExceeded, zapcore.ErrorLevel},
	} {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			l := newZapGORMLogger(zap.New(core), gormlogger.Warn)
			l.Trace(context.Background(), time.Now(), func() (string, int64) { return "SELECT 1", 0 }, tt.err)
			if logs.Len() != 1 || logs.All()[0].Level != tt.want {
				t.Errorf("logged %+v, want one entry at %s", logs.All(), tt.want)
			}
		})
	}
}
