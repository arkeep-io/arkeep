package api

import (
	"context"
	"errors"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// quietCanceled returns logger with the errors of canceled requests logged at
// debug level. A client that goes away mid-request (a closed tab, a page left
// before its data arrived) cancels the request context, and every query still
// running for it fails with context.Canceled. Nothing is wrong then, and at
// error level those lines hide the errors that matter.
func quietCanceled(logger *zap.Logger) *zap.Logger {
	return logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
		return &canceledCore{Core: core}
	}))
}

// canceledCore writes an error entry whose error is context.Canceled at debug
// level, and drops it when debug is off. A deadline that ran out
// (context.DeadlineExceeded) stays an error: the server was too slow.
type canceledCore struct {
	zapcore.Core
}

func (c *canceledCore) With(fields []zapcore.Field) zapcore.Core {
	return &canceledCore{Core: c.Core.With(fields)}
}

func (c *canceledCore) Check(entry zapcore.Entry, checked *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if entry.Level != zapcore.ErrorLevel {
		return c.Core.Check(entry, checked)
	}
	// The fields are only known in Write.
	if c.Enabled(entry.Level) {
		return checked.AddCore(entry, c)
	}
	return checked
}

func (c *canceledCore) Write(entry zapcore.Entry, fields []zapcore.Field) error {
	if hasCanceledError(fields) {
		entry.Level = zapcore.DebugLevel
		entry.Stack = ""
	}
	// Check again: the core below may be off for the level, or split levels
	// over several outputs.
	if checked := c.Core.Check(entry, nil); checked != nil {
		checked.Write(fields...)
	}
	return nil
}

func hasCanceledError(fields []zapcore.Field) bool {
	for _, f := range fields {
		if f.Type != zapcore.ErrorType {
			continue
		}
		if err, ok := f.Interface.(error); ok && errors.Is(err, context.Canceled) {
			return true
		}
	}
	return false
}
