package web

import (
	"context"
	"net/http"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
)

// observation is what the log may know about one request. The middleware
// below creates it before anything else runs and handlers update it through
// the request context; it is used by a single goroutine.
type observation struct {
	request       diagnostics.Request
	authenticated bool
}

type observationKey struct{}

// observationFrom returns the request's observation. Every handler is reached
// through observe, so a missing value is a wiring bug and is allowed to panic.
func observationFrom(ctx context.Context) *observation {
	return ctx.Value(observationKey{}).(*observation)
}

// statusRecorder remembers the first final status. Informational 1xx statuses
// are passed through but are not the response's outcome. Unwrap keeps
// http.ResponseController working.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader && (code >= 200 || code == http.StatusSwitchingProtocols) {
		r.status, r.wroteHeader = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(data []byte) (int, error) {
	if !r.wroteHeader {
		r.status, r.wroteHeader = http.StatusOK, true
	}
	return r.ResponseWriter.Write(data)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// observe gives every request a server-generated ID (an incoming X-Request-ID
// is ignored), writes one completion line when the response is finished, and
// turns a handler panic into one fixed event. The route is resolved with the
// router's own lookup, which runs no handler.
func observe(logger *diagnostics.Logger, resolveRoute func(*http.Request) diagnostics.Route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := diagnostics.NewRequestID()
		if err != nil {
			logger.HTTPServerError(diagnostics.ReasonRandomFailed)
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		observed := &observation{request: diagnostics.NewRequest(id, diagnostics.MethodFor(r.Method), diagnostics.RouteUnmatched)}
		w.Header().Set("X-Request-ID", id.String())
		recorder := &statusRecorder{ResponseWriter: w}
		started := time.Now()
		defer func() {
			failure := recover()
			panicked := failure != nil && failure != http.ErrAbortHandler
			headerSent := recorder.wroteHeader
			if panicked {
				logger.HTTPPanic(observed.request)
				if !headerSent {
					http.Error(recorder, "internal server error", http.StatusInternalServerError)
				}
			}
			logger.HTTPCompleted(diagnostics.Access{
				Request: observed.request, Status: recorder.status, Elapsed: time.Since(started),
				Authenticated: observed.authenticated, Panicked: panicked,
			})
			if failure != nil && (!panicked || headerSent) {
				// A deliberate abort, or a failure after the response began:
				// close the connection instead of finishing a broken response.
				panic(http.ErrAbortHandler)
			}
		}()
		observed.request = diagnostics.NewRequest(id, diagnostics.MethodFor(r.Method), resolveRoute(r))
		// The request ID also goes into the context so database events caused by
		// this request carry it.
		requestCtx := diagnostics.WithRequest(context.WithValue(r.Context(), observationKey{}, observed), observed.request)
		next.ServeHTTP(recorder, r.WithContext(requestCtx))
	})
}
