package web

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/alexedwards/scs/v2"
	"github.com/google/uuid"
)

func (h *webHarness) send(t *testing.T, method, path string, header map[string]string, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, h.app.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	client := h.app.Client() // without the harness's cookie jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	return response
}

// Contract: every request produces exactly one access line with a server-generated ID, and nothing the client sent appears in the log.
// Why: The access line is the first thing read when a request fails, and its inputs are all attacker-controlled.
// Risk: Logging a query, header, cookie, or body would write OAuth codes, session cookies, CSRF tokens, or thoughts into the log.
func TestAccessLogIsOneLinePerRequestAndNeverTheRequestContents(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	secrets := map[string]string{
		"query": "marker-query-secret", "client request ID": "marker-external-request-id", "session cookie": "marker-session-cookie",
		"authorization header": "marker-bearer-token", "form body": "marker-form-body", "CSRF token": "marker-csrf-token",
		"CSRF cookie": "marker-csrf-cookie", "path": "marker-path-segment",
	}
	requests := []struct {
		method, path, body string
		header             map[string]string
		wantStatus         int
		wantRoute          string
	}{
		{"GET", "/captures?code=marker-query-secret&state=marker-query-secret", "", map[string]string{
			"X-Request-ID": "marker-external-request-id", "Authorization": "Bearer marker-bearer-token",
			"Cookie": "__Host-personal_os_session=marker-session-cookie",
		}, http.StatusUnauthorized, "GET /captures"},
		{"POST", "/captures", "body=marker-form-body&gorilla.csrf.Token=marker-csrf-token", map[string]string{
			"Content-Type": "application/x-www-form-urlencoded", "Origin": h.app.URL,
			"Cookie": "__Host-personal_os_csrf=marker-csrf-cookie",
		}, http.StatusForbidden, "POST /captures"},
		{"OPTIONS", "/captures", "", nil, http.StatusMethodNotAllowed, "unmatched"},
		{"GET", "/marker-path-segment?x=marker-query-secret", "", nil, http.StatusOK, "GET /"},
	}
	var ids []string
	for _, request := range requests {
		response := h.send(t, request.method, request.path, request.header, request.body)
		if response.StatusCode != request.wantStatus {
			t.Fatalf("%s %s status = %d, want %d", request.method, request.wantRoute, response.StatusCode, request.wantStatus)
		}
		id := response.Header.Get("X-Request-ID")
		if _, err := uuid.Parse(id); err != nil || id == request.header["X-Request-ID"] {
			t.Fatalf("%s response carried request ID %q instead of a generated one", request.wantRoute, id)
		}
		ids = append(ids, id)
	}

	completed := h.logs.events(t, "http.completed")
	if len(completed) != len(requests) {
		t.Fatalf("%d completion lines for %d requests", len(completed), len(requests))
	}
	for index, request := range requests {
		line := completed[index]
		if line["request_id"] != ids[index] || line["route"] != request.wantRoute || line["method"] != request.method ||
			line["status"] != float64(request.wantStatus) || line["authenticated"] != false {
			t.Errorf("completion line %d does not describe %s %s: %v", index, request.method, request.wantRoute, line)
		}
	}
	if rejected := h.logs.events(t, "http.authorization_rejected"); len(rejected) != 1 || rejected[0]["reason"] != "session_missing" || rejected[0]["request_id"] != ids[0] {
		t.Errorf("unauthenticated request was not reported as session_missing: %v", rejected)
	}
	if rejected := h.logs.events(t, "http.csrf_rejected"); len(rejected) != 1 || rejected[0]["request_id"] != ids[1] || rejected[0]["route"] != "POST /captures" ||
		!strings.HasPrefix(rejected[0]["reason"].(string), "token_") {
		t.Errorf("forged form was not reported as a CSRF token failure: %v", rejected)
	}
	h.logs.requireNoSecrets(t, secrets)
}

// Contract: the access line reports the session state as the request left it, including on login and logout.
// Why: Seeing whether a failing request was signed in is the first question when the owner reports a problem.
// Risk: Re-reading the session outside SCS, or never updating it, would log every request as signed out or in.
func TestAccessLogReportsSessionStateAcrossLoginAndLogout(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	closeBody(t, h.login(t).Body)
	_, token := h.capturesPage(t)
	logout := h.postFormTo(t, "/logout", url.Values{csrfFormField: {token}})
	closeBody(t, logout.Body)
	if logout.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout status = %d, want redirect", logout.StatusCode)
	}

	var seen []string
	for _, line := range h.logs.events(t, "http.completed") {
		seen = append(seen, line["route"].(string)+" authenticated="+map[bool]string{true: "true", false: "false"}[line["authenticated"].(bool)])
	}
	want := []string{
		"GET /login authenticated=false", "GET /auth/callback authenticated=true",
		"GET /captures authenticated=true", "POST /logout authenticated=false",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("session state per request = %v, want %v", seen, want)
	}
	for _, event := range []string{"auth.started", "auth.completed", "auth.logged_out"} {
		if got := h.logs.events(t, event); len(got) != 1 || (event != "auth.started" && got[0]["reason"] != "success") {
			t.Errorf("%s was not reported once as a success: %v", event, got)
		}
	}
}

func (h *webHarness) postFormTo(t *testing.T, path string, values url.Values) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, h.app.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", h.app.URL)
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// Contract: each way an OIDC login can be rejected is logged with its own reason while the HTTP status stays as before.
// Why: A login that fails with only "login rejected" cannot be told apart as a stale state, an IdP misconfiguration, or a different account.
// Risk: Merged reasons hide the cause; reading library error text to pick one would be unreliable and could leak token content.
func TestOIDCLoginRejectionsAreReportedWithDistinctReasons(t *testing.T) {
	cases := []struct {
		name           string
		claims         func(map[string]any)
		skipLogin      bool
		beforeCallback func(*webHarness)
		advance        time.Duration
		query          func(state string) url.Values
		status         int
		reason         string
	}{
		{name: "no login in progress", skipLogin: true, status: 400, reason: "pending_missing"},
		{name: "wrong state", query: func(state string) url.Values { return url.Values{"state": {state + "-wrong"}, "code": {"c"}} }, status: 400, reason: "state_mismatch"},
		{name: "login left waiting", advance: loginStateLifetime, status: 400, reason: "expired"},
		{name: "provider reported an error", query: func(state string) url.Values { return url.Values{"state": {state}, "error": {"access_denied"}} }, status: 401, reason: "provider_rejected"},
		{name: "no code", query: func(state string) url.Values { return url.Values{"state": {state}} }, status: 401, reason: "invalid_parameters"},
		{name: "token endpoint unreachable", beforeCallback: func(h *webHarness) { h.idp.server.Close() }, status: 401, reason: "exchange_failed"},
		{name: "signed by an unpublished key", beforeCallback: func(h *webHarness) {
			other, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			h.idp.mu.Lock()
			h.idp.signingKey = other
			h.idp.mu.Unlock()
		}, status: 401, reason: "token_verification_failed"},
		{name: "expired ID token", claims: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, status: 401, reason: "token_verification_failed"},
		{name: "another client's audience", claims: func(c map[string]any) { c["aud"] = "another-client" }, status: 401, reason: "token_verification_failed"},
		{name: "different subject", claims: func(c map[string]any) { c["sub"] = "different-subject" }, status: 401, reason: "owner_mismatch"},
		{name: "different nonce", claims: func(c map[string]any) { c["nonce"] = "unexpected-nonce" }, status: 401, reason: "nonce_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWebHarness(t, tc.claims, nil)
			state := "no-login-in-progress"
			if !tc.skipLogin {
				authorization, start := h.beginLogin(t)
				closeBody(t, start.Body)
				state = authorization.Get("state")
			}
			if tc.beforeCallback != nil {
				tc.beforeCallback(h)
			}
			h.clock.Advance(tc.advance)
			query := url.Values{"state": {state}, "code": {"synthetic-code"}}
			if tc.query != nil {
				query = tc.query(state)
			}
			response, err := h.client.Get(h.app.URL + "/auth/callback?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			closeBody(t, response.Body)
			if response.StatusCode != tc.status {
				t.Fatalf("callback status = %d, want %d", response.StatusCode, tc.status)
			}
			completed := h.logs.events(t, "auth.completed")
			if len(completed) != 1 || completed[0]["reason"] != tc.reason || completed[0]["level"] != "WARN" {
				t.Fatalf("login rejection was logged as %v, want one WARN with reason %s", completed, tc.reason)
			}
		})
	}
}

// Contract: a handler panic is reported by a fixed event without its value, a response already begun is aborted, and a deliberate abort is not reported as a panic.
// Why: net/http's default panic log prints the value and a stack, and a half-sent response must not look like a success.
// Risk: A panic value can hold a token or a thought, and finishing a broken 200 hides the failure from the client.
func TestPanicIsReportedWithoutItsValueAndBrokenResponsesAreAborted(t *testing.T) {
	logs := &logBuffer{}
	handler := observe(diagnostics.New(logs, diagnostics.LevelDebug), func(*http.Request) diagnostics.Route {
		return diagnostics.RouteUnmatched
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/before":
			panic("marker-panic-value")
		case "/after":
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write([]byte("partial")); err != nil {
				t.Errorf("write partial response: %v", err)
			}
			// Flushing through the recorder also proves it still unwraps to the real writer.
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush partial response: %v", err)
			}
			panic(errors.New("marker-late-panic-value"))
		case "/abort":
			panic(http.ErrAbortHandler)
		}
	}))
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	before, err := server.Client().Get(server.URL + "/before")
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, before.Body)
	if before.StatusCode != http.StatusInternalServerError || before.Header.Get("X-Request-ID") == "" {
		t.Fatalf("panic before any output answered %d, want a 500 with a request ID", before.StatusCode)
	}

	after, err := server.Client().Get(server.URL + "/after")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(after.Body); err == nil {
		t.Fatal("a response broken by a panic was finished as if it succeeded")
	}
	closeBody(t, after.Body)

	// POST: the client retries a failed idempotent request, which would run the handler twice.
	if aborted, err := server.Client().Post(server.URL+"/abort", "text/plain", nil); err == nil {
		closeBody(t, aborted.Body)
		t.Fatal("a deliberate abort completed normally")
	}

	if panics := logs.events(t, "http.panic"); len(panics) != 2 {
		t.Fatalf("%d panic events for two panics and one deliberate abort", len(panics))
	}
	completed := logs.events(t, "http.completed")
	if len(completed) != 3 || completed[0]["status"] != float64(500) || completed[1]["status"] != float64(200) || completed[1]["level"] != "ERROR" {
		t.Fatalf("completion lines do not show the 500, the broken 200, and the abort: %v", completed)
	}
	if _, present := completed[2]["status"]; present || completed[2]["level"] != "INFO" {
		t.Fatalf("an abort before any output was reported with a status: %v", completed[2])
	}
	logs.requireNoSecrets(t, map[string]string{"panic value": "marker-panic-value", "late panic value": "marker-late-panic-value"})
}

// Contract: route resolution runs inside the same panic boundary as handler execution.
// Why: Router matching is part of request handling and can fail before an endpoint is selected.
// Risk: Resolving before observe installs its defer would leave early router failures unlogged.
func TestRouteResolverPanicIsObservedOnce(t *testing.T) {
	logs := &logBuffer{}
	called := false
	handler := observe(diagnostics.New(logs, diagnostics.LevelDebug), func(*http.Request) diagnostics.Route {
		panic("marker-resolver-secret")
	}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))

	if response.Code != http.StatusInternalServerError || response.Header().Get("X-Request-ID") == "" || called {
		t.Fatalf("resolver panic response = %d, request id present %t, handler called %t", response.Code, response.Header().Get("X-Request-ID") != "", called)
	}
	if panics := logs.events(t, "http.panic"); len(panics) != 1 || panics[0]["route"] != "unmatched" {
		t.Fatalf("resolver panic events = %v", panics)
	}
	completed := logs.events(t, "http.completed")
	if len(completed) != 1 || completed[0]["route"] != "unmatched" || completed[0]["status"] != float64(500) || completed[0]["level"] != "ERROR" {
		t.Fatalf("resolver panic completion = %v", completed)
	}
	logs.requireNoSecrets(t, map[string]string{"resolver panic": "marker-resolver-secret"})
}

type failingSessionStore struct{ scs.Store }

func (failingSessionStore) Find(string) ([]byte, bool, error) {
	return nil, false, errors.New("marker-store-secret")
}

// Contract: a session store failure is reported as one fixed event, the standard logger receives nothing, and the client still gets a plain 500.
// Why: SCS writes store errors to the standard logger by default, and store errors can carry connection details.
// Risk: Leaving the default would print the store's error text outside the typed log boundary.
func TestSessionStoreFailureIsReportedWithoutItsError(t *testing.T) {
	standard := &logBuffer{}
	previous := log.Writer()
	log.SetOutput(standard)
	t.Cleanup(func() { log.SetOutput(previous) })

	h := newWebHarness(t, nil, failingSessionStore{})
	response := h.send(t, http.MethodGet, "/captures", map[string]string{"Cookie": "__Host-personal_os_session=marker-session-cookie"}, "")
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("session store failure status = %d, want 500", response.StatusCode)
	}
	sessionErrors := h.logs.events(t, "http.session_error")
	if len(sessionErrors) != 1 || sessionErrors[0]["request_id"] != response.Header.Get("X-Request-ID") || sessionErrors[0]["route"] != "GET /captures" {
		t.Fatalf("session failure was not reported once with its request: %v", sessionErrors)
	}
	if completed := h.logs.events(t, "http.completed"); len(completed) != 1 || completed[0]["status"] != float64(500) || completed[0]["level"] != "ERROR" {
		t.Fatalf("session failure completion = %v, want one ERROR line with status 500", completed)
	}
	h.logs.requireNoSecrets(t, map[string]string{"store error": "marker-store-secret", "session cookie": "marker-session-cookie"})
	if standard.text() != "" {
		t.Fatal("the standard logger received output")
	}
}
