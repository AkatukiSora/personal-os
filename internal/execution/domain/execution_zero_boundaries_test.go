package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Execution references must fail closed through constructors, services, transactions, and direct ports.
// Risk: A zero command or owner could dispatch an operation with missing identity or authorization context.
// Contract: core.id.opaque / opaque-ExecutionID / opaque-PersonID / zero_boundaries / repository_scope
func TestExecutionZeroReferencesFailBeforePersistence(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	deadline, _ := foundation.NewDeadline(deadlineAt)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	for _, testCase := range []struct {
		name    string
		id      ExecutionID
		owner   foundation.PersonID
		command foundation.ID
	}{
		{name: "zero execution ID", id: ExecutionID{}, owner: owner, command: command},
		{name: "zero owner", id: id, owner: foundation.PersonID{}, command: command},
		{name: "zero command", id: id, owner: owner, command: foundation.ID{}},
	} {
		if got, err := NewExecution(testCase.id, testCase.owner, testCase.command, deadline, created); !errors.Is(err, foundation.ErrInvalid) || got.Snapshot() != (ExecutionSnapshot{}) {
			t.Errorf("NewExecution(%s)=(%+v, %v), want zero and ErrInvalid", testCase.name, got.Snapshot(), err)
		}
		valid, _ := NewExecution(id, owner, command, deadline, created)
		snapshot := valid.Snapshot()
		snapshot.ID, snapshot.Owner, snapshot.Command = testCase.id, testCase.owner, testCase.command
		if got, err := RestoreExecution(snapshot); !errors.Is(err, foundation.ErrInvalid) || got.Snapshot() != (ExecutionSnapshot{}) {
			t.Errorf("RestoreExecution(%s)=(%+v, %v), want zero and ErrInvalid", testCase.name, got.Snapshot(), err)
		}
	}
	if parsed, err := ParseExecutionID("invalid/id"); !errors.Is(err, foundation.ErrInvalid) || !parsed.IsZero() {
		t.Fatalf("ParseExecutionID invalid=(%q, %v), want zero and ErrInvalid", parsed.String(), err)
	}

	execution, _ := NewExecution(id, owner, command, deadline, created)
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	before, _ := transactions.load(owner, id)
	beforeChanges := transactions.changeLog()
	withinBefore, loadBefore, saveBefore := transactions.withinCalls, transactions.loadCalls, transactions.saveCalls
	clock := &fakeClock{now: deadlineAt}
	service, _ := NewService(clock, transactions)
	if got, err := service.Expire(context.Background(), foundation.PersonID{}, id, 1); !errors.Is(err, foundation.ErrInvalid) || got != (ExecutionSnapshot{}) || clock.calls.Load() != 0 {
		t.Fatalf("Expire(zero owner)=(%+v, %v), clock=%d", got, err, clock.calls.Load())
	}
	if got, err := service.Expire(context.Background(), owner, ExecutionID{}, 1); !errors.Is(err, foundation.ErrInvalid) || got != (ExecutionSnapshot{}) || clock.calls.Load() != 0 {
		t.Fatalf("Expire(zero ID)=(%+v, %v), clock=%d", got, err, clock.calls.Load())
	}
	if got, err := service.Stop(context.Background(), foundation.Principal{}, ExecutionID{}, 1); !errors.Is(err, foundation.ErrForbidden) || got != (ExecutionSnapshot{}) || clock.calls.Load() != 0 {
		t.Fatalf("Stop(zero actor and ID)=(%+v, %v), want actor precedence and no clock", got, err)
	}
	callbackCalls := 0
	if err := transactions.Within(context.Background(), foundation.PersonID{}, func(context.Context, Repository) error { callbackCalls++; return nil }); !errors.Is(err, foundation.ErrInvalid) || callbackCalls != 0 {
		t.Fatalf("Within(zero owner)=%v callbacks=%d, want ErrInvalid before callback", err, callbackCalls)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := transactions.Within(cancelled, owner, func(context.Context, Repository) error { callbackCalls++; return nil }); !errors.Is(err, context.Canceled) || callbackCalls != 0 {
		t.Fatalf("Within(cancelled context)=%v callbacks=%d, want context.Canceled before callback", err, callbackCalls)
	}
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		for _, args := range []struct {
			owner foundation.PersonID
			id    ExecutionID
		}{
			{owner: foundation.PersonID{}, id: id},
			{owner: owner, id: ExecutionID{}},
		} {
			if _, err := repository.Load(ctx, args.owner, args.id); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Load with zero owner/ID did not return ErrInvalid")
			}
		}
		if err := repository.Save(ctx, Execution{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		next, err := execution.Expire(deadlineAt)
		if err != nil {
			return err
		}
		snapshot := next.Snapshot()
		for _, edit := range []func(*ExecutionSnapshot){
			func(value *ExecutionSnapshot) { value.ID = ExecutionID{} },
			func(value *ExecutionSnapshot) { value.Owner = foundation.PersonID{} },
			func(value *ExecutionSnapshot) { value.Command = foundation.ID{} },
		} {
			forgedSnapshot := snapshot
			edit(&forgedSnapshot)
			forged := Execution{snapshot: forgedSnapshot}
			change := Change{Execution: forgedSnapshot.ID, Owner: forgedSnapshot.Owner, Version: forgedSnapshot.Version, State: forgedSnapshot.State, StopRequested: forgedSnapshot.StopRequested, At: forgedSnapshot.UpdatedAt}
			if err := repository.Save(ctx, forged, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero snapshot reference did not return ErrInvalid")
			}
		}
		for _, change := range []Change{
			{Owner: owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt},
			{Execution: id, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt},
			{Execution: id, Owner: owner, Version: snapshot.Version + 1, State: snapshot.State, At: snapshot.UpdatedAt},
		} {
			if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero/mismatched Change reference did not return ErrInvalid")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	after, err := transactions.load(owner, id)
	if err != nil || after.Snapshot() != before.Snapshot() || len(transactions.changeLog()) != len(beforeChanges) {
		t.Fatalf("zero references changed execution: before=%+v after=%+v changes=%+v err=%v", before.Snapshot(), after.Snapshot(), transactions.changeLog(), err)
	}
	if transactions.withinCalls != withinBefore+1 || transactions.loadCalls != loadBefore || transactions.saveCalls != saveBefore || clock.calls.Load() != 0 {
		t.Fatalf("zero references caused work: within=%d load=%d save=%d clock=%d", transactions.withinCalls, transactions.loadCalls, transactions.saveCalls, clock.calls.Load())
	}
}
