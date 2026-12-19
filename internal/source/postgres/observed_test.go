package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
)

// Contract: logging-spec §6.2 / db-runtime-diagnostics.
// Why: Against a real server, a stale write, a row that cannot be scanned, and a slow statement must each be reported once by the step that ran and a fixed reason, while the SQL text, the statement's values, and the driver's error text are not read.
// Risk: The pgx hook is the only place that sees these statements; a hook that reads the query or an error message would put a Calendar value or the connection string into the log, and one that is never installed would leave a database stall invisible.
func TestObservedPoolReportsConflictScanFailureAndSlowStatementWithoutValues(t *testing.T) {
	const marker = "marker-statement-value-b83f"
	dsn := os.Getenv("PERSONAL_OS_TEST_DSN")
	if dsn == "" {
		t.Fatal("PERSONAL_OS_TEST_DSN is required for the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var out bytes.Buffer
	observer := diagnostics.New(&out, diagnostics.LevelDebug).Database(diagnostics.OperationSourceDB)
	repository, err := OpenObserved(ctx, dsn, observer)
	if err != nil {
		t.Fatalf("open observed PostgreSQL runtime repository: %v", err)
	}
	t.Cleanup(repository.Close)
	if err := repository.CheckSchema(ctx); err != nil {
		t.Fatalf("check schema: %v", err)
	}
	if out.Len() != 0 {
		t.Fatal("the observer wrote during startup, which the startup events own")
	}
	observer.Start()

	source := createTestSource(t, ctx, repository, "Synthetic observed source")
	if _, err := repository.PauseSource(ctx, source.ID, source.Revision+5); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("pause at a stale revision error = %v, want conflict", err)
	}
	var number int64
	scanContext := diagnostics.WithOperation(ctx, diagnostics.OperationSourceGet)
	if err := repository.pool.QueryRow(scanContext, "SELECT '"+marker+"'::text").Scan(&number); err == nil {
		t.Fatal("scanning text into an integer succeeded")
	}
	slowContext := diagnostics.WithOperation(ctx, diagnostics.OperationSourceCheckFetch)
	if _, err := repository.pool.Exec(slowContext, "SELECT pg_sleep(0.7)"); err != nil {
		t.Fatalf("run a slow statement: %v", err)
	}

	if strings.Contains(out.String(), marker) {
		t.Fatal("a statement value reached the log")
	}
	found := map[string]map[string]any{}
	for _, raw := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatal("log output line is not one JSON object")
		}
		event, _ := line["event"].(string)
		operation, _ := line["operation"].(string)
		found[event+"/"+operation] = line
	}
	conflict := found["db.conflict/source_pause"]
	if conflict == nil || conflict["reason"] != "revision_conflict" || conflict["level"] != "WARN" {
		t.Fatalf("conflict line = %v", conflict)
	}
	failed := found["db.operation_failed/source_get"]
	if failed == nil || failed["reason"] != "corrupt_data" || failed["level"] != "ERROR" {
		t.Fatalf("scan failure line = %v", failed)
	}
	slow := found["db.query_slow/source_check_fetch"]
	if duration, _ := slow["duration_ms"].(float64); slow == nil || slow["level"] != "WARN" || duration < 500 {
		t.Fatalf("slow statement line = %v", slow)
	}
}
