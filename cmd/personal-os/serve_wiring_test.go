package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/AkatukiSora/personal-os/internal/version"
	"github.com/google/uuid"
)

// tlsDiscoveryProvider is an OIDC provider that serves only its discovery
// document, over HTTPS. certFile trusts it when a child process has to reach it.
func tlsDiscoveryProvider(t *testing.T) (provider *httptest.Server, certFile string) {
	t.Helper()
	provider = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": provider.URL, "authorization_endpoint": provider.URL + "/authorize",
			"token_endpoint": provider.URL + "/token", "jwks_uri": provider.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	}))
	t.Cleanup(provider.Close)
	certFile = filepath.Join(t.TempDir(), "provider.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return provider, certFile
}

// Markers a stranger can put into a request, one per place the server could
// be tempted to copy it from.
const (
	markerRequestID   = "marker-external-request-id"
	markerQueryCode   = "marker-query-code"
	markerQueryState  = "marker-query-state"
	markerBearer      = "marker-bearer-token"
	markerSession     = "marker-session-cookie"
	markerFormBody    = "marker-form-body"
	markerCSRFToken   = "marker-csrf-token"
	markerCSRFCookie  = "marker-csrf-cookie"
	markerCallback    = "marker-callback-state"
	markerProviderErr = "marker-callback-provider-error"
	markerProviderMsg = "marker-callback-provider-description"
	markerPath        = "marker-unmatched-path"
	markerMethod      = "MARKERMETHOD"
)

// hostileRequest is one request a stranger could send to the listener and what
// the access line must say about it: the method class (OTHER for a method that
// is not standard), the registered route, and, when it is fixed by the
// handler, the status.
type hostileRequest struct {
	sent, path, body string
	header           map[string]string
	method, route    string
	status           int
}

func hostileRequests() []hostileRequest {
	return []hostileRequest{
		{sent: "GET", method: "GET", route: "GET /captures", status: http.StatusUnauthorized,
			path: "/captures?code=" + markerQueryCode + "&state=" + markerQueryState,
			header: map[string]string{
				"X-Request-ID": markerRequestID, "Authorization": "Bearer " + markerBearer,
				"Cookie": "__Host-personal_os_session=" + markerSession,
			}},
		{sent: "POST", method: "POST", route: "POST /captures", status: http.StatusForbidden, path: "/captures",
			body:   "body=" + markerFormBody + "&gorilla.csrf.Token=" + markerCSRFToken,
			header: map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "__Host-personal_os_csrf=" + markerCSRFCookie}},
		{sent: "GET", method: "GET", route: "GET /login", status: http.StatusFound, path: "/login?code=" + markerQueryCode},
		{sent: "GET", method: "GET", route: "GET /auth/callback", status: http.StatusBadRequest,
			path: "/auth/callback?state=" + markerCallback + "&code=" + markerQueryCode + "&error=" + markerProviderErr + "&error_description=" + markerProviderMsg},
		{sent: markerMethod, method: "OTHER", route: "unmatched", status: http.StatusNotImplemented, path: "/" + markerPath + "?x=" + markerQueryCode},
		{sent: "GET", method: "GET", route: "GET /", status: http.StatusOK, path: "/" + markerPath + "/deeper?x=" + markerQueryCode},
	}
}

// hostileMarkers are the values that must appear in no output after
// hostileRequests were sent.
func hostileMarkers() map[string]string {
	return map[string]string{
		"client request ID": markerRequestID, "query code": markerQueryCode, "query state": markerQueryState, "bearer token": markerBearer,
		"session cookie": markerSession, "form body": markerFormBody, "CSRF token": markerCSRFToken, "CSRF cookie": markerCSRFCookie,
		"callback state": markerCallback, "provider error": markerProviderErr, "provider description": markerProviderMsg,
		"path": markerPath, "method": markerMethod,
	}
}

// sentRequest is a hostile request with what the client saw of its response.
type sentRequest struct {
	hostileRequest
	requestID string
	observed  int
}

// sendHostile sends every hostile request in turn, reads each response to its
// end, and returns what the client saw.
func sendHostile(t *testing.T, base string) []sentRequest {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var sent []sentRequest
	for _, hostile := range hostileRequests() {
		request, err := http.NewRequest(hostile.sent, base+hostile.path, strings.NewReader(hostile.body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range hostile.header {
			request.Header.Set(name, value)
		}
		if hostile.sent == http.MethodPost {
			request.Header.Set("Origin", base)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s request failed: %v", hostile.route, err)
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatalf("%s response was not read to its end: %v", hostile.route, err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, sentRequest{hostile, response.Header.Get("X-Request-ID"), response.StatusCode})
	}
	return sent
}

// waitForCount waits until the output holds at least want lines of the event.
func waitForCount(t *testing.T, out *output, event string, want int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for strings.Count(out.String(), `"event":"`+event+`"`) < want {
		if time.Now().After(deadline) {
			t.Fatalf("fewer than %d %s events were written", want, event)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func eventsNamed(events []map[string]any, name string) []map[string]any {
	var found []map[string]any
	for _, event := range events {
		if event["event"] == name {
			found = append(found, event)
		}
	}
	return found
}

// requireHostileRequestsLogged checks that every request left one access line
// that describes it from what the client saw (the generated request ID, the
// registered route, the status, no session), that the generated ID is not the
// one the client supplied, and that each rejection was reported by its own event.
func requireHostileRequestsLogged(t *testing.T, events []map[string]any, sent []sentRequest) {
	t.Helper()
	completed := eventsNamed(events, "http.completed")
	if len(completed) != len(sent) {
		t.Fatalf("%d access lines for %d requests", len(completed), len(sent))
	}
	for index, request := range sent {
		line := completed[index]
		if _, err := uuid.Parse(request.requestID); err != nil || request.requestID == markerRequestID {
			t.Errorf("%s was answered with request ID %q instead of a generated one", request.route, request.requestID)
		}
		if line["request_id"] != request.requestID || line["route"] != request.route || line["method"] != request.method ||
			line["status"] != float64(request.observed) || line["authenticated"] != false {
			t.Errorf("access line %d does not describe the %s request that answered %d: %v", index, request.route, request.observed, line)
		}
		if request.status != 0 && request.observed != request.status {
			t.Errorf("%s answered %d, want %d", request.route, request.observed, request.status)
		}
	}
	rejected := eventsNamed(events, "http.authorization_rejected")
	if len(rejected) != 1 || rejected[0]["reason"] != "session_missing" || rejected[0]["request_id"] != sent[0].requestID {
		t.Errorf("the unauthenticated request was reported as %v", rejected)
	}
	// The router rejects methods outside the standard set before session and
	// CSRF middleware; the completion is ERROR on the unmatched route.
	forged := eventsNamed(events, "http.csrf_rejected")
	if len(forged) != 1 || forged[0]["request_id"] != sent[1].requestID {
		t.Errorf("only the forged form should be reported as a CSRF rejection: %v", forged)
	}
	unknownMethod := eventsNamed(events, "http.completed")[4]
	if unknownMethod["level"] != "ERROR" {
		t.Errorf("unknown method completion = %v, want ERROR", unknownMethod)
	}
	for _, panicEvent := range eventsNamed(events, "http.panic") {
		if panicEvent["request_id"] == sent[4].requestID {
			t.Errorf("unknown method was reported as a panic: %v", panicEvent)
		}
	}
	if started := eventsNamed(events, "auth.started"); len(started) != 1 || started[0]["request_id"] != sent[2].requestID {
		t.Errorf("the login redirect was reported as %v", started)
	}
	callback := eventsNamed(events, "auth.completed")
	if len(callback) != 1 || callback[0]["reason"] != "pending_missing" || callback[0]["level"] != "WARN" || callback[0]["request_id"] != sent[3].requestID {
		t.Errorf("the callback without a pending login was reported as %v", callback)
	}
}

// requireLevelBoundary checks the filter: info output never holds a DEBUG
// line, and debug output holds at least one.
func requireLevelBoundary(t *testing.T, events []map[string]any, level string) {
	t.Helper()
	debug := slices.ContainsFunc(events, func(event map[string]any) bool { return event["level"] == "DEBUG" })
	if debug != (level == "debug") {
		t.Fatalf("at level %s, DEBUG lines present = %t", level, debug)
	}
}

// Contract: logging-spec §9.3 / production wiring, §9.2 / HTTP inputs, §6.1 / one cycle line.
// Why: newApp is what serve builds its handler and fetch loop from, so only a request through that handler can show that the process logger reaches the middleware and the fetcher, and that hostile requests leave one line each with no part of them.
// Risk: A handler or fetcher built with a silent or different logger would leave a failing server without any line, and a request's query, headers, cookies, or form copied into a line would disclose a credential.
func TestNewAppLogsEveryRequestAndTheFetchCycleThroughTheProcessLogger(t *testing.T) {
	provider, _ := tlsDiscoveryProvider(t)
	keyring, err := sourcedomain.NewKeyring("synthetic-key", map[string][32]byte{"synthetic-key": {1}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Runtime{
		Issuer: provider.URL, ClientID: "personal-os-web", ClientSecret: "synthetic-client-secret",
		RedirectURL: "https://personal-os.example.test/auth/callback", OwnerSubject: "owner-subject",
		GoogleCalendarEnabled: true, GoogleOAuthClientID: "synthetic-google-client", GoogleOAuthClientSecret: "synthetic-google-secret",
		GoogleRedirectURL: config.GoogleCalendarRedirectURL, GoogleTokenKeyring: keyring,
	}
	for i := range cfg.CSRFKey {
		cfg.CSRFKey[i] = byte(i + 1)
	}
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			parsed, _ := diagnostics.ParseLevel(level)
			out := &output{}
			logger := diagnostics.New(out, parsed)
			built, ok := newApp(context.Background(), logger, cfg, fakeCaptures{}, &fakeSources{cleaned: make(chan struct{}, 1)}, fakePlanning{}, &fakeNotifications{}, provider.Client())
			if !ok {
				t.Fatal("newApp refused a valid configuration")
			}
			server := httptest.NewServer(built.handler)
			defer server.Close()
			stop := built.startFetching(context.Background(), logger)
			waitForCount(t, out, "fetch.cycle_completed", 1)
			sent := sendHostile(t, server.URL)
			waitForCount(t, out, "http.completed", len(sent))
			stop()

			events := parseEvents(t, out.String())
			requireHostileRequestsLogged(t, events, sent)
			requireLevelBoundary(t, events, level)
			cycle := eventsNamed(events, "fetch.cycle_completed")[0]
			if cycle["outcome"] != "success" || cycle["reason"] != "no_sources" || cycle["level"] != "INFO" || cycle["component"] != "fetcher" {
				t.Errorf("the first fetch cycle was reported as %v, want a successful cycle with no sources", cycle)
			}
			if stopped := eventsNamed(events, "fetch.loop_stopped"); len(stopped) != 1 || stopped[0]["level"] != "INFO" {
				t.Errorf("stopping the fetch loop was reported as %v, want one INFO line", stopped)
			}
			requireNoSecrets(t, hostileMarkers(), out.String())
		})
	}
}

// listenerAddress reserves a loopback port for a child process to listen on.
func listenerAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// Contract: logging-spec §9.3 / process stdout and stderr, §9.2 / HTTP inputs; docs/testing.md / integration-tests-never-skip-on-missing-database.
// Why: Only the real serve process with a real schema shows that its listener, handler, logger, and shutdown together write one JSON line per request to stdout, nothing to stderr, and nothing a stranger sent, at both usable levels.
// Risk: A direct write in the serve path, a handler not wrapped by the access log, or a logger that drops a level would leave stderr noise or a silent failure, and request values in a line would disclose a credential.
func TestServeLogsHostileRequestsWithoutLeakingThem(t *testing.T) {
	if os.Getenv("PERSONAL_OS_LOGGING_DB_TEST") != "1" {
		t.Skip("selected by the hosted CI step with PERSONAL_OS_LOGGING_DB_TEST=1")
	}
	adminDSN, runtimeDSN := os.Getenv("PERSONAL_OS_TEST_ADMIN_DSN"), os.Getenv("PERSONAL_OS_TEST_DSN")
	if adminDSN == "" || runtimeDSN == "" {
		t.Fatal("PERSONAL_OS_TEST_ADMIN_DSN and PERSONAL_OS_TEST_DSN are required when PERSONAL_OS_LOGGING_DB_TEST=1")
	}
	provider, certFile := tlsDiscoveryProvider(t)
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			scratchDSN := scratchDatabase(t, adminDSN, runtimeDSN, "")
			address := listenerAddress(t)
			configPath, dir := writeServeConfig(t, serveConfig{databaseURL: scratchDSN, issuer: provider.URL, listenAddr: address})
			run := startServe(t, "PERSONAL_OS_CONFIG_FILE="+configPath, "SSL_CERT_FILE="+certFile, "PERSONAL_OS_LOG_LEVEL="+level)
			waitForCount(t, run.stdout, "http.listening", 1)

			sent := sendHostile(t, "http://"+address)
			waitForCount(t, run.stdout, "http.completed", len(sent))
			if err := run.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if code := run.wait(t); code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			if run.stderr.String() != "" {
				t.Fatal("serve wrote to stderr")
			}

			events := parseEvents(t, run.stdout.String())
			requireHostileRequestsLogged(t, events, sent)
			requireLevelBoundary(t, events, level)
			for _, event := range []string{"startup.started", "config.validated", "http.listening", "shutdown.started", "shutdown.completed"} {
				if len(eventsNamed(events, event)) == 0 {
					t.Errorf("the run never wrote %s", event)
				}
			}
			markers := hostileMarkers()
			markers["scratch database URL"], markers["runtime DSN"], markers["Secret directory"] = scratchDSN, runtimeDSN, dir
			markers["OIDC client secret"], markers["CSRF key"] = markerOIDCSecret, markerCSRFKey
			requireNoSecrets(t, markers, run.stdout.String(), run.stderr.String())
		})
	}
}

// runCLI runs the command line with args in a child process (the test binary
// re-executed as main) and returns what it wrote and how it exited.
func runCLI(t *testing.T, args []string, env ...string) (stdout, stderr string, code int) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := &serveRun{stdout: &output{}, stderr: &output{}}
	run.cmd = exec.Command(executable)
	run.cmd.Env = append([]string{"PERSONAL_OS_TEST_RUN_ARGS=" + strings.Join(args, "\n")}, env...)
	run.cmd.Stdout, run.cmd.Stderr = run.stdout, run.stderr
	if err := run.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.cmd.Process.Kill() })
	code = run.wait(t)
	return run.stdout.String(), run.stderr.String(), code
}

// Contract: logging-spec §1 / -version and migrations export keep their CLI contract.
// Why: The other two commands run in the same binary as serve, in images and Jobs that read their output, so structured logging must not leak into them, and neither may print anything from the serve inputs in the environment.
// Risk: A logger initialised before the command is chosen would put JSON on the version line or the export Job's output, and an error that echoed the environment would print a configured value.
func TestCLICommandsKeepTheirOutputContractAndPrintNoServeInputs(t *testing.T) {
	const markerConfig, markerDatabase = "marker-config-path-4f19", "marker-database-file-77c2"
	env := []string{"PERSONAL_OS_CONFIG_FILE=/" + markerConfig, "PERSONAL_OS_DATABASE_URL_FILE=/" + markerDatabase, "PERSONAL_OS_LOG_LEVEL=debug"}
	markers := map[string]string{"config path": markerConfig, "database file": markerDatabase}
	plainFile := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(plainFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	exported := filepath.Join(t.TempDir(), "migrations")

	stdout, stderr, code := runCLI(t, []string{"-version"}, env...)
	if code != 0 || stdout != version.Version+"\n" || stderr != "" {
		t.Errorf("-version exited %d with stdout %q and %d bytes of stderr, want the version alone", code, stdout, len(stderr))
	}
	stdout, stderr, code = runCLI(t, []string{"migrations", "export", exported}, env...)
	entries, err := os.ReadDir(exported)
	if err != nil || len(entries) == 0 || code != 0 || stdout != "" || stderr != "" {
		t.Errorf("migrations export exited %d with %d bytes of stdout and %d of stderr, want silence and files (read error: %v)", code, len(stdout), len(stderr), err)
	}
	for name, args := range map[string][]string{
		"no directory": {"migrations", "export"}, "unwritable directory": {"migrations", "export", filepath.Join(plainFile, "out")},
	} {
		stdout, stderr, code = runCLI(t, args, env...)
		if code != 2 || stdout != "" || strings.Contains(strings.TrimSpace(stderr), "\n") || strings.HasPrefix(stderr, "{") {
			t.Errorf("migrations export with %s exited %d with stdout %q and stderr %q, want one plain line and status 2", name, code, stdout, stderr)
		}
		requireNoSecrets(t, markers, stdout, stderr)
	}
}
