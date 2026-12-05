package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Execution may begin only strictly before its exclusive deadline.
// Risk: A late operation could be dispatched after its allowed lifetime.
// Contract: SEC-010 / execution-start-boundaries / core.deadline
func TestExecutionStartDeadlineBoundaries(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	for _, testCase := range []struct {
		name string
		now  time.Time
		want ExecutionState
		err  error
	}{
		{name: "before", now: deadlineAt.Add(-time.Nanosecond), want: ExecutionRunning},
		{name: "equal", now: deadlineAt, want: ExecutionPending, err: foundation.ErrExpired},
		{name: "after", now: deadlineAt.Add(time.Nanosecond), want: ExecutionPending, err: foundation.ErrExpired},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			pending, err := NewExecution(id, owner, command, deadline, created)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pending.BeginAttempt(testCase.now)
			if testCase.err != nil {
				if !errors.Is(err, testCase.err) || got.Snapshot() != (ExecutionSnapshot{}) || pending.Snapshot().State != ExecutionPending {
					t.Fatalf("BeginAttempt(%v) = (%+v, %v), want zero result, unchanged source, and %v", testCase.now, got.Snapshot(), err, testCase.err)
				}
				return
			}
			if err != nil || got.Snapshot().State != testCase.want {
				t.Fatalf("BeginAttempt(%v) = (%+v, %v), want state %v", testCase.now, got.Snapshot(), err, testCase.want)
			}
		})
	}
}

// Why: A person's stop must prevent a pending execution from becoming an attempt.
// Risk: A background retry could run an operation after the user asked to stop it.
// Contract: SEC-009 / NFR-009 / execution-stop-usecase
func TestExecutionStopUseCase(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(30 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	execution, err := NewExecution(id, owner, command, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	service, _ := NewService(&fakeClock{now: now}, transactions)
	result, err := service.Stop(context.Background(), actor, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := transactions.load(owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != ExecutionCancelled || !result.StopRequested || result.Version != 2 || loaded.Snapshot() != result {
		t.Fatalf("stop result=%+v reloaded=%+v, want committed cancellation", result, loaded.Snapshot())
	}
	if _, err := loaded.BeginAttempt(now); !errors.Is(err, foundation.ErrStopped) {
		t.Fatalf("BeginAttempt after stop error = %v, want ErrStopped", err)
	}
}

// Why: A running stop is a request, and an unknown outcome must remain unknown and non-retriable.
// Risk: Reporting cancellation or retrying could duplicate an operation with an uncertain result.
// Contract: core.execution.unknown / execution-running-stop
func TestRunningStopPreservesUnknownOutcome(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(30 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	pending, err := NewExecution(id, owner, command, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	running, err := pending.BeginAttempt(now)
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := running.RequestStop(now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot := stopped.Snapshot(); snapshot.State != ExecutionRunning || !snapshot.StopRequested || snapshot.Version != 3 {
		t.Fatalf("running stop = %+v, want running with stop requested", snapshot)
	}
	unknown, err := stopped.Finish(OutcomeUnknown, now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot := unknown.Snapshot(); snapshot.State != ExecutionUnknown || !snapshot.StopRequested {
		t.Fatalf("unknown result = %+v, want unknown with stop request preserved", snapshot)
	}
	if _, err := unknown.BeginAttempt(now); !errors.Is(err, foundation.ErrStopped) {
		t.Fatalf("BeginAttempt after requested stop error = %v, want ErrStopped", err)
	}

	withoutStop, err := running.Finish(OutcomeUnknown, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withoutStop.BeginAttempt(now); !errors.Is(err, foundation.ErrTransition) {
		t.Fatalf("BeginAttempt from unknown without stop request error = %v, want ErrTransition", err)
	}
}

// Why: Expiration must not rewrite a state that represents an attempted or terminal operation.
// Risk: Replacing an external result would destroy reconciliation evidence.
// Contract: core.execution.unknown / execution-terminal-no-rewrite
func TestExecutionExpireDoesNotRewriteOtherStates(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(time.Minute)
	deadlineAt := created.Add(time.Hour)
	deadline, _ := foundation.NewDeadline(deadlineAt)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	pending, _ := NewExecution(id, owner, command, deadline, created)
	running, _ := pending.BeginAttempt(now)
	terminal := []struct {
		name string
		item Execution
	}{
		{name: "running", item: running},
	}
	for _, outcome := range []Outcome{OutcomeSucceeded, OutcomeFailed, OutcomeUnknown} {
		finished, err := running.Finish(outcome, now)
		if err != nil {
			t.Fatal(err)
		}
		terminal = append(terminal, struct {
			name string
			item Execution
		}{name: []string{"", "succeeded", "failed", "unknown"}[outcome], item: finished})
	}
	for _, testCase := range terminal {
		t.Run(testCase.name, func(t *testing.T) {
			before := testCase.item.Snapshot()
			got, err := testCase.item.Expire(deadlineAt)
			if !errors.Is(err, foundation.ErrTransition) || got.Snapshot() != (ExecutionSnapshot{}) || testCase.item.Snapshot() != before {
				t.Fatalf("Expire() = (%+v, %v), want zero result, unchanged source, and ErrTransition", got.Snapshot(), err)
			}
		})
	}
}

// Why: New and Restore must reject zero references and inconsistent attempt state.
// Risk: A corrupt persisted execution could be treated as valid or retried incorrectly.
// Contract: core.restore / snapshot-invalid / opaque-ExecutionID / opaque-PersonID
func TestExecutionConstructionAndRestoreRejectInvalidValues(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	deadline, _ := foundation.NewDeadline(deadlineAt)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	valid, err := NewExecution(id, owner, command, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		edit func(*ExecutionSnapshot)
	}{
		{name: "zero id", edit: func(s *ExecutionSnapshot) { s.ID = ExecutionID{} }},
		{name: "zero owner", edit: func(s *ExecutionSnapshot) { s.Owner = foundation.PersonID{} }},
		{name: "zero command", edit: func(s *ExecutionSnapshot) { s.Command = foundation.ID{} }},
		{name: "zero version", edit: func(s *ExecutionSnapshot) { s.Version = 0 }},
		{name: "unknown state", edit: func(s *ExecutionSnapshot) { s.State = 99 }},
		{name: "pending with attempt", edit: func(s *ExecutionSnapshot) { s.Attempt = 1 }},
		{name: "pending with stop", edit: func(s *ExecutionSnapshot) { s.StopRequested = true }},
		{name: "cancelled without stop", edit: func(s *ExecutionSnapshot) { s.State = ExecutionCancelled }},
		{name: "expired with stop", edit: func(s *ExecutionSnapshot) { s.State = ExecutionExpired; s.StopRequested = true }},
		{name: "deadline before creation", edit: func(s *ExecutionSnapshot) { s.Deadline, _ = foundation.NewDeadline(created) }},
		{name: "updated before created", edit: func(s *ExecutionSnapshot) { s.UpdatedAt = created.Add(-time.Nanosecond) }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			snapshot := valid.Snapshot()
			testCase.edit(&snapshot)
			got, err := RestoreExecution(snapshot)
			if !errors.Is(err, foundation.ErrInvalid) || got.Snapshot() != (ExecutionSnapshot{}) {
				t.Fatalf("RestoreExecution() = (%+v, %v), want zero aggregate and ErrInvalid", got.Snapshot(), err)
			}
		})
	}
	if _, err := NewExecution(id, owner, command, deadline, deadlineAt); !errors.Is(err, foundation.ErrExpired) {
		t.Fatalf("NewExecution at deadline error = %v, want ErrExpired", err)
	}
}

// Why: Service ports must reject zero IDs and owners before invoking callbacks or persisting changes.
// Risk: Empty references could bypass service checks through a direct repository consumer.
// Contract: zero_boundaries / repository_scope / core.id.opaque
func TestExecutionPortsRejectZeroValues(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	execution, _ := NewExecution(id, owner, command, deadline, created)
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	service, _ := NewService(&fakeClock{now: created.Add(time.Minute)}, transactions)
	if result, err := service.Expire(context.Background(), foundation.PersonID{}, id, 1); !errors.Is(err, foundation.ErrInvalid) || result != (ExecutionSnapshot{}) {
		t.Fatalf("Expire(zero owner) = (%+v, %v), want zero snapshot and ErrInvalid", result, err)
	}
	if result, err := service.Expire(context.Background(), owner, ExecutionID{}, 1); !errors.Is(err, foundation.ErrInvalid) || result != (ExecutionSnapshot{}) {
		t.Fatalf("Expire(zero id) = (%+v, %v), want zero snapshot and ErrInvalid", result, err)
	}
	callbackCalls := 0
	if err := transactions.Within(context.Background(), foundation.PersonID{}, func(context.Context, Repository) error {
		callbackCalls++
		return nil
	}); !errors.Is(err, foundation.ErrInvalid) || callbackCalls != 0 {
		t.Fatalf("Within(zero owner) = (%v, callback calls %d), want ErrInvalid before callback", err, callbackCalls)
	}
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, ExecutionID{}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero id) did not return ErrInvalid")
		}
		if err := repository.Save(ctx, Execution{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
