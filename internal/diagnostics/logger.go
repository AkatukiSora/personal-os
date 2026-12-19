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
	componentAuth    = "auth"
	componentGoogle  = "google"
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

	eventHTTPCompleted     = "http.completed"
	eventHTTPAuthRejected  = "http.authorization_rejected"
	eventHTTPCSRFRejected  = "http.csrf_rejected"
	eventHTTPPanic         = "http.panic"
	eventHTTPServerError   = "http.server_error"
	eventHTTPSessionError  = "http.session_error"
	eventAuthStarted       = "auth.started"
	eventAuthCompleted     = "auth.completed"
	eventAuthLoggedOut     = "auth.logged_out"
	eventGoogleAuthStarted = "google.authorization_started"
	eventGoogleCallback    = "google.callback_completed"

	eventFetchCycleStarted     = "fetch.cycle_started"
	eventFetchCycleCompleted   = "fetch.cycle_completed"
	eventFetchPhaseCompleted   = "fetch.phase_completed"
	eventFetchCursorChanged    = "fetch.cursor_changed"
	eventFetchBudgetExhausted  = "fetch.budget_exhausted"
	eventFetchCleanupCompleted = "fetch.cleanup_completed"
	eventGoogleTokenRefresh    = "google.token_refresh_completed"
	eventGoogleReauthRequired  = "google.reauthorization_required"
	eventDBConnectFailed       = "db.connect_failed"
	eventDBQuerySlow           = "db.query_slow"
	eventDBOperationFailed     = "db.operation_failed"
	eventDBConflict            = "db.conflict"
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

// emit writes one event. A nil Logger discards it, so a component whose tests
// do not read the log can be built without one; the production wiring in main
// always supplies a Logger.
func (l *Logger) emit(level slog.Level, event, component string, attrs ...slog.Attr) {
	if l == nil {
		return
	}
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

// requestAttrs carries the request ID, and the method and route when the event
// is about the endpoint itself. The ID is omitted if the request has none.
func requestAttrs(req Request, endpoint bool) []slog.Attr {
	var attrs []slog.Attr
	if req.id.value != "" {
		attrs = append(attrs, slog.String("request_id", req.id.value))
	}
	if endpoint {
		attrs = append(attrs, slog.String("method", req.method.name()), slog.String("route", req.route.name()))
	}
	return attrs
}

// validStatus reports whether a status was actually observed; an unobserved
// number is omitted rather than written as zero.
func validStatus(status int) bool { return status >= 100 && status <= 599 }

// HTTPCompleted is the one access line of a request.
func (l *Logger) HTTPCompleted(access Access) {
	level := slog.LevelInfo
	if access.Panicked || access.Status >= 500 {
		level = slog.LevelError
	}
	attrs := requestAttrs(access.Request, true)
	if validStatus(access.Status) {
		attrs = append(attrs, slog.Int("status", access.Status))
	}
	attrs = append(attrs, slog.Bool("authenticated", access.Authenticated), slog.Int64("duration_ms", durationMS(access.Elapsed)))
	l.emit(level, eventHTTPCompleted, componentHTTP, attrs...)
}

func (l *Logger) HTTPAuthorizationRejected(req Request, reason Reason) {
	l.emit(slog.LevelWarn, eventHTTPAuthRejected, componentHTTP,
		append(requestAttrs(req, true), slog.String("reason", reason.name()))...)
}

func (l *Logger) HTTPCSRFRejected(req Request, reason Reason) {
	l.emit(slog.LevelWarn, eventHTTPCSRFRejected, componentHTTP,
		append(requestAttrs(req, true), slog.String("reason", reason.name()))...)
}

// HTTPPanic never carries the panic value or stack.
func (l *Logger) HTTPPanic(req Request) {
	l.emit(slog.LevelError, eventHTTPPanic, componentHTTP,
		append(requestAttrs(req, true), slog.String("reason", ReasonHandlerPanic.name()))...)
}

func (l *Logger) HTTPSessionError(req Request) {
	l.emit(slog.LevelError, eventHTTPSessionError, componentHTTP,
		append(requestAttrs(req, true), slog.String("reason", ReasonInternalError.name()))...)
}

// HTTPServerError is a failure with no request to attach it to, such as the
// server's own error log or an ID that could not be generated.
func (l *Logger) HTTPServerError(reason Reason) {
	l.emit(slog.LevelError, eventHTTPServerError, componentHTTP, slog.String("reason", reason.name()))
}

func (l *Logger) AuthStarted(req Request) {
	l.emit(slog.LevelInfo, eventAuthStarted, componentAuth, requestAttrs(req, false)...)
}

// AuthCompleted reports the end of a login callback: ReasonSuccess, or why it
// was rejected.
func (l *Logger) AuthCompleted(req Request, reason Reason) {
	level := slog.LevelWarn
	if reason == ReasonSuccess {
		level = slog.LevelInfo
	}
	l.emit(level, eventAuthCompleted, componentAuth, append(requestAttrs(req, false), slog.String("reason", reason.name()))...)
}

func (l *Logger) AuthLoggedOut(req Request) {
	l.emit(slog.LevelInfo, eventAuthLoggedOut, componentAuth,
		append(requestAttrs(req, false), slog.String("reason", ReasonSuccess.name()))...)
}

func (l *Logger) AuthLogoutFailed(req Request) {
	l.emit(slog.LevelError, eventAuthLoggedOut, componentAuth,
		append(requestAttrs(req, false), slog.String("reason", ReasonSessionDestroyFailed.name()))...)
}

// GoogleAuthorizationStarted is written when the redirect to Google is built;
// the URL, state, and verifier are not recorded.
func (l *Logger) GoogleAuthorizationStarted(req Request, operation Operation) {
	l.emit(slog.LevelInfo, eventGoogleAuthStarted, componentGoogle,
		append(requestAttrs(req, false), slog.String("operation", operation.name()))...)
}

// GoogleCallbackCompleted is the final result of a connection callback. The
// level follows the reason: failures of Personal OS's own storage are errors,
// every other rejection is a warning.
func (l *Logger) GoogleCallbackCompleted(req Request, result CallbackResult) {
	level, outcome := slog.LevelWarn, "failed"
	switch result.Reason {
	case ReasonSuccess:
		level, outcome = slog.LevelInfo, "success"
	case ReasonCredentialEncryptFailed, ReasonCredentialSaveFailed, ReasonSourceUnavailable:
		level = slog.LevelError
	}
	attrs := append(requestAttrs(req, false),
		slog.String("phase", result.Phase.name()), slog.String("outcome", outcome), slog.String("reason", result.Reason.name()))
	if result.OAuthError != OAuthErrorNone {
		attrs = append(attrs, slog.String("oauth_error", result.OAuthError.name()))
	}
	if validStatus(result.UpstreamStatus) {
		attrs = append(attrs, slog.Int("upstream_status", result.UpstreamStatus))
	}
	l.emit(level, eventGoogleCallback, componentGoogle, attrs...)
}

// contextAttrs are the correlation IDs a context carries: the cycle for work
// the fetch loop started, the request for work an HTTP request started.
func contextAttrs(ctx context.Context) []slog.Attr {
	var attrs []slog.Attr
	if id, ok := ctx.Value(cycleKey{}).(CycleID); ok && id.value != "" {
		attrs = append(attrs, slog.String("cycle_id", id.value))
	}
	if id, ok := ctx.Value(requestKey{}).(RequestID); ok && id.value != "" {
		attrs = append(attrs, slog.String("request_id", id.value))
	}
	return attrs
}

func (l *Logger) FetchCycleStarted(ctx context.Context) {
	l.emit(slog.LevelDebug, eventFetchCycleStarted, componentFetcher, contextAttrs(ctx)...)
}

// FetchCycleCompleted is written once for every cycle, including the ones that
// return early without an error. The error a cycle returns does not decide the
// level: a partial result is a warning and a failed one an error.
func (l *Logger) FetchCycleCompleted(ctx context.Context, result CycleResult) {
	level := slog.LevelInfo
	switch result.Outcome {
	case OutcomePartial:
		level = slog.LevelWarn
	case OutcomeFailed:
		level = slog.LevelError
	}
	totals := result.Totals
	attrs := append(contextAttrs(ctx),
		slog.String("outcome", result.Outcome.name()), slog.String("reason", result.Reason.name()),
		slog.Int64("duration_ms", durationMS(result.Elapsed)),
		slog.Int("source_count", totals.Sources), slog.Int("calendar_count", totals.Calendars),
		slog.Int("page_count", totals.Pages), slog.Int("received_count", totals.Received),
		slog.Int("saved_count", totals.Saved), slog.Int("cancelled_count", totals.Cancelled),
		slog.Int("unknown_count", totals.Unknown), slog.Int("partial_count", totals.Partial),
		slog.Int("failed_count", totals.Failed))
	l.emit(level, eventFetchCycleCompleted, componentFetcher, attrs...)
}

// FetchPhaseCompleted is written only after the phase's final status was
// stored, so a success is never reported for a result that was not saved.
func (l *Logger) FetchPhaseCompleted(ctx context.Context, result PhaseResult) {
	level := slog.LevelDebug
	switch result.Outcome {
	case OutcomePartial:
		level = slog.LevelWarn
	case OutcomeFailed:
		level = slog.LevelError
	}
	attrs := append(contextAttrs(ctx), slog.String("phase", result.Phase.name()), slog.String("outcome", result.Outcome.name()))
	if result.Outcome != OutcomeSuccess {
		attrs = append(attrs, slog.String("reason", result.Reason.name()))
	}
	if result.SourceSlot > 0 {
		attrs = append(attrs, slog.Int("source_slot", result.SourceSlot))
	}
	if result.CalendarSlot > 0 {
		attrs = append(attrs, slog.Int("calendar_slot", result.CalendarSlot))
	}
	if result.Generation > 0 {
		attrs = append(attrs, slog.Int64("generation", result.Generation))
	}
	if result.Phase != PhaseRecheck {
		attrs = append(attrs, slog.Int("page_count", result.Pages))
	}
	if result.Phase != PhaseCatalog {
		attrs = append(attrs, slog.Int("received_count", result.Received), slog.Int("saved_count", result.Saved),
			slog.Int("cancelled_count", result.Cancelled), slog.Int("unknown_count", result.Unknown))
	}
	if validStatus(result.UpstreamStatus) {
		attrs = append(attrs, slog.Int("upstream_status", result.UpstreamStatus))
	}
	l.emit(level, eventFetchPhaseCompleted, componentFetcher, attrs...)
}

// FetchCursorChanged is written after the database accepted a cursor update.
// Only the kind and the effect are recorded, never a cursor or a token.
func (l *Logger) FetchCursorChanged(ctx context.Context, kind CursorKind, action CursorAction, hasMore bool) {
	l.emit(slog.LevelDebug, eventFetchCursorChanged, componentFetcher, append(contextAttrs(ctx),
		slog.String("cursor_kind", kind.name()), slog.String("cursor_action", action.name()), slog.Bool("has_more", hasMore))...)
}

func (l *Logger) FetchBudgetExhausted(ctx context.Context, budget BudgetExhausted) {
	l.emit(slog.LevelWarn, eventFetchBudgetExhausted, componentFetcher, append(contextAttrs(ctx),
		slog.String("budget_scope", budget.Scope.name()), slog.String("reason", budget.Reason.name()),
		slog.Int64("budget_ms", durationMS(budget.Budget)), slog.Int64("remaining_ms", durationMS(budget.Remaining)))...)
}

// FetchCleanupCompleted reports the expired rows that were deleted.
func (l *Logger) FetchCleanupCompleted(deleted int64, elapsed time.Duration) {
	l.emit(slog.LevelDebug, eventFetchCleanupCompleted, componentFetcher,
		slog.Int64("deleted_count", max(deleted, 0)), slog.Int64("duration_ms", durationMS(elapsed)))
}

// FetchCleanupFailed reports a cleanup that did not finish; nothing is
// counted as deleted.
func (l *Logger) FetchCleanupFailed(reason Reason, elapsed time.Duration) {
	l.emit(slog.LevelError, eventFetchCleanupCompleted, componentFetcher,
		slog.String("reason", reason.name()), slog.Int64("duration_ms", durationMS(elapsed)))
}

// FetchLoopCancelled is the normal end of the fetch loop at shutdown.
func (l *Logger) FetchLoopCancelled() {
	l.emit(slog.LevelInfo, eventFetchLoopStopped, componentFetcher, slog.String("reason", ReasonCancelled.name()))
}

// RefreshResult is the outcome of one access token refresh. UpstreamStatus is
// the status of a token endpoint response that was received, else 0.
type RefreshResult struct {
	Reason         Reason
	OAuthError     OAuthError
	UpstreamStatus int
	Elapsed        time.Duration
}

// GoogleTokenRefreshCompleted is written when the token endpoint was called
// (or, for ReasonCredentialUnavailable, when it could not be). A cached token
// is not a refresh and writes nothing.
func (l *Logger) GoogleTokenRefreshCompleted(ctx context.Context, result RefreshResult) {
	level := slog.LevelWarn
	switch result.Reason {
	case ReasonSuccess:
		level = slog.LevelDebug
	case ReasonCredentialUnavailable, ReasonCredentialUpdateFailed:
		level = slog.LevelError
	}
	attrs := append(contextAttrs(ctx), slog.String("reason", result.Reason.name()))
	if result.OAuthError != OAuthErrorNone {
		attrs = append(attrs, slog.String("oauth_error", result.OAuthError.name()))
	}
	if validStatus(result.UpstreamStatus) {
		attrs = append(attrs, slog.Int("upstream_status", result.UpstreamStatus))
	}
	if result.Reason != ReasonCredentialUnavailable {
		attrs = append(attrs, slog.Int64("duration_ms", durationMS(result.Elapsed)))
	}
	l.emit(level, eventGoogleTokenRefresh, componentGoogle, attrs...)
}

// GoogleReauthorizationRequired is written only after the source was stored as
// needing reauthorization. A provider response that was not saved is not it.
func (l *Logger) GoogleReauthorizationRequired(ctx context.Context, reason Reason) {
	l.emit(slog.LevelWarn, eventGoogleReauthRequired, componentGoogle,
		append(contextAttrs(ctx), slog.String("reason", reason.name()))...)
}

func (l *Logger) dbQuerySlow(ctx context.Context, operation Operation, elapsed time.Duration) {
	l.emit(slog.LevelWarn, eventDBQuerySlow, componentDB, append(contextAttrs(ctx),
		slog.String("operation", operation.name()), slog.String("outcome", OutcomeSuccess.name()),
		slog.Int64("duration_ms", durationMS(elapsed)))...)
}

// dbOperationFailed is one line for a failed statement; a statement that was
// also slow says so here instead of writing a second line.
func (l *Logger) dbOperationFailed(ctx context.Context, operation Operation, reason Reason, elapsed time.Duration, slow bool) {
	attrs := append(contextAttrs(ctx), slog.String("operation", operation.name()),
		slog.String("reason", reason.name()), slog.Int64("duration_ms", durationMS(elapsed)))
	if slow {
		attrs = append(attrs, slog.Bool("slow", true))
	}
	l.emit(slog.LevelError, eventDBOperationFailed, componentDB, attrs...)
}

func (l *Logger) dbConflict(ctx context.Context, operation Operation, reason Reason) {
	l.emit(slog.LevelWarn, eventDBConflict, componentDB, append(contextAttrs(ctx),
		slog.String("operation", operation.name()), slog.String("reason", reason.name()))...)
}

func (l *Logger) dbConnectFailed(ctx context.Context, pool Operation, reason Reason, elapsed time.Duration) {
	l.emit(slog.LevelError, eventDBConnectFailed, componentDB, append(contextAttrs(ctx),
		slog.String("operation", pool.name()), slog.String("reason", reason.name()),
		slog.Int64("duration_ms", durationMS(elapsed)))...)
}
