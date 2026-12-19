package diagnostics

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/version"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func decodeLines(t *testing.T, output []byte) []map[string]any {
	t.Helper()
	var lines []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal("log output line is not one JSON object")
		}
		lines = append(lines, line)
	}
	return lines
}

// documentedKeys is the complete set of keys an event may carry.
var documentedKeys = map[string]bool{
	"time": true, "level": true, "msg": true, "event": true, "component": true,
	"reason": true, "duration_ms": true, "config_item": true, "validation": true, "operation": true,
	"google_enabled": true, "build_revision": true, "go_version": true, "image_digest_state": true,
	"request_id": true, "method": true, "route": true, "status": true, "authenticated": true,
	"phase": true, "outcome": true, "oauth_error": true, "upstream_status": true,
	"cycle_id": true, "slow": true, "source_count": true, "calendar_count": true, "page_count": true,
	"received_count": true, "saved_count": true, "cancelled_count": true, "unknown_count": true,
	"partial_count": true, "failed_count": true, "deleted_count": true, "source_slot": true,
	"calendar_slot": true, "generation": true, "cursor_kind": true, "cursor_action": true, "has_more": true,
	"budget_scope": true, "budget_ms": true, "remaining_ms": true,
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: Operators read startup logs by field, and a field outside the documented set could carry a secret or personal value.
// Risk: Any key added without review can leak configuration or user data, and an unset enum must not print an arbitrary value.
func TestEveryEventIsOneJSONLineWithDocumentedKeysOnly(t *testing.T) {
	var out bytes.Buffer
	logger := New(&out, LevelDebug)
	const unset = 250
	logger.StartupStarted(version.Current())
	logger.ConfigValidated(true)
	logger.ConfigItemValidated(ConfigItem(unset))
	logger.StartupConfigFailed(ConfigItem(unset), Validation(unset), Reason(unset))
	logger.StartupDatabaseFailed(Operation(unset), Reason(unset))
	logger.StartupFailed(OperationHTTPListen, ReasonListenFailed)
	logger.DBConnected(OperationCaptureDB)
	logger.DBSchemaChecked(OperationSourceDB)
	logger.HTTPListening()
	logger.ShutdownStarted()
	logger.ShutdownCompleted(-time.Second)
	logger.ShutdownFailed(OperationHTTPShutdown, ReasonTimeout, 1500*time.Millisecond)
	logger.FetchLoopStopped()

	if got := bytes.Count(out.Bytes(), []byte("\n")); got != 13 {
		t.Fatalf("emitted %d lines for 13 events", got)
	}
	for _, line := range decodeLines(t, out.Bytes()) {
		for key := range line {
			if !documentedKeys[key] {
				t.Fatalf("event %v has undocumented key %q", line["event"], key)
			}
		}
		if line["msg"] != line["event"] || !strings.HasSuffix(fmt.Sprint(line["time"]), "Z") {
			t.Fatalf("event %v has an unexpected message or non-UTC time", line["event"])
		}
	}
	if !strings.Contains(out.String(), `"config_item":"unknown"`) || !strings.Contains(out.String(), `"reason":"unknown"`) {
		t.Fatal("an unset enum value was not reported as the fixed unknown value")
	}
	if !strings.Contains(out.String(), `"duration_ms":0`) {
		t.Fatal("a negative duration was not clamped to zero")
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: PERSONAL_OS_LOG_LEVEL is operator input that selects verbosity before configuration is loaded.
// Risk: Accepting a loose spelling hides a typo, and a level that does not filter floods logs or hides failures.
func TestParseLevelAcceptsOnlyTheFourNamesAndFiltersBelowIt(t *testing.T) {
	for value, want := range map[string]Level{"": LevelInfo, "info": LevelInfo, "debug": LevelDebug, "warn": LevelWarn, "error": LevelError} {
		if got, ok := ParseLevel(value); !ok || got != want {
			t.Fatalf("ParseLevel(%q) = %v, %v", value, got, ok)
		}
	}
	for _, value := range []string{"INFO", " info", "trace", "0"} {
		if _, ok := ParseLevel(value); ok {
			t.Fatalf("ParseLevel(%q) accepted an unsupported level", value)
		}
	}

	var out bytes.Buffer
	logger := New(&out, LevelError)
	logger.ConfigItemValidated(ConfigItemDatabaseURL)
	logger.HTTPListening()
	logger.StartupFailed(OperationHTTPListen, ReasonListenFailed)
	if lines := decodeLines(t, out.Bytes()); len(lines) != 1 || lines[0]["level"] != "ERROR" {
		t.Fatal("error level did not suppress debug and info events")
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: PostgreSQL errors can contain the connection string, SQL, or row values, so only their type and SQLSTATE may select a reason.
// Risk: Misclassification sends an operator to the wrong fix; reading the message would leak a DSN into the log.
func TestClassifyDatabaseUsesErrorTypesAndSQLStateOnly(t *testing.T) {
	const dsnMarker = "marker-dsn-password"
	_, refused := pgconn.Connect(context.Background(), "postgresql://runtime:"+dsnMarker+"@127.0.0.1:1/personal_os?sslmode=disable")
	if refused == nil {
		t.Fatal("connection to a closed port unexpectedly succeeded")
	}
	cases := []struct {
		name string
		err  error
		want Reason
	}{
		{"invalid dsn", fmt.Errorf("open: %w", &pgconn.ParseConfigError{ConnString: dsnMarker}), ReasonInvalidDSN},
		{"password rejected", fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01", Message: dsnMarker}), ReasonAuthenticationFailed},
		{"missing privilege", &pgconn.PgError{Code: "42501", Message: dsnMarker}, ReasonPermissionDenied},
		{"missing table", &pgconn.PgError{Code: "42P01"}, ReasonSchemaIncompatible},
		{"missing column", &pgconn.PgError{Code: "42703"}, ReasonSchemaIncompatible},
		{"missing singleton row", fmt.Errorf("probe: %w", pgx.ErrNoRows), ReasonRequiredRowMissing},
		{"deadline", fmt.Errorf("connect: %w", context.DeadlineExceeded), ReasonTimeout},
		{"refused", refused, ReasonConnectionFailed},
		{"unclassified", errors.New(dsnMarker), ReasonUnknown},
	}
	for _, tc := range cases {
		if got := ClassifyDatabase(tc.err); got != tc.want {
			t.Errorf("%s: reason = %s, want %s", tc.name, got.name(), tc.want.name())
		}
	}
}
