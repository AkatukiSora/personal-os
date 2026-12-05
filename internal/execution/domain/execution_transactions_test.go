package domain

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Idempotent terminal operations must not create revisions, and deadline/version limits stay exclusive.
// Risk: Repeated processing could fabricate audit entries or reopen a terminal execution.
// Contract: core.version / core.deadline / no-op-version-clock
func TestExecutionNoOpVersionAndClockBoundaries(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	pending, _ := NewExecution(id, owner, command, deadline, created)
	expired, _ := pending.Expire(deadlineAt)
	transactions := newMemoryTransactions()
	transactions.seed(expired)
	clock := &fakeClock{now: deadlineAt}
	service, _ := NewService(clock, transactions)
	result, err := service.Expire(context.Background(), owner, id, 2)
	if err != nil || result != expired.Snapshot() || clock.calls.Load() != 1 || transactions.saveCalls != 0 || len(transactions.changeLog()) != 0 {
		t.Fatalf("no-op Expire = (%+v, %v), clock=%d saves=%d changes=%+v", result, err, clock.calls.Load(), transactions.saveCalls, transactions.changeLog())
	}
	actor := executionPrincipal(t, owner)
	stopped, err := service.Stop(context.Background(), actor, id, 2)
	if err != nil || stopped != expired.Snapshot() || clock.calls.Load() != 2 || transactions.saveCalls != 0 || len(transactions.changeLog()) != 0 {
		t.Fatalf("no-op Stop = (%+v, %v), clock=%d saves=%d changes=%+v", stopped, err, clock.calls.Load(), transactions.saveCalls, transactions.changeLog())
	}
	if _, err := service.Expire(context.Background(), owner, id, 1); !errors.Is(err, foundation.ErrConflict) || clock.calls.Load() != 2 {
		t.Fatalf("stale Expire error=%v clock=%d, want ErrConflict before clock", err, clock.calls.Load())
	}
	if next, err := expired.Expire(deadlineAt.Add(-time.Nanosecond)); !errors.Is(err, foundation.ErrInvalid) || next.Snapshot() != (ExecutionSnapshot{}) {
		t.Fatalf("Expire with regressing time=(%+v, %v), want zero result and ErrInvalid", next.Snapshot(), err)
	}
	maxedSnapshot := pending.Snapshot()
	maxedSnapshot.Version = ^uint64(0)
	maxed, err := RestoreExecution(maxedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := maxed.Expire(deadlineAt); !errors.Is(err, foundation.ErrConflict) || next.Snapshot() != (ExecutionSnapshot{}) {
		t.Fatalf("Expire at max version=(%+v, %v), want zero result and ErrConflict", next.Snapshot(), err)
	}
}

// Why: Callback, save, cancellation, commit, and panic failures must roll back execution and changes atomically.
// Risk: A partially persisted expiry could permit dispatch or hide the terminal transition from reconciliation.
// Contract: core.tx / tx-atomic-failure
func TestExecutionTransactionFailuresRollback(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	execution, _ := NewExecution(id, owner, command, deadline, created)
	for _, failure := range []string{"callback", "direct callback", "save", "commit", "cancel after save", "panic after save"} {
		t.Run(failure, func(t *testing.T) {
			transactions := newMemoryTransactions()
			transactions.seed(execution)
			if failure == "callback" {
				transactions.failCallback = errors.New("callback failed")
			}
			if failure == "save" {
				transactions.failSave = errors.New("save failed")
			}
			if failure == "commit" {
				transactions.failCommit = errors.New("commit failed")
			}
			if failure == "direct callback" || failure == "cancel after save" || failure == "panic after save" {
				ctx, cancel := context.WithCancel(context.Background())
				callbackErr := errors.New("callback failed")
				call := func() error {
					return transactions.Within(ctx, owner, func(txctx context.Context, repository Repository) error {
						current, err := repository.Load(txctx, owner, id)
						if err != nil {
							return err
						}
						next, err := current.Expire(deadlineAt)
						if err != nil {
							return err
						}
						snapshot := next.Snapshot()
						change := Change{Execution: id, Owner: owner, Version: snapshot.Version, State: snapshot.State, StopRequested: snapshot.StopRequested, At: snapshot.UpdatedAt}
						if err := repository.Save(txctx, next, 1, []Change{change}); err != nil {
							return err
						}
						switch failure {
						case "direct callback":
							return callbackErr
						case "cancel after save":
							cancel()
							return nil
						default:
							panic("rollback probe")
						}
					})
				}
				if failure == "panic after save" {
					func() {
						defer func() {
							if recover() == nil {
								t.Error("callback panic was swallowed")
							}
						}()
						_ = call()
					}()
				} else if err := call(); err == nil {
					t.Fatal("Within unexpectedly committed a failing callback")
				}
				cancel()
			} else {
				service, _ := NewService(&fakeClock{now: deadlineAt}, transactions)
				result, err := service.Expire(context.Background(), owner, id, 1)
				if err == nil || result != (ExecutionSnapshot{}) {
					t.Fatalf("Expire()=(%+v, %v), want zero result and injected error", result, err)
				}
			}
			loaded, err := transactions.load(owner, id)
			if err != nil || loaded.Snapshot() != execution.Snapshot() || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed transaction changed committed state: snapshot=%+v changes=%+v err=%v", loaded.Snapshot(), transactions.changeLog(), err)
			}
		})
	}
}

// Why: Expire must return no candidate state and leave the repository untouched on every transaction failure phase.
// Risk: A non-committed expiry could suppress valid work or hide inconsistent state from reconciliation.
// Contract: core.tx / tx-atomic-failure
func TestExecutionServiceTransactionFailuresReturnZeroAndRollback(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	execution, _ := NewExecution(id, owner, command, deadline, created)
	for _, testCase := range []struct {
		name string
		want error
	}{
		{name: "callback error", want: errors.New("callback failed")},
		{name: "Save error", want: errors.New("save failed")},
		{name: "commit error", want: errors.New("commit failed")},
		{name: "context cancelled before", want: context.Canceled},
		{name: "context cancelled after Save", want: context.Canceled},
		{name: "panic in callback"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			transactions := newMemoryTransactions()
			transactions.seed(execution)
			before, err := transactions.load(owner, id)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch testCase.name {
			case "callback error":
				transactions.failCallback = testCase.want
			case "Save error":
				transactions.failSave = testCase.want
			case "commit error":
				transactions.failCommit = testCase.want
			case "context cancelled before":
				cancel()
			case "context cancelled after Save":
				transactions.cancelAfterSave = cancel
			case "panic in callback":
				transactions.panicAfterSave = true
			}
			service, _ := NewService(&fakeClock{now: deadlineAt}, transactions)
			if testCase.name == "panic in callback" {
				panicked := false
				func() {
					defer func() { panicked = recover() != nil }()
					_, _ = service.Expire(ctx, owner, id, 1)
				}()
				if !panicked {
					t.Fatal("Service.Expire swallowed a callback panic")
				}
			} else if result, err := service.Expire(ctx, owner, id, 1); !errors.Is(err, testCase.want) || result != (ExecutionSnapshot{}) {
				t.Fatalf("Expire()=(%+v, %v), want zero result and error %v", result, err, testCase.want)
			}
			after, err := transactions.load(owner, id)
			if err != nil || after.Snapshot() != before.Snapshot() || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed Service.Expire changed committed state: before=%+v after=%+v changes=%+v err=%v", before.Snapshot(), after.Snapshot(), transactions.changeLog(), err)
			}
		})
	}
}

// Why: Invalid persisted execution values must be reported as corrupt storage, not a rejected command.
// Risk: Corrupt execution state could be interpreted as permission to start or rewrite terminal work.
// Contract: core.restore / snapshot-invalid / ErrCorrupt adapter boundary
func TestExecutionRepositoryWrapsInvalidSnapshotAsCorrupt(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	execution, _ := NewExecution(id, owner, command, deadline, created)
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	corrupt := execution.Snapshot()
	corrupt.State = ExecutionState(99)
	transactions.executions[id.String()] = corrupt
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, id); !errors.Is(err, foundation.ErrCorrupt) {
			return errors.New("Load of invalid persisted state did not wrap ErrCorrupt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if transactions.executions[id.String()] != corrupt || len(transactions.changeLog()) != 0 {
		t.Fatalf("corrupt snapshot or change log changed: snapshot=%+v changes=%+v", transactions.executions[id.String()], transactions.changeLog())
	}
}

// Why: Owner scoping and compare-and-swap must protect execution writes under direct and concurrent use.
// Risk: Cross-owner access or a lost expiry update could trigger an unauthorized or duplicate command.
// Contract: ARCH-002 / core.tx / tx-owner-cas
func TestExecutionRepositoryOwnerAndCAS(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	execution, _ := NewExecution(id, owner, command, deadline, created)
	otherID, _ := ParseExecutionID("execution-synthetic-2")
	otherExecution, _ := NewExecution(otherID, otherOwner, command, deadline, created)
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	transactions.seed(otherExecution)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, otherOwner, otherID); !errors.Is(err, foundation.ErrNotFound) {
			return errors.New("cross-owner Load did not return ErrNotFound")
		}
		next, err := otherExecution.Expire(deadlineAt)
		if err != nil {
			return err
		}
		snapshot := next.Snapshot()
		change := Change{Execution: otherID, Owner: otherOwner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrForbidden) {
			return errors.New("cross-owner Save did not return ErrForbidden")
		}
		next, err = execution.Expire(deadlineAt)
		if err != nil {
			return err
		}
		snapshot = next.Snapshot()
		change = Change{Execution: id, Owner: owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt}
		if err := repository.Save(ctx, next, 0, []Change{change}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("stale expected version did not return ErrConflict")
		}
		if err := repository.Save(ctx, execution, 0, []Change{{Execution: id, Owner: owner, Version: 1, State: ExecutionPending, At: created}}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("insert with an existing ID did not return ErrConflict")
		}
		change.Execution = ExecutionID{}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("zero Change execution ID did not return ErrInvalid")
		}
		if err := transactions.Within(ctx, owner, func(context.Context, Repository) error { return nil }); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("nested Within did not return ErrInvalid")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := transactions.load(owner, id); loaded.Snapshot() != execution.Snapshot() || len(transactions.changeLog()) != 0 {
		t.Fatalf("rejected writes changed state: %+v changes=%+v", loaded.Snapshot(), transactions.changeLog())
	}

	parallelTransactions := newMemoryTransactions()
	parallelTransactions.seed(execution)
	service, _ := NewService(&fakeClock{now: deadlineAt}, parallelTransactions)
	expectedWinner, err := execution.Expire(deadlineAt)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := expectedWinner.Snapshot()
	winnerChange := Change{Execution: id, Owner: owner, Version: winnerSnapshot.Version, State: winnerSnapshot.State, StopRequested: winnerSnapshot.StopRequested, At: winnerSnapshot.UpdatedAt}
	var wg sync.WaitGroup
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ready <- struct{}{}
			<-start
			_, err := service.Expire(context.Background(), owner, id, 1)
			results <- err
		}()
	}
	for range 2 {
		<-ready
	}
	close(start)
	wg.Wait()
	close(results)
	succeeded, conflicted := 0, 0
	for err := range results {
		if err == nil {
			succeeded++
		} else if errors.Is(err, foundation.ErrConflict) {
			conflicted++
		} else {
			t.Fatalf("concurrent Expire error=%v, want success or ErrConflict", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent results success=%d conflict=%d, want one commit and one conflict", succeeded, conflicted)
	}
	loaded, err := parallelTransactions.load(owner, id)
	if err != nil || !reflect.DeepEqual(loaded.Snapshot(), winnerSnapshot) {
		t.Fatalf("concurrent Expire stored snapshot=%+v err=%v, want winner %+v", loaded.Snapshot(), err, winnerSnapshot)
	}
	if changes := parallelTransactions.changeLog(); !reflect.DeepEqual(changes, []Change{winnerChange}) {
		t.Fatalf("concurrent Expire changes=%+v, want winner change %+v", changes, winnerChange)
	}
}

// Why: A positive stale version must not overwrite a committed execution or append another change.
// Risk: A stale write could replace terminal execution state or duplicate its audit record.
// Contract: core.tx / tx-owner-cas / sequential direct Save of positive stale expected after successful Save
func TestExecutionSerializedTransactionCAS(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	initial, err := NewExecution(id, owner, command, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Snapshot().Version != 1 {
		t.Fatalf("seed version=%d, want 1", initial.Snapshot().Version)
	}
	next, err := initial.Expire(deadlineAt)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := next.Snapshot()
	if winnerSnapshot.Version != 2 {
		t.Fatalf("next version=%d, want 2", winnerSnapshot.Version)
	}
	change := Change{Execution: id, Owner: owner, Version: winnerSnapshot.Version, State: winnerSnapshot.State, StopRequested: winnerSnapshot.StopRequested, At: winnerSnapshot.UpdatedAt}
	transactions := newMemoryTransactions()
	transactions.seed(initial)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		return repository.Save(ctx, next, 1, []Change{change})
	}); err != nil {
		t.Fatalf("first direct Save: %v", err)
	}
	staleErr := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		err := repository.Save(ctx, next, 1, []Change{change})
		if err == nil {
			return errors.New("stale direct Save unexpectedly succeeded")
		}
		return err
	})
	if !errors.Is(staleErr, foundation.ErrConflict) {
		t.Fatalf("stale direct Save transaction error=%v, want ErrConflict", staleErr)
	}
	var reloaded ExecutionSnapshot
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		loaded, err := repository.Load(ctx, owner, id)
		if err != nil {
			return err
		}
		reloaded = loaded.Snapshot()
		return nil
	}); err != nil {
		t.Fatalf("reload after stale Save rollback: %v", err)
	}
	if !reflect.DeepEqual(reloaded, winnerSnapshot) {
		t.Fatalf("reloaded snapshot=%+v, want winner %+v", reloaded, winnerSnapshot)
	}
	if changes := transactions.changeLog(); !reflect.DeepEqual(changes, []Change{change}) {
		t.Fatalf("change log=%+v, want only winner change %+v", changes, change)
	}
}

func executionPrincipal(t *testing.T, owner foundation.PersonID) foundation.Principal {
	t.Helper()
	subject, err := foundation.ParseID("principal-synthetic-1")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := foundation.NewPrincipal(foundation.Human, subject, owner)
	if err != nil {
		t.Fatal(err)
	}
	return actor
}
