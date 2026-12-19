// Package diagnostics is the only place that writes process logs.
//
// It is a thin adapter over log/slog. Every event is a method with typed
// arguments: closed enums, bools, and non-negative numbers. There is no entry
// point that accepts a free string, error, slog.Attr, or key/value list, so
// secrets and personal values in errors, paths, or request data cannot reach
// the output.
package diagnostics

import (
	"context"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/AkatukiSora/personal-os/internal/version"
)

// Level is the minimum severity written. The zero value is info.
type Level uint8

const (
	LevelInfo Level = iota
	LevelDebug
	LevelWarn
	LevelError
)

// ParseLevel accepts only the four level names; empty means info. The caller
// must not echo an invalid value.
func ParseLevel(value string) (Level, bool) {
	switch value {
	case "", "info":
		return LevelInfo, true
	case "debug":
		return LevelDebug, true
	case "warn":
		return LevelWarn, true
	case "error":
		return LevelError, true
	}
	return LevelInfo, false
}

func (l Level) slog() slog.Level {
	switch l {
	case LevelDebug:
		return slog.LevelDebug
	case LevelWarn:
		return slog.LevelWarn
	case LevelError:
		return slog.LevelError
	}
	return slog.LevelInfo
}

// Event and component names are unexported constants: callers cannot choose
// them, so the set stays closed without a second enum.
const (
	componentStartup = "startup"
	componentHTTP    = "http"
	componentDB      = "db"
	componentFetcher = "fetcher"

	eventStartupStarted   = "startup.started"
	eventConfigValidated  = "config.validated"
	eventStartupFailed    = "startup.failed"
	eventDBConnected      = "db.connected"
	eventDBSchemaChecked  = "db.schema_checked"
	eventHTTPListening    = "http.listening"
	eventShutdownStarted  = "shutdown.started"
	eventShutdownComplete = "shutdown.completed"
	eventShutdownFailed   = "shutdown.failed"
	eventFetchLoopStopped = "fetch.loop_stopped"
)

type Logger struct {
	logger *slog.Logger
}

// New writes one JSON object per line to out.
func New(out io.Writer, level Level) *Logger {
	return &Logger{logger: slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{
		Level: level.slog(),
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if len(groups) == 0 && attr.Key == slog.TimeKey {
				return slog.Time(slog.TimeKey, attr.Value.Time().UTC())
			}
			return attr
		},
	}))}
}

// NewStdout is the production sink.
func NewStdout(level Level) *Logger {
	return New(os.Stdout, level)
}

func (l *Logger) emit(level slog.Level, event, component string, attrs ...slog.Attr) {
	all := append([]slog.Attr{slog.String("event", event), slog.String("component", component)}, attrs...)
	l.logger.LogAttrs(context.Background(), level, event, all...)
}

func (l *Logger) StartupStarted(build version.Build) {
	l.emit(slog.LevelInfo, eventStartupStarted, componentStartup,
		slog.String("build_revision", build.Revision()),
		slog.String("go_version", build.GoVersion()),
		// The final image digest cannot be embedded in the binary that is in it.
		slog.String("image_digest_state", "unavailable"))
}

func (l *Logger) ConfigValidated(googleEnabled bool) {
	l.emit(slog.LevelInfo, eventConfigValidated, componentStartup, slog.Bool("google_enabled", googleEnabled))
}

func (l *Logger) ConfigItemValidated(item ConfigItem) {
	l.emit(slog.LevelDebug, eventConfigValidated, componentStartup, slog.String("config_item", item.name()))
}

func (l *Logger) StartupConfigFailed(item ConfigItem, validation Validation, reason Reason) {
	l.emit(slog.LevelError, eventStartupFailed, componentStartup,
		slog.String("config_item", item.name()),
		slog.String("validation", validation.name()),
		slog.String("reason", reason.name()))
}

func (l *Logger) StartupDatabaseFailed(operation Operation, reason Reason) {
	l.emit(slog.LevelError, eventStartupFailed, componentDB,
		slog.String("operation", operation.name()), slog.String("reason", reason.name()))
}

func (l *Logger) StartupFailed(operation Operation, reason Reason) {
	l.emit(slog.LevelError, eventStartupFailed, componentStartup,
		slog.String("operation", operation.name()), slog.String("reason", reason.name()))
}

func (l *Logger) DBConnected(operation Operation) {
	l.emit(slog.LevelInfo, eventDBConnected, componentDB, slog.String("operation", operation.name()))
}

func (l *Logger) DBSchemaChecked(operation Operation) {
	l.emit(slog.LevelInfo, eventDBSchemaChecked, componentDB, slog.String("operation", operation.name()))
}

// HTTPListening is written after the listener is bound, not when it is configured.
func (l *Logger) HTTPListening() {
	l.emit(slog.LevelInfo, eventHTTPListening, componentHTTP)
}

func (l *Logger) ShutdownStarted() {
	l.emit(slog.LevelInfo, eventShutdownStarted, componentStartup, slog.String("reason", reasonSignalReceived.name()))
}

func (l *Logger) ShutdownCompleted(elapsed time.Duration) {
	l.emit(slog.LevelInfo, eventShutdownComplete, componentStartup, slog.Int64("duration_ms", durationMS(elapsed)))
}

func (l *Logger) ShutdownFailed(operation Operation, reason Reason, elapsed time.Duration) {
	l.emit(slog.LevelError, eventShutdownFailed, componentStartup,
		slog.String("operation", operation.name()), slog.String("reason", reason.name()),
		slog.Int64("duration_ms", durationMS(elapsed)))
}

// FetchLoopStopped reports that the Calendar fetch loop ended without a cancel.
func (l *Logger) FetchLoopStopped() {
	l.emit(slog.LevelError, eventFetchLoopStopped, componentFetcher, slog.String("reason", ReasonInternalError.name()))
}

func durationMS(elapsed time.Duration) int64 {
	if elapsed < 0 {
		return 0
	}
	return elapsed.Milliseconds()
}
