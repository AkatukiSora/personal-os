package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/config"
)

// TestMain lets the tests run the real main() as a child process: the child is
// this test binary re-executed with PERSONAL_OS_TEST_RUN_SERVE set (serve) or
// PERSONAL_OS_TEST_RUN_ARGS set (the other commands, one argument per line).
// Why: Only a real process shows the exit status, the stdout events, and the stderr silence that operators depend on.
// Risk: Testing serve in-process would miss the os.Exit path and any direct write that bypasses the logger.
func TestMain(m *testing.M) {
	if os.Getenv("PERSONAL_OS_TEST_RUN_SERVE") == "1" {
		os.Args = []string{"personal-os", "serve"}
		main()
		os.Exit(0)
	}
	if args := os.Getenv("PERSONAL_OS_TEST_RUN_ARGS"); args != "" {
		os.Args = append([]string{"personal-os"}, strings.Split(args, "\n")...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// output is a child-process stream that the test can read while the child runs.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

type serveRun struct {
	cmd    *exec.Cmd
	stdout *output
	stderr *output
}

func startServe(t *testing.T, env ...string) *serveRun {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := &serveRun{stdout: &output{}, stderr: &output{}}
	run.cmd = exec.Command(executable)
	run.cmd.Env = append([]string{"PERSONAL_OS_TEST_RUN_SERVE=1"}, env...)
	run.cmd.Stdout, run.cmd.Stderr = run.stdout, run.stderr
	if err := run.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.cmd.Process.Kill() })
	return run
}

// wait returns the child's exit code, failing the test if it does not exit.
func (r *serveRun) wait(t *testing.T) int {
	t.Helper()
	timer := time.AfterFunc(45*time.Second, func() { _ = r.cmd.Process.Kill() })
	defer timer.Stop()
	err := r.cmd.Wait()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode()
	}
	t.Fatal("serve process did not exit normally")
	return -1
}

func parseEvents(t *testing.T, stdout string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal("serve wrote a stdout line that is not one JSON object")
		}
		events = append(events, event)
	}
	return events
}

// requireNoSecrets fails if any marker appears in the raw output, in a decoded
// JSON string value, or in an encoded form that would slip past a plain search.
func requireNoSecrets(t *testing.T, markers map[string]string, outputs ...string) {
	t.Helper()
	for name, marker := range markers {
		forms := []string{marker, url.QueryEscape(marker), base64.StdEncoding.EncodeToString([]byte(marker)), base64.RawURLEncoding.EncodeToString([]byte(marker))}
		for _, text := range outputs {
			for _, form := range forms {
				if strings.Contains(text, form) {
					t.Fatalf("injected %s appears in process output", name)
				}
			}
			for _, line := range strings.Split(text, "\n") {
				var event map[string]any
				if json.Unmarshal([]byte(line), &event) != nil {
					continue
				}
				for key, value := range event {
					if str, ok := value.(string); (ok && strings.Contains(str, marker)) || strings.Contains(key, marker) {
						t.Fatalf("injected %s appears in a decoded log value", name)
					}
				}
			}
		}
	}
}

type serveConfig struct {
	databaseURL string
	issuer      string
	google      bool
	keyring     string
	listenAddr  string // empty: any free loopback port
}

const (
	markerOIDCSecret   = "marker-oidc-client-secret"
	markerCSRFKey      = "marker-csrf-key-0123456789abcdef" // exactly 32 bytes
	markerGoogleID     = "marker-google-client-id"
	markerGoogleSecret = "marker-google-client-secret"
	markerKeyID        = "marker-key-id"
	markerKeyHex       = "a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4"
)

// writeServeConfig writes a configuration whose secret files hold synthetic
// markers and returns the configuration path and the secrets directory.
func writeServeConfig(t *testing.T, cfg serveConfig) (string, string) {
	t.Helper()
	dir := t.TempDir()
	secrets := filepath.Join(dir, "secrets")
	if err := os.Mkdir(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"database-url":        cfg.databaseURL,
		"client-secret":       markerOIDCSecret,
		"csrf-key":            markerCSRFKey,
		"google-client.json":  `{"web":{"client_id":"` + markerGoogleID + `","client_secret":"` + markerGoogleSecret + `"}}`,
		"google-keyring.json": cfg.keyring,
	} {
		if err := os.WriteFile(filepath.Join(secrets, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := map[string]any{
		"listen_addr": cmp.Or(cfg.listenAddr, "127.0.0.1:0"), "database_url_file": "secrets/database-url", "issuer": cfg.issuer,
		"client_id": "personal-os-web", "redirect_url": "https://personal-os.example.test/auth/callback",
		"owner_subject": "owner-subject", "client_secret_file": "secrets/client-secret", "csrf_key_file": "secrets/csrf-key",
	}
	if cfg.google {
		file["google_calendar_enabled"] = true
		file["google_oauth_client_file"] = "secrets/google-client.json"
		file["google_token_keyring_file"] = "secrets/google-keyring.json"
		file["google_redirect_url"] = config.GoogleCalendarRedirectURL
	}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "personal-os.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func validKeyring() string {
	return `{"active_key_id":"` + markerKeyID + `","keys":{"` + markerKeyID + `":"` + markerKeyHex + `"}}`
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: Starting the real binary is the only way to see that a failed start prints one machine-readable cause, exits non-zero, and keeps raw errors off stderr.
// Risk: A wiring miss would print the DSN, a Secret path, or parser text, or leave the operator with an unexplained exit.
func TestServeFailureIsOneSafeJSONCause(t *testing.T) {
	const unreachableDSN = "postgresql://marker-db-user:marker-db-password@127.0.0.1:1/marker_db?sslmode=disable"
	cases := []struct {
		name      string
		cfg       serveConfig
		level     string
		wantEvent map[string]string
		// wantItems are the secret files that must be reported as validated at debug level.
		wantItems []string
	}{
		{
			name: "Google keyring rejected", level: "debug",
			cfg:       serveConfig{databaseURL: unreachableDSN, issuer: "https://marker-issuer.invalid/", google: true, keyring: `{"active_key_id":"` + markerKeyID + `","keys":{"` + markerKeyID + `":"marker-not-hex"}}`},
			wantEvent: map[string]string{"component": "startup", "config_item": "google_token_keyring", "validation": "shape", "reason": "not_hex64"},
		},
		{
			name: "Google disabled reaches the database at info level", level: "info",
			cfg:       serveConfig{databaseURL: unreachableDSN, issuer: "https://marker-issuer.invalid/"},
			wantEvent: map[string]string{"component": "db", "operation": "capture_db", "reason": "connection_failed"},
		},
		{
			name: "Google disabled reaches the database at debug level", level: "debug",
			cfg:       serveConfig{databaseURL: unreachableDSN, issuer: "https://marker-issuer.invalid/"},
			wantEvent: map[string]string{"component": "db", "operation": "capture_db", "reason": "connection_failed"},
			wantItems: []string{"database_url", "oidc_client_secret", "csrf_key"},
		},
		{
			name: "Google enabled reaches the database", level: "debug",
			cfg:       serveConfig{databaseURL: unreachableDSN, issuer: "https://marker-issuer.invalid/", google: true, keyring: validKeyring()},
			wantEvent: map[string]string{"component": "db", "operation": "capture_db", "reason": "connection_failed"},
			wantItems: []string{"database_url", "oidc_client_secret", "csrf_key", "google_oauth_client", "google_token_keyring"},
		},
		{
			name: "database URL cannot be parsed", level: "info",
			cfg:       serveConfig{databaseURL: "marker-db-password marker-db-user", issuer: "https://marker-issuer.invalid/"},
			wantEvent: map[string]string{"component": "db", "operation": "capture_db", "reason": "invalid_dsn"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath, dir := writeServeConfig(t, tc.cfg)
			run := startServe(t, "PERSONAL_OS_CONFIG_FILE="+configPath, "PERSONAL_OS_LOG_LEVEL="+tc.level)
			if code := run.wait(t); code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			if run.stderr.String() != "" {
				t.Fatal("serve wrote to stderr")
			}
			events := parseEvents(t, run.stdout.String())
			last := events[len(events)-1]
			failures := 0
			for _, event := range events {
				if event["event"] == "startup.failed" {
					failures++
				}
			}
			if failures != 1 || last["event"] != "startup.failed" || last["level"] != "ERROR" {
				t.Fatal("serve must end with exactly one startup.failed cause")
			}
			for key, want := range tc.wantEvent {
				if last[key] != want {
					t.Fatalf("startup.failed %s = %v, want %s", key, last[key], want)
				}
			}
			var gotItems []string
			for _, event := range events {
				if event["event"] == "config.validated" && event["config_item"] != nil {
					gotItems = append(gotItems, fmt.Sprint(event["config_item"]))
				}
			}
			if strings.Join(gotItems, ",") != strings.Join(tc.wantItems, ",") {
				t.Fatalf("validated secret files = %v, want %v", gotItems, tc.wantItems)
			}
			requireNoSecrets(t, map[string]string{
				"database password": "marker-db-password", "database user": "marker-db-user", "database name": "marker_db",
				"OIDC client secret": markerOIDCSecret, "CSRF key": markerCSRFKey, "Google client ID": markerGoogleID,
				"Google client secret": markerGoogleSecret, "keyring key ID": markerKeyID, "keyring key": markerKeyHex,
				"invalid key text": "marker-not-hex", "issuer": "marker-issuer", "Secret directory": dir,
			}, run.stdout.String(), run.stderr.String())
		})
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: PERSONAL_OS_LOG_LEVEL is read before configuration, so its failure path is separate and must not echo the bad value.
// Risk: Echoing the value would print operator-supplied text, and silently falling back would hide a typo.
func TestServeRejectsUnknownLogLevelWithoutEchoingIt(t *testing.T) {
	const level = "marker-level-value"
	run := startServe(t, "PERSONAL_OS_LOG_LEVEL="+level)
	if code := run.wait(t); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	events := parseEvents(t, run.stdout.String())
	if len(events) != 1 || events[0]["event"] != "startup.failed" || events[0]["config_item"] != "log_level" ||
		events[0]["validation"] != "enum" || events[0]["reason"] != "invalid_enum" || run.stderr.String() != "" {
		t.Fatal("an invalid log level must produce exactly one startup.failed event and no stderr")
	}
	requireNoSecrets(t, map[string]string{"log level": level}, run.stdout.String(), run.stderr.String())
}
