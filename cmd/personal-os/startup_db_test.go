package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	migrationfiles "github.com/AkatukiSora/personal-os/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func withDatabase(t *testing.T, dsn, database string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("PostgreSQL test DSN is not a URL")
	}
	parsed.Path = "/" + database
	return parsed.String()
}

// scratchDatabase creates an empty database, applies the repository's
// migrations as the admin role (which grants the runtime role what production
// grants), then applies damage, which models an out-of-date or mis-granted
// deployment. It returns the runtime role's DSN for that database.
func scratchDatabase(t *testing.T, adminDSN, runtimeDSN, damage string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	name := "logging_" + strings.ReplaceAll(uuid.NewString(), "-", "_")
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatal("connect admin role")
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal("create scratch database")
	}
	scratch, err := pgx.Connect(ctx, withDatabase(t, adminDSN, name))
	if err != nil {
		t.Fatal("connect admin role to scratch database")
	}
	defer func() { _ = scratch.Close(ctx) }()

	dir := t.TempDir()
	if err := migrationfiles.Export(dir); err != nil {
		t.Fatal("export migrations")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatal("no migration files exported")
	}
	for _, file := range files { // Glob returns names in lexical order, which is migration order.
		sql, err := os.ReadFile(file)
		if err != nil {
			t.Fatal("read migration")
		}
		if _, err := scratch.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s", filepath.Base(file))
		}
	}
	if damage != "" {
		if _, err := scratch.Exec(ctx, damage); err != nil {
			t.Fatal("apply schema damage")
		}
	}
	return withDatabase(t, runtimeDSN, name)
}

// Contract: docs/security.md / no-secret-in-logs; docs/testing.md / integration-tests-never-skip-on-missing-database.
// Why: Startup must name the failing database step with a fixed reason for each distinct failure, and a healthy start must report every step in order, against a real PostgreSQL server with the production runtime role.
// Risk: Misclassified or unreported schema, privilege, or singleton failures leave a restart loop undiagnosable, and a leaked DSN would expose the database credential.
func TestStartupSchemaDiagnostics(t *testing.T) {
	if os.Getenv("PERSONAL_OS_LOGGING_DB_TEST") != "1" {
		t.Skip("selected by the hosted CI step with PERSONAL_OS_LOGGING_DB_TEST=1")
	}
	adminDSN, runtimeDSN := os.Getenv("PERSONAL_OS_TEST_ADMIN_DSN"), os.Getenv("PERSONAL_OS_TEST_DSN")
	if adminDSN == "" || runtimeDSN == "" {
		t.Fatal("PERSONAL_OS_TEST_ADMIN_DSN and PERSONAL_OS_TEST_DSN are required when PERSONAL_OS_LOGGING_DB_TEST=1")
	}

	// The OIDC provider must be reachable over HTTPS during startup; this fake
	// serves only its discovery document and is trusted through SSL_CERT_FILE.
	var provider *httptest.Server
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
	defer provider.Close()
	certFile := filepath.Join(t.TempDir(), "provider.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	// Events are written as event/operation. A server that starts reports every
	// step in order; a failing one stops at the failing step, which is
	// connected but never schema_checked.
	cases := []struct {
		name   string
		damage string
		events []string
		reason string // empty: the server must start, listen, and stop on SIGTERM
	}{
		{"complete schema starts and stops", "", []string{
			"startup.started", "config.validated",
			"db.connected/capture_db", "db.schema_checked/capture_db",
			"db.connected/source_db", "db.schema_checked/source_db",
			"db.connected/planning_db", "db.schema_checked/planning_db",
			"http.listening", "shutdown.started", "shutdown.completed",
		}, ""},
		{"capture table absent", "DROP TABLE public.captures", []string{
			"startup.started", "config.validated",
			"db.connected/capture_db", "startup.failed/capture_db",
		}, "schema_incompatible"},
		{"calendar preferences singleton absent", "DELETE FROM public.calendar_preferences", []string{
			"startup.started", "config.validated",
			"db.connected/capture_db", "db.schema_checked/capture_db",
			"db.connected/source_db", "startup.failed/source_db",
		}, "required_row_missing"},
		{"planning table unreadable by the runtime role", "REVOKE SELECT ON public.planning_routes FROM personal_os_runtime", []string{
			"startup.started", "config.validated",
			"db.connected/capture_db", "db.schema_checked/capture_db",
			"db.connected/source_db", "db.schema_checked/source_db",
			"db.connected/planning_db", "startup.failed/planning_db",
		}, "permission_denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scratchDSN := scratchDatabase(t, adminDSN, runtimeDSN, tc.damage)
			configPath, _ := writeServeConfig(t, serveConfig{databaseURL: scratchDSN, issuer: provider.URL})
			run := startServe(t, "PERSONAL_OS_CONFIG_FILE="+configPath, "SSL_CERT_FILE="+certFile)

			wantExit := 1
			if tc.reason == "" {
				wantExit = 0
				deadline := time.Now().Add(45 * time.Second)
				for !strings.Contains(run.stdout.String(), `"event":"http.listening"`) {
					if time.Now().After(deadline) {
						t.Fatal("server did not report http.listening")
					}
					time.Sleep(50 * time.Millisecond)
				}
				if err := run.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			if code := run.wait(t); code != wantExit {
				t.Fatalf("exit code = %d, want %d", code, wantExit)
			}
			if run.stderr.String() != "" {
				t.Fatal("serve wrote to stderr")
			}

			var got []string
			events := parseEvents(t, run.stdout.String())
			for _, event := range events {
				name, _ := event["event"].(string)
				if operation, ok := event["operation"].(string); ok {
					name += "/" + operation
				}
				got = append(got, name)
			}
			if strings.Join(got, " ") != strings.Join(tc.events, " ") {
				t.Fatalf("events = %v, want %v", got, tc.events)
			}
			if last := events[len(events)-1]; tc.reason != "" && (last["reason"] != tc.reason || last["level"] != "ERROR" || last["component"] != "db") {
				t.Fatalf("final event = %v, want a db failure with reason %s", last, tc.reason)
			}
			requireNoSecrets(t, map[string]string{"scratch database URL": scratchDSN, "runtime DSN": runtimeDSN}, run.stdout.String(), run.stderr.String())
		})
	}
}
