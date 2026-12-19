package diagnostics

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func observedDatabase(t *testing.T) (*Database, *bytes.Buffer, *fakeClock) {
	t.Helper()
	var out bytes.Buffer
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	database := New(&out, LevelDebug).Database(OperationSourceDB)
	database.now = clock.Now
	database.Start()
	return database, &out, clock
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: A failed or slow statement must be reported by operation and a fixed reason, while the statement's SQL, arguments, and the server's error text, which carry row values and the connection string, are never read.
// Risk: Reading an error message or a PgError field would put personal data or a credential into the log, and a wrong class would send the operator to the wrong fix.
func TestDatabaseObserverClassifiesStatementsWithoutReadingValues(t *testing.T) {
	const marker = "marker-statement-value-7f3a"
	pgError := func(code string) error {
		return &pgconn.PgError{Code: code, Message: marker, Detail: marker, Hint: marker, TableName: marker,
			ConstraintName: marker, ColumnName: marker, Where: marker, InternalQuery: marker}
	}
	cases := []struct {
		name    string
		err     error
		elapsed time.Duration
		event   string // empty: nothing may be written
		level   string
		reason  string
		slow    bool
	}{
		{"fast success", nil, 10 * time.Millisecond, "", "", "", false},
		{"slow success", nil, 600 * time.Millisecond, "db.query_slow", "WARN", "", false},
		{"serialization failure", pgError("40001"), 5 * time.Millisecond, "db.operation_failed", "ERROR", "serialization_failure", false},
		{"deadlock", pgError("40P01"), 5 * time.Millisecond, "db.operation_failed", "ERROR", "deadlock", false},
		{"missing privilege", pgError("42501"), 5 * time.Millisecond, "db.operation_failed", "ERROR", "permission_denied", false},
		{"missing table", pgError("42P01"), 5 * time.Millisecond, "db.operation_failed", "ERROR", "schema_incompatible", false},
		{"statement cancelled by the server", pgError("57014"), 5 * time.Millisecond, "db.operation_failed", "ERROR", "timeout", false},
		{"context deadline", context.DeadlineExceeded, 5 * time.Millisecond, "db.operation_failed", "ERROR", "timeout", false},
		{"scan failure", pgx.ScanArgError{ColumnIndex: 0, Err: errors.New(marker)}, 5 * time.Millisecond, "db.operation_failed", "ERROR", "corrupt_data", false},
		{"connection dropped", io.ErrUnexpectedEOF, 5 * time.Millisecond, "db.operation_failed", "ERROR", "connection_failed", false},
		{"connection reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, 5 * time.Millisecond, "db.operation_failed", "ERROR", "connection_failed", false},
		{"check violation is not a conflict", pgError("23514"), 5 * time.Millisecond, "db.operation_failed", "ERROR", "unknown", false},
		{"unclassified error", errors.New(marker), 5 * time.Millisecond, "db.operation_failed", "ERROR", "unknown", false},
		{"slow and failed is one line", pgError("40001"), 700 * time.Millisecond, "db.operation_failed", "ERROR", "serialization_failure", true},
		{"unique violation is a conflict", pgError("23505"), 5 * time.Millisecond, "db.conflict", "WARN", "unique_conflict", false},
		{"cancelled context", context.Canceled, 5 * time.Millisecond, "", "", "", false},
		{"missing row", pgx.ErrNoRows, 5 * time.Millisecond, "", "", "", false},
		{"rollback of a finished transaction", pgx.ErrTxClosed, 5 * time.Millisecond, "", "", "", false},
		{"foreign key rejection is not found", pgError("23503"), 5 * time.Millisecond, "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database, out, clock := observedDatabase(t)
			ctx := WithOperation(WithCycle(context.Background(), NewCycleID()), OperationSourceSaveOccurrence)
			ctx = database.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT " + marker, Args: []any{marker}})
			clock.now = clock.now.Add(tc.elapsed)
			database.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: tc.err})

			if strings.Contains(out.String(), marker) {
				t.Fatal("a statement value reached the log")
			}
			lines := decodeLines(t, out.Bytes())
			if tc.event == "" {
				if len(lines) != 0 {
					t.Fatalf("wrote %d lines for a result that is not reported", len(lines))
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("wrote %d lines, want exactly one", len(lines))
			}
			line := lines[0]
			if line["event"] != tc.event || line["level"] != tc.level || line["component"] != "db" || line["operation"] != "source_save_occurrence" {
				t.Fatalf("event = %v", line)
			}
			if tc.reason != "" && line["reason"] != tc.reason {
				t.Fatalf("reason = %v, want %s", line["reason"], tc.reason)
			}
			if _, ok := line["cycle_id"]; !ok {
				t.Fatal("the cycle that caused the statement was not named")
			}
			if _, slow := line["slow"]; slow != tc.slow {
				t.Fatalf("slow key present = %t, want %t", slow, tc.slow)
			}
			for key := range line {
				if !documentedKeys[key] {
					t.Fatalf("undocumented key %q", key)
				}
			}
		})
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: Startup failures belong to the startup events, and a conflict is reported where the repository decides it; the observer must not duplicate either, and must name the pool when no step was tagged.
// Risk: A tracer that is live during startup writes a second line for the failure startup.failed already reports, and a connection error written as free text would carry the DSN.
func TestDatabaseObserverStaysSilentUntilStartedAndNamesTheStep(t *testing.T) {
	const marker = "marker-dsn-password-2c19"
	var out bytes.Buffer
	database := New(&out, LevelDebug).Database(OperationPlanningDB)
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	database.now = clock.Now

	failure := &pgconn.PgError{Code: "28P01", Message: marker}
	ctx := database.TraceConnectStart(context.Background(), pgx.TraceConnectStartData{})
	database.TraceConnectEnd(ctx, pgx.TraceConnectEndData{Err: failure})
	ctx = database.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{})
	database.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: failure})
	database.Conflict(context.Background(), ReasonRevisionConflict)
	if out.Len() != 0 {
		t.Fatal("the observer wrote before it was started")
	}

	database.Start()
	ctx = database.TraceConnectStart(context.Background(), pgx.TraceConnectStartData{})
	clock.now = clock.now.Add(40 * time.Millisecond)
	database.TraceConnectEnd(ctx, pgx.TraceConnectEndData{Err: failure})
	database.Conflict(WithOperation(context.Background(), OperationSourceBeginFetch), ReasonGenerationConflict)
	database.Conflict(context.Background(), ReasonRevisionConflict)
	var absent *Database
	absent.Conflict(context.Background(), ReasonRevisionConflict)
	absent.Start()

	if strings.Contains(out.String(), marker) {
		t.Fatal("a connection error value reached the log")
	}
	lines := decodeLines(t, out.Bytes())
	if len(lines) != 3 {
		t.Fatalf("wrote %d lines, want connect_failed and two conflicts", len(lines))
	}
	if lines[0]["event"] != "db.connect_failed" || lines[0]["level"] != "ERROR" || lines[0]["reason"] != "authentication_failed" || lines[0]["operation"] != "planning_db" || lines[0]["duration_ms"] != float64(40) {
		t.Fatalf("connect failure = %v", lines[0])
	}
	if lines[1]["event"] != "db.conflict" || lines[1]["operation"] != "source_begin_fetch" || lines[1]["reason"] != "generation_conflict" || lines[1]["level"] != "WARN" {
		t.Fatalf("tagged conflict = %v", lines[1])
	}
	if lines[2]["operation"] != "planning_db" || lines[2]["reason"] != "revision_conflict" {
		t.Fatalf("untagged conflict = %v", lines[2])
	}
}

// Contract: docs/security.md / operator-diagnosability.
// Why: A database event names the repository step by a fixed string; an operation added without one is written as "unknown", which hides which step was slow or failing.
// Risk: The names are an array literal that silently ends at its last entry, so a new operation at the end of the list is the one most likely to lose its name.
func TestEveryRepositoryOperationHasAFixedName(t *testing.T) {
	for operation := OperationUnknown + 1; operation < operationCount; operation++ {
		if operation.name() == "unknown" {
			t.Fatalf("operation %d has no fixed name", operation)
		}
	}
}
