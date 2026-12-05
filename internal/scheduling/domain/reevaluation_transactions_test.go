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

// Why: Cancel is idempotent without a revision, but still rejects stale and regressing inputs.
// Risk: Repeated cancellation could create misleading history or permit timeline regression.
// Contract: core.version / no-op-version-clock
func TestReevaluationNoOpVersionAndClockBoundaries(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(time.Minute)
	now := created.Add(2 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	pending, _ := NewReevaluation(id, owner, target, runAt, deadline, created)
	cancelled, _ := pending.Cancel(now)
	transactions := newMemoryTransactions()
	transactions.seed(cancelled)
	clock := &fakeClock{now: now}
	service, _ := NewService(clock, transactions)
	actor := reevaluationPrincipal(t, owner)
	result, err := service.Cancel(context.Background(), actor, id, 2)
	if err != nil || result != cancelled.Snapshot() || clock.calls.Load() != 1 || transactions.saveCalls != 0 || len(transactions.changeLog()) != 0 {
		t.Fatalf("no-op Cancel=(%+v, %v), clock=%d saves=%d changes=%+v", result, err, clock.calls.Load(), transactions.saveCalls, transactions.changeLog())
	}
	if _, err := service.Cancel(context.Background(), actor, id, 1); !errors.Is(err, foundation.ErrConflict) || clock.calls.Load() != 1 {
		t.Fatalf("stale Cancel error=%v clock=%d, want ErrConflict before clock", err, clock.calls.Load())
	}
	if next, err := cancelled.Cancel(created); !errors.Is(err, foundation.ErrInvalid) || next != (Reevaluation{}) {
		t.Fatalf("Cancel with regressing time=(%+v, %v), want zero aggregate and ErrInvalid", next, err)
	}
	maxedSnapshot := pending.Snapshot()
	maxedSnapshot.Version = ^uint64(0)
	maxed, err := RestoreReevaluation(maxedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := maxed.Cancel(now); !errors.Is(err, foundation.ErrConflict) || next != (Reevaluation{}) {
		t.Fatalf("Cancel at max version=(%+v, %v), want zero aggregate and ErrConflict", next, err)
	}
}

// Why: Cancellation must roll back on callback, save, cancellation, commit, and panic failures.
// Risk: A partially cancelled schedule could run despite a returned error or lose its audit change.
// Contract: core.tx / tx-atomic-failure
func TestReevaluationTransactionFailuresRollback(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(time.Minute)
	now := created.Add(2 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	reevaluation, _ := NewReevaluation(id, owner, target, runAt, deadline, created)
	for _, failure := range []string{"callback", "direct callback", "save", "commit", "cancel after save", "panic after save"} {
		t.Run(failure, func(t *testing.T) {
			transactions := newMemoryTransactions()
			transactions.seed(reevaluation)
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
						next, err := current.Cancel(now)
						if err != nil {
							return err
						}
						snapshot := next.Snapshot()
						change := Change{Reevaluation: id, Owner: owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt}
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
				service, _ := NewService(&fakeClock{now: now}, transactions)
				result, err := service.Cancel(context.Background(), reevaluationPrincipal(t, owner), id, 1)
				if err == nil || result != (ReevaluationSnapshot{}) {
					t.Fatalf("Cancel()=(%+v, %v), want zero result and injected error", result, err)
				}
			}
			loaded, err := transactions.load(owner, id)
			if err != nil || loaded.Snapshot() != reevaluation.Snapshot() || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed transaction changed committed state: snapshot=%+v changes=%+v err=%v", loaded.Snapshot(), transactions.changeLog(), err)
			}
		})
	}
}

// Why: Cancel must return no candidate snapshot and preserve repository state for every transaction failure phase.
// Risk: A non-committed cancellation could hide scheduled work or mislead the caller about the user's stop.
// Contract: core.tx / tx-atomic-failure
func TestReevaluationServiceTransactionFailuresReturnZeroAndRollback(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(time.Minute)
	now := created.Add(2 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	reevaluation, _ := NewReevaluation(id, owner, target, runAt, deadline, created)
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
			transactions.seed(reevaluation)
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
			service, _ := NewService(&fakeClock{now: now}, transactions)
			if testCase.name == "panic in callback" {
				panicked := false
				func() {
					defer func() { panicked = recover() != nil }()
					_, _ = service.Cancel(ctx, reevaluationPrincipal(t, owner), id, 1)
				}()
				if !panicked {
					t.Fatal("Service.Cancel swallowed a callback panic")
				}
			} else if result, err := service.Cancel(ctx, reevaluationPrincipal(t, owner), id, 1); !errors.Is(err, testCase.want) || result != (ReevaluationSnapshot{}) {
				t.Fatalf("Cancel()=(%+v, %v), want zero result and error %v", result, err, testCase.want)
			}
			after, err := transactions.load(owner, id)
			if err != nil || after.Snapshot() != before.Snapshot() || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed Service.Cancel changed committed state: before=%+v after=%+v changes=%+v err=%v", before.Snapshot(), after.Snapshot(), transactions.changeLog(), err)
			}
		})
	}
}

// Why: Invalid persisted reevaluation values must be reported as corrupt storage, not a rejected command.
// Risk: Corrupt schedule state could be treated as due work and trigger an unauthorized action.
// Contract: core.restore / snapshot-invalid / ErrCorrupt adapter boundary
func TestReevaluationRepositoryWrapsInvalidSnapshotAsCorrupt(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	target, _ := foundation.ParseID("target-synthetic-1")
	runAt := created.Add(time.Minute)
	deadline, _ := foundation.NewDeadline(runAt.Add(time.Minute))
	reevaluation, _ := NewReevaluation(id, owner, target, runAt, deadline, created)
	transactions := newMemoryTransactions()
	transactions.seed(reevaluation)
	corrupt := reevaluation.Snapshot()
	corrupt.State = ReevaluationState(99)
	transactions.reevaluations[id.String()] = corrupt
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, id); !errors.Is(err, foundation.ErrCorrupt) {
			return errors.New("Load of invalid persisted state did not wrap ErrCorrupt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if transactions.reevaluations[id.String()] != corrupt || len(transactions.changeLog()) != 0 {
		t.Fatalf("corrupt snapshot or change log changed: snapshot=%+v changes=%+v", transactions.reevaluations[id.String()], transactions.changeLog())
	}
}

// Why: Owner scoping and compare-and-swap must prevent unauthorized and lost reevaluation updates.
// Risk: Cross-owner cancellation or concurrent stale writes could suppress the wrong scheduled work.
// Contract: ARCH-002 / core.tx / tx-owner-cas
func TestReevaluationRepositoryOwnerAndCAS(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(time.Minute)
	now := created.Add(2 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	otherID, _ := ParseReevaluationID("reevaluation-synthetic-2")
	reevaluation, _ := NewReevaluation(id, owner, target, runAt, deadline, created)
	otherReevaluation, _ := NewReevaluation(otherID, otherOwner, target, runAt, deadline, created)
	transactions := newMemoryTransactions()
	transactions.seed(reevaluation)
	transactions.seed(otherReevaluation)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, otherOwner, otherID); !errors.Is(err, foundation.ErrNotFound) {
			return errors.New("cross-owner Load did not return ErrNotFound")
		}
		next, err := otherReevaluation.Cancel(now)
		if err != nil {
			return err
		}
		snapshot := next.Snapshot()
		change := Change{Reevaluation: otherID, Owner: otherOwner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrForbidden) {
			return errors.New("cross-owner Save did not return ErrForbidden")
		}
		next, err = reevaluation.Cancel(now)
		if err != nil {
			return err
		}
		snapshot = next.Snapshot()
		change = Change{Reevaluation: id, Owner: owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt}
		if err := repository.Save(ctx, next, 0, []Change{change}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("stale expected version did not return ErrConflict")
		}
		if err := repository.Save(ctx, reevaluation, 0, []Change{{Reevaluation: id, Owner: owner, Version: 1, State: ReevaluationPending, At: created}}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("insert with an existing ID did not return ErrConflict")
		}
		change.Reevaluation = ReevaluationID{}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("zero Change reevaluation ID did not return ErrInvalid")
		}
		if err := transactions.Within(ctx, owner, func(context.Context, Repository) error { return nil }); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("nested Within did not return ErrInvalid")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := transactions.load(owner, id); loaded.Snapshot() != reevaluation.Snapshot() || len(transactions.changeLog()) != 0 {
		t.Fatalf("rejected writes changed state: %+v changes=%+v", loaded.Snapshot(), transactions.changeLog())
	}

	parallelTransactions := newMemoryTransactions()
	parallelTransactions.seed(reevaluation)
	service, _ := NewService(&fakeClock{now: now}, parallelTransactions)
	actor := reevaluationPrincipal(t, owner)
	expectedWinner, err := reevaluation.Cancel(now)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := expectedWinner.Snapshot()
	winnerChange := Change{Reevaluation: id, Owner: owner, Version: winnerSnapshot.Version, State: winnerSnapshot.State, At: winnerSnapshot.UpdatedAt}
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
			_, err := service.Cancel(context.Background(), actor, id, 1)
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
			t.Fatalf("concurrent Cancel error=%v, want success or ErrConflict", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent results success=%d conflict=%d, want one commit and one conflict", succeeded, conflicted)
	}
	loaded, err := parallelTransactions.load(owner, id)
	if err != nil || !reflect.DeepEqual(loaded.Snapshot(), winnerSnapshot) {
		t.Fatalf("concurrent Cancel stored snapshot=%+v err=%v, want winner %+v", loaded.Snapshot(), err, winnerSnapshot)
	}
	if changes := parallelTransactions.changeLog(); !reflect.DeepEqual(changes, []Change{winnerChange}) {
		t.Fatalf("concurrent Cancel changes=%+v, want winner change %+v", changes, winnerChange)
	}
}

// Why: A positive stale version must not overwrite a committed reevaluation or append another change.
// Risk: A stale write could restore scheduled work or duplicate its audit record.
// Contract: core.tx / tx-owner-cas / sequential direct Save of positive stale expected after successful Save
func TestReevaluationSerializedTransactionCAS(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(time.Minute)
	now := created.Add(2 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	initial, err := NewReevaluation(id, owner, target, runAt, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Snapshot().Version != 1 {
		t.Fatalf("seed version=%d, want 1", initial.Snapshot().Version)
	}
	next, err := initial.Cancel(now)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := next.Snapshot()
	if winnerSnapshot.Version != 2 {
		t.Fatalf("next version=%d, want 2", winnerSnapshot.Version)
	}
	change := Change{Reevaluation: id, Owner: owner, Version: winnerSnapshot.Version, State: winnerSnapshot.State, At: winnerSnapshot.UpdatedAt}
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
	var reloaded ReevaluationSnapshot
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

// Why: Opaque IDs and owner references must be rejected at constructors, services, transactions, and ports.
// Risk: A zero reference can create ambiguous ownership or let a caller bypass service-only validation.
// Contract: core.id.opaque / opaque-ReevaluationID / zero_boundaries / repository_scope
func TestReevaluationRejectsZeroRuntimeReferences(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	valid, _ := NewReevaluation(id, owner, target, runAt, deadline, created)
	for _, testCase := range []struct {
		name   string
		id     ReevaluationID
		owner  foundation.PersonID
		target foundation.ID
	}{
		{name: "zero ID", id: ReevaluationID{}, owner: owner, target: target},
		{name: "zero owner", id: id, owner: foundation.PersonID{}, target: target},
		{name: "zero target", id: id, owner: owner, target: foundation.ID{}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got, err := NewReevaluation(testCase.id, testCase.owner, testCase.target, runAt, deadline, created); !errors.Is(err, foundation.ErrInvalid) || got != (Reevaluation{}) {
				t.Fatalf("NewReevaluation()=(%+v, %v), want zero aggregate and ErrInvalid", got, err)
			}
			snapshot := valid.Snapshot()
			snapshot.ID, snapshot.Owner, snapshot.Target = testCase.id, testCase.owner, testCase.target
			if got, err := RestoreReevaluation(snapshot); !errors.Is(err, foundation.ErrInvalid) || got != (Reevaluation{}) {
				t.Fatalf("RestoreReevaluation()=(%+v, %v), want zero aggregate and ErrInvalid", got, err)
			}
		})
	}
	if parsed, err := ParseReevaluationID("invalid/id"); !errors.Is(err, foundation.ErrInvalid) || !parsed.IsZero() {
		t.Fatalf("ParseReevaluationID invalid=(%q, %v), want zero and ErrInvalid", parsed.String(), err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(valid)
	now := created.Add(2 * time.Minute)
	clock := &fakeClock{now: now}
	service, _ := NewService(clock, transactions)
	actor := reevaluationPrincipal(t, owner)
	subject, _ := foundation.ParseID("principal-synthetic-1")
	agentActor, _ := foundation.NewPrincipal(foundation.Agent, subject, owner)
	workloadActor, _ := foundation.NewPrincipal(foundation.Workload, subject, owner)
	providerActor, _ := foundation.NewPrincipal(foundation.Provider, subject, owner)
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	otherHuman := reevaluationPrincipal(t, otherOwner)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	before, _ := transactions.load(owner, id)
	beforeChanges := transactions.changeLog()
	withinBefore, loadBefore, saveBefore := transactions.withinCalls, transactions.loadCalls, transactions.saveCalls
	for _, testCase := range []struct {
		name  string
		ctx   context.Context
		actor foundation.Principal
		id    ReevaluationID
		want  error
	}{
		{name: "zero actor", ctx: context.Background(), actor: foundation.Principal{}, id: id, want: foundation.ErrForbidden},
		{name: "zero actor and ID", ctx: context.Background(), actor: foundation.Principal{}, id: ReevaluationID{}, want: foundation.ErrForbidden},
		{name: "Agent", ctx: context.Background(), actor: agentActor, id: id, want: foundation.ErrForbidden},
		{name: "Agent precedes zero ID", ctx: context.Background(), actor: agentActor, id: ReevaluationID{}, want: foundation.ErrForbidden},
		{name: "Workload", ctx: context.Background(), actor: workloadActor, id: id, want: foundation.ErrForbidden},
		{name: "Workload precedes zero ID", ctx: context.Background(), actor: workloadActor, id: ReevaluationID{}, want: foundation.ErrForbidden},
		{name: "Provider", ctx: context.Background(), actor: providerActor, id: id, want: foundation.ErrForbidden},
		{name: "Provider precedes zero ID", ctx: context.Background(), actor: providerActor, id: ReevaluationID{}, want: foundation.ErrForbidden},
		{name: "Human other owner", ctx: context.Background(), actor: otherHuman, id: id, want: foundation.ErrNotFound},
		{name: "zero ID", ctx: context.Background(), actor: actor, id: ReevaluationID{}, want: foundation.ErrInvalid},
		{name: "cancelled context precedes actor", ctx: cancelled, actor: foundation.Principal{}, id: ReevaluationID{}, want: context.Canceled},
	} {
		if got, err := service.Cancel(testCase.ctx, testCase.actor, testCase.id, 1); !errors.Is(err, testCase.want) || got != (ReevaluationSnapshot{}) {
			t.Fatalf("Cancel(%s)=(%+v, %v), want zero result and %v", testCase.name, got, err, testCase.want)
		}
	}
	if clock.calls.Load() != 0 {
		t.Fatalf("invalid service references read the clock %d times", clock.calls.Load())
	}
	callbackCalls := 0
	if err := transactions.Within(context.Background(), foundation.PersonID{}, func(context.Context, Repository) error { callbackCalls++; return nil }); !errors.Is(err, foundation.ErrInvalid) || callbackCalls != 0 {
		t.Fatalf("Within(zero owner)=(%v, calls %d), want ErrInvalid before callback", err, callbackCalls)
	}
	cancelledBefore, cancelBefore := context.WithCancel(context.Background())
	cancelBefore()
	if err := transactions.Within(cancelledBefore, owner, func(context.Context, Repository) error { callbackCalls++; return nil }); !errors.Is(err, context.Canceled) || callbackCalls != 0 {
		t.Fatalf("Within(cancelled context)=%v callbacks=%d, want context.Canceled before callback", err, callbackCalls)
	}
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, foundation.PersonID{}, id); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero owner) did not return ErrInvalid")
		}
		if _, err := repository.Load(ctx, owner, ReevaluationID{}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero ID) did not return ErrInvalid")
		}
		if err := repository.Save(ctx, Reevaluation{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		next, err := valid.Cancel(now)
		if err != nil {
			return err
		}
		snapshot := next.Snapshot()
		for _, edit := range []func(*ReevaluationSnapshot){
			func(value *ReevaluationSnapshot) { value.ID = ReevaluationID{} },
			func(value *ReevaluationSnapshot) { value.Owner = foundation.PersonID{} },
			func(value *ReevaluationSnapshot) { value.Target = foundation.ID{} },
		} {
			forgedSnapshot := snapshot
			edit(&forgedSnapshot)
			forged := Reevaluation{snapshot: forgedSnapshot}
			change := Change{Reevaluation: forgedSnapshot.ID, Owner: forgedSnapshot.Owner, Version: forgedSnapshot.Version, State: forgedSnapshot.State, At: forgedSnapshot.UpdatedAt}
			if err := repository.Save(ctx, forged, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero snapshot reference did not return ErrInvalid")
			}
		}
		for _, change := range []Change{
			{Owner: owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt},
			{Reevaluation: id, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt},
			{Reevaluation: id, Owner: owner, Version: snapshot.Version + 1, State: snapshot.State, At: snapshot.UpdatedAt},
		} {
			if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero/mismatched Change reference did not return ErrInvalid")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := transactions.load(owner, id)
	if err != nil || loaded.Snapshot() != before.Snapshot() || len(transactions.changeLog()) != len(beforeChanges) || transactions.loadCalls != loadBefore+1 || transactions.saveCalls != saveBefore || transactions.withinCalls != withinBefore+2 || clock.calls.Load() != 0 {
		t.Fatalf("zero references changed state or performed I/O: loaded=%+v changes=%+v load=%d save=%d clock=%d err=%v", loaded.Snapshot(), transactions.changeLog(), transactions.loadCalls, transactions.saveCalls, clock.calls.Load(), err)
	}
}

func reevaluationPrincipal(t *testing.T, owner foundation.PersonID) foundation.Principal {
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
