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

// Why: A no-op stop must not create a new revision, while stale writes and clock regression fail.
// Risk: Duplicate changes can trigger repeated work, and a regressing clock can reorder history.
// Contract: core.version / no-op-version-clock
func TestRegistrationNoOpVersionAndClockBoundaries(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	pending, _ := NewAgentRegistration(agent, owner, created)
	revoked, _ := pending.Revoke(created.Add(time.Minute))
	transactions := newMemoryTransactions()
	transactions.seed(revoked)
	clock := &fakeClock{now: created.Add(time.Minute)}
	service, _ := NewService(clock, transactions)
	result, err := service.Stop(context.Background(), actor, agent, 2)
	if err != nil || result != revoked.Snapshot() || clock.calls.Load() != 1 || transactions.saveCalls != 0 || len(transactions.changeLog()) != 0 {
		t.Fatalf("idempotent Stop = (%+v, %v), clock calls=%d saves=%d changes=%+v", result, err, clock.calls.Load(), transactions.saveCalls, transactions.changeLog())
	}
	if _, err := service.Stop(context.Background(), actor, agent, 1); !errors.Is(err, foundation.ErrConflict) || clock.calls.Load() != 1 {
		t.Fatalf("stale Stop error=%v clock calls=%d, want ErrConflict before clock", err, clock.calls.Load())
	}
	if got, err := revoked.Revoke(created); !errors.Is(err, foundation.ErrInvalid) || got != (AgentRegistration{}) {
		t.Fatalf("Revoke with regressing time = (%+v, %v), want zero aggregate and ErrInvalid", got, err)
	}

	maxedSnapshot := pending.Snapshot()
	maxedSnapshot.Version = ^uint64(0)
	maxed, err := RestoreAgentRegistration(maxedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := maxed.Revoke(created.Add(time.Minute)); !errors.Is(err, foundation.ErrConflict) || got != (AgentRegistration{}) {
		t.Fatalf("Revoke at max version = (%+v, %v), want zero aggregate and ErrConflict", got, err)
	}
}

// Why: Transaction callback, save, cancellation, commit, and panic failures must roll back both state and changes.
// Risk: Partial persistence could report a stop without matching history or expose an uncommitted result.
// Contract: core.tx / tx-atomic-failure
func TestRegistrationTransactionFailuresRollback(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	registration, _ := NewAgentRegistration(agent, owner, created)
	for _, failure := range []string{"callback", "direct callback", "save", "commit", "cancel after save", "panic after save"} {
		t.Run(failure, func(t *testing.T) {
			transactions := newMemoryTransactions()
			transactions.seed(registration)
			before := transactions.loadSnapshotCopy()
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
						current, err := repository.Load(txctx, owner, agent)
						if err != nil {
							return err
						}
						next, err := current.Revoke(now)
						if err != nil {
							return err
						}
						change := Change{Agent: agent, Owner: owner, Version: next.Snapshot().Version, State: RegistrationRevoked, At: now}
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
				result, err := service.Stop(context.Background(), actor, agent, 1)
				if err == nil || result != (RegistrationSnapshot{}) {
					t.Fatalf("Stop() = (%+v, %v), want zero result and injected error", result, err)
				}
			}
			if after := transactions.loadSnapshotCopy(); !sameRegistrationMap(before, after) || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed transaction changed committed state: before=%+v after=%+v changes=%+v", before, after, transactions.changeLog())
			}
		})
	}
}

// Why: Service outputs must remain zero and persistence must roll back for every transaction failure phase.
// Risk: Returning an uncommitted result can make callers act on state that does not exist.
// Contract: core.tx / tx-atomic-failure
func TestRegistrationServiceTransactionFailuresReturnZeroAndRollback(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	registration, _ := NewAgentRegistration(agent, owner, created)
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
			transactions.seed(registration)
			before := transactions.loadSnapshotCopy()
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
					_, _ = service.Stop(ctx, actor, agent, 1)
				}()
				if !panicked {
					t.Fatal("Service.Stop swallowed a callback panic")
				}
			} else if result, err := service.Stop(ctx, actor, agent, 1); !errors.Is(err, testCase.want) || result != (RegistrationSnapshot{}) {
				t.Fatalf("Stop()=(%+v, %v), want zero result and error %v", result, err, testCase.want)
			}
			if after := transactions.loadSnapshotCopy(); !sameRegistrationMap(before, after) || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed Service.Stop changed committed state: before=%+v after=%+v changes=%+v", before, after, transactions.changeLog())
			}
		})
	}
}

// Why: Invalid persisted registration values must be distinguished from invalid domain commands.
// Risk: Treating corrupt storage as user input can hide damaged state or produce unsafe authorization decisions.
// Contract: core.restore / snapshot-invalid / ErrCorrupt adapter boundary
func TestRegistrationRepositoryWrapsInvalidSnapshotAsCorrupt(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	registration, _ := NewAgentRegistration(agent, owner, created)
	transactions := newMemoryTransactions()
	transactions.seed(registration)
	corrupt := registration.Snapshot()
	corrupt.State = RegistrationState(99)
	transactions.registrations[agent.String()] = corrupt
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, agent); !errors.Is(err, foundation.ErrCorrupt) {
			return errors.New("Load of invalid persisted state did not wrap ErrCorrupt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if transactions.registrations[agent.String()] != corrupt || len(transactions.changeLog()) != 0 {
		t.Fatalf("corrupt snapshot or change log changed: snapshot=%+v changes=%+v", transactions.registrations[agent.String()], transactions.changeLog())
	}
}

// Why: Owner scope and compare-and-swap must protect direct repository callers and concurrent stops.
// Risk: Cross-owner access or a lost update could overwrite a newer registration revision.
// Contract: ARCH-002 / core.tx / tx-owner-cas
func TestRegistrationPortsEnforceOwnerAndCAS(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	otherRegistration, _ := NewAgentRegistration(agent, otherOwner, created)
	registration, _ := NewAgentRegistration(agent, owner, created)
	transactions := newMemoryTransactions()
	transactions.seed(registration)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, otherOwner, agent); !errors.Is(err, foundation.ErrNotFound) {
			return errors.New("cross-owner Load did not hide record with ErrNotFound")
		}
		next, err := otherRegistration.Revoke(now)
		if err != nil {
			return err
		}
		change := Change{Agent: agent, Owner: otherOwner, Version: 2, State: RegistrationRevoked, At: now}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrForbidden) {
			return errors.New("cross-owner Save did not return ErrForbidden")
		}
		next, err = registration.Revoke(now)
		if err != nil {
			return err
		}
		validChange := Change{Agent: agent, Owner: owner, Version: 2, State: RegistrationRevoked, At: now}
		if err := repository.Save(ctx, next, 0, []Change{validChange}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("stale expected version did not return ErrConflict")
		}
		if err := repository.Save(ctx, registration, 0, []Change{{Agent: agent, Owner: owner, Version: 1, State: RegistrationPending, At: created}}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("insert with an existing ID did not return ErrConflict")
		}
		invalidChange := validChange
		invalidChange.Agent = foundation.AgentID{}
		if err := repository.Save(ctx, next, 1, []Change{invalidChange}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("zero Change ID did not return ErrInvalid")
		}
		if err := transactions.Within(ctx, owner, func(context.Context, Repository) error { return nil }); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("nested Within did not return ErrInvalid")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := transactions.load(owner, agent); loaded.State != RegistrationPending || len(transactions.changeLog()) != 0 {
		t.Fatalf("rejected repository operations changed state: %+v changes=%+v", loaded, transactions.changeLog())
	}

	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	parallelTransactions := newMemoryTransactions()
	parallelTransactions.seed(registration)
	service, _ := NewService(&fakeClock{now: now}, parallelTransactions)
	expectedWinner, err := registration.Revoke(now)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := expectedWinner.Snapshot()
	winnerChange := Change{Agent: agent, Owner: owner, Version: winnerSnapshot.Version, State: winnerSnapshot.State, At: winnerSnapshot.UpdatedAt}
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
			_, err := service.Stop(context.Background(), actor, agent, 1)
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
			t.Fatalf("concurrent Stop error = %v, want success or ErrConflict", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent results success=%d conflict=%d, want one commit and one conflict", succeeded, conflicted)
	}
	loaded, err := parallelTransactions.load(owner, agent)
	if err != nil || !reflect.DeepEqual(loaded, winnerSnapshot) {
		t.Fatalf("concurrent Stop stored snapshot=%+v err=%v, want winner %+v", loaded, err, winnerSnapshot)
	}
	if changes := parallelTransactions.changeLog(); !reflect.DeepEqual(changes, []Change{winnerChange}) {
		t.Fatalf("concurrent Stop changes=%+v, want winner change %+v", changes, winnerChange)
	}
}

// Why: A positive stale version must not overwrite a committed registration or append another change.
// Risk: A stale write could lose a newer registration update or duplicate its audit record.
// Contract: core.tx / tx-owner-cas / sequential direct Save of positive stale expected after successful Save
func TestRegistrationSerializedTransactionCAS(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	initial, err := NewAgentRegistration(agent, owner, created)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Snapshot().Version != 1 {
		t.Fatalf("seed version=%d, want 1", initial.Snapshot().Version)
	}
	next, err := initial.Revoke(now)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := next.Snapshot()
	if winnerSnapshot.Version != 2 {
		t.Fatalf("next version=%d, want 2", winnerSnapshot.Version)
	}
	change := Change{Agent: agent, Owner: owner, Version: winnerSnapshot.Version, State: winnerSnapshot.State, At: winnerSnapshot.UpdatedAt}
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
	var reloaded RegistrationSnapshot
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		loaded, err := repository.Load(ctx, owner, agent)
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
