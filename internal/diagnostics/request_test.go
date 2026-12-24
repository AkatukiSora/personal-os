package diagnostics

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Contract: docs/security.md / no-secret-in-logs.
// Why: HTTP, auth, and Google events are the ones built from request data, so each may carry only the documented keys.
// Risk: An undocumented key, an unobserved status written as a number, or a wrong level hides a failure or leaks request data.
func TestRequestEventsUseDocumentedKeysAndLevels(t *testing.T) {
	id, err := NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	request := NewRequest(id, MethodFor("GET"), RouteForPattern("GET /captures"))
	var out bytes.Buffer
	logger := New(&out, LevelDebug)

	logger.HTTPCompleted(Access{Request: request, Status: 404, Elapsed: 5 * time.Millisecond})
	logger.HTTPCompleted(Access{Request: request, Status: 503, Elapsed: -time.Second, Authenticated: true})
	logger.HTTPCompleted(Access{Request: request, Status: 200, Panicked: true})
	logger.HTTPCompleted(Access{Request: NewRequest(id, MethodFor("BREW"), Route(250))})
	logger.HTTPAuthorizationRejected(request, ReasonSessionMissing)
	logger.HTTPCSRFRejected(request, ReasonCSRFTokenInvalid)
	logger.HTTPPanic(request)
	logger.HTTPSessionError(request)
	logger.HTTPServerError(ReasonRandomFailed)
	logger.AuthStarted(request)
	logger.AuthCompleted(request, ReasonSuccess)
	logger.AuthCompleted(request, ReasonStateMismatch)
	logger.AuthLoggedOut(request)
	logger.AuthLogoutFailed(request)
	logger.GoogleAuthorizationStarted(request, OperationReauthorize)
	logger.GoogleCallbackCompleted(request, CallbackResult{Phase: PhaseComplete, Reason: ReasonSuccess})
	logger.GoogleCallbackCompleted(request, CallbackResult{Phase: PhaseExchange, Reason: ReasonExchangeFailed, OAuthError: OAuthErrorInvalidGrant, UpstreamStatus: 400})
	logger.GoogleCallbackCompleted(request, CallbackResult{Phase: PhaseCredentialStorage, Reason: ReasonCredentialSaveFailed, UpstreamStatus: 999})

	lines := decodeLines(t, out.Bytes())
	if len(lines) != 18 {
		t.Fatalf("emitted %d lines for 18 events", len(lines))
	}
	for _, line := range lines {
		for key := range line {
			if !documentedKeys[key] {
				t.Fatalf("event %v has undocumented key %q", line["event"], key)
			}
		}
	}
	type expectation struct {
		level  string
		keys   map[string]any
		absent []string
	}
	for index, want := range []expectation{
		{"INFO", map[string]any{"status": float64(404), "duration_ms": float64(5), "authenticated": false, "route": "GET /captures", "method": "GET", "request_id": id.String()}, nil},
		{"ERROR", map[string]any{"status": float64(503), "duration_ms": float64(0), "authenticated": true}, nil},
		{"ERROR", map[string]any{"status": float64(200)}, nil},
		{"INFO", map[string]any{"method": "OTHER", "route": "unknown"}, []string{"status"}},
		{"WARN", map[string]any{"reason": "session_missing"}, nil},
		{"WARN", map[string]any{"reason": "token_invalid"}, nil},
		{"ERROR", map[string]any{"reason": "handler_panic"}, nil},
		{"ERROR", map[string]any{"reason": "internal_error", "request_id": id.String()}, nil},
		{"ERROR", map[string]any{"reason": "random_failed"}, []string{"request_id", "route"}},
		{"INFO", nil, nil},
		{"INFO", map[string]any{"reason": "success"}, nil},
		{"WARN", map[string]any{"reason": "state_mismatch"}, nil},
		{"INFO", map[string]any{"reason": "success"}, nil},
		{"ERROR", map[string]any{"reason": "session_destroy_failed"}, nil},
		{"INFO", map[string]any{"operation": "reauthorize"}, nil},
		{"INFO", map[string]any{"phase": "complete", "outcome": "success", "reason": "success"}, []string{"oauth_error", "upstream_status"}},
		{"WARN", map[string]any{"phase": "exchange", "outcome": "failed", "reason": "exchange_failed", "oauth_error": "invalid_grant", "upstream_status": float64(400)}, nil},
		{"ERROR", map[string]any{"phase": "credential_storage", "reason": "credential_save_failed"}, []string{"upstream_status"}},
	} {
		line := lines[index]
		if line["level"] != want.level {
			t.Errorf("event %d (%v) level = %v, want %s", index, line["event"], line["level"], want.level)
		}
		for key, value := range want.keys {
			if line[key] != value {
				t.Errorf("event %d (%v) %s = %v, want %v", index, line["event"], key, line[key], value)
			}
		}
		for _, key := range want.absent {
			if _, present := line[key]; present {
				t.Errorf("event %d (%v) carries %s though it was not observed", index, line["event"], key)
			}
		}
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: Route, method, and OAuth error come from request or provider input and must be reduced to a closed set by exact match.
// Risk: A prefix or case-insensitive match, or a fallback that keeps the input, would put attacker text or a path in the log.
func TestRoutesMethodsAndOAuthErrorsAreClassifiedByExactMatch(t *testing.T) {
	if RouteForPattern("GET /captures") == RouteUnmatched || RouteForPattern("POST /settings/sources/{id}/delete") == RouteUnmatched || RouteForPattern("/assets/") == RouteUnmatched {
		t.Fatal("a registered pattern was not recognized")
	}
	for _, pattern := range []string{"", "/captures", "get /captures", "GET /captures/", "GET /captures?x=1", "GET /marker-path"} {
		if RouteForPattern(pattern) != RouteUnmatched {
			t.Errorf("pattern %q was classified as a registered route", pattern)
		}
	}
	if MethodFor("POST") != MethodPost || MethodFor("post") != MethodOther || MethodFor("MARKER") != MethodOther {
		t.Fatal("method classification is not an exact match with a fixed fallback")
	}
	if OAuthErrorFor("invalid_grant") != OAuthErrorInvalidGrant || OAuthErrorFor("") != OAuthErrorNone {
		t.Fatal("a standard OAuth error code or an absent one was misclassified")
	}
	for _, code := range []string{"INVALID_GRANT", " invalid_grant", "invalid_grant ", "marker-provider-text", "none"} {
		if OAuthErrorFor(code) != OAuthErrorOther {
			t.Errorf("OAuth error %q was not reduced to other", code)
		}
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: net/http writes panic values, stacks, and peer addresses to Server.ErrorLog as free text.
// Risk: Passing that text through would put a secret held by a panicking handler or a client address into the log.
func TestServerErrorLogReportsOneFixedEventAndDiscardsTheText(t *testing.T) {
	var out bytes.Buffer
	logger := New(&out, LevelError)
	logger.ServerErrorLog().Printf("http: panic serving 192.0.2.1:4000: marker-panic-value\n%s", "marker-stack-frame")
	lines := decodeLines(t, out.Bytes())
	if len(lines) != 1 || lines[0]["event"] != "http.server_error" || lines[0]["reason"] != "internal_error" || lines[0]["level"] != "ERROR" {
		t.Fatal("the server error log did not produce exactly one fixed event")
	}
	if strings.Contains(out.String(), "marker") || strings.Contains(out.String(), "192.0.2.1") {
		t.Fatal("net/http error text reached the log")
	}
}
