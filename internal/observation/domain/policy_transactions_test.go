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

// Why: A no-op stop must preserve its revision, and invalid time/version changes must not fabricate history.
// Risk: Repeated updates or a regressing clock can corrupt authorization history.
// Contract: core.version / no-op-version-clock
func TestPolicyNoOpVersionAndClockBoundaries(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	now := created.Add(time.Minute)
	policy, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	stopped, err := policy.Stop(now)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(stopped)
	clock := &fakeClock{now: now}
	service, _ := NewService(clock, transactions)
	result, err := service.Stop(context.Background(), mustPrincipal(t, owner), id, 2)
	if err != nil || result.Version != 2 || !result.Stopped || clock.calls.Load() != 1 || transactions.saveCalls != 0 || len(transactions.changeLog()) != 0 {
		t.Fatalf("no-op Stop = (%+v, %v), clock=%d saves=%d changes=%+v", result, err, clock.calls.Load(), transactions.saveCalls, transactions.changeLog())
	}
	if _, err := service.Stop(context.Background(), mustPrincipal(t, owner), id, 1); !errors.Is(err, foundation.ErrConflict) || clock.calls.Load() != 1 {
		t.Fatalf("stale Stop error=%v clock calls=%d, want ErrConflict before clock", err, clock.calls.Load())
	}
	if next, err := stopped.Stop(created); !errors.Is(err, foundation.ErrInvalid) || !isZeroPolicy(next) {
		t.Fatalf("Stop with regressing time = (%+v, %v), want zero aggregate and ErrInvalid", next, err)
	}
	maxedSnapshot := policy.Snapshot()
	maxedSnapshot.Version = ^uint64(0)
	maxed, err := RestoreObservationPolicy(maxedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := maxed.Stop(now); !errors.Is(err, foundation.ErrConflict) || !isZeroPolicy(next) {
		t.Fatalf("Stop at max version = (%+v, %v), want zero aggregate and ErrConflict", next, err)
	}
}

// Why: Failed transaction stages must leave the persisted policy and audit changes unchanged.
// Risk: A partial stop could be visible without an atomic matching change record.
// Contract: core.tx / tx-atomic-failure
func TestPolicyTransactionFailuresRollback(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	now := created.Add(time.Minute)
	policy, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	for _, failure := range []string{"callback", "direct callback", "save", "commit", "cancel after save", "panic after save"} {
		t.Run(failure, func(t *testing.T) {
			transactions := newMemoryTransactions()
			transactions.seed(policy)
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
						next, err := current.Stop(now)
						if err != nil {
							return err
						}
						snapshot := next.Snapshot()
						change := Change{Policy: id, Owner: owner, Version: snapshot.Version, Stopped: snapshot.Stopped, At: snapshot.UpdatedAt}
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
				result, err := service.Stop(context.Background(), mustPrincipal(t, owner), id, 1)
				if err == nil || !isZeroPolicySnapshot(result) {
					t.Fatalf("Stop() = (%+v, %v), want zero result and injected error", result, err)
				}
			}
			loaded, err := transactions.load(owner, id)
			if err != nil || loaded.Stopped || loaded.Version != 1 || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed transaction changed committed state: snapshot=%+v changes=%+v err=%v", loaded, transactions.changeLog(), err)
			}
		})
	}
}

// Why: Service outputs must stay zero and persisted policy plus changes must roll back at every failure phase.
// Risk: A caller could enforce a stop that was never committed or miss a failure after Save.
// Contract: core.tx / tx-atomic-failure
func TestPolicyServiceTransactionFailuresReturnZeroAndRollback(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	now := created.Add(time.Minute)
	policy, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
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
			transactions.seed(policy)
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
					_, _ = service.Stop(ctx, mustPrincipal(t, owner), id, 1)
				}()
				if !panicked {
					t.Fatal("Service.Stop swallowed a callback panic")
				}
			} else if result, err := service.Stop(ctx, mustPrincipal(t, owner), id, 1); !errors.Is(err, testCase.want) || !isZeroPolicySnapshot(result) {
				t.Fatalf("Stop()=(%+v, %v), want zero result and error %v", result, err, testCase.want)
			}
			after, err := transactions.load(owner, id)
			if err != nil || !reflect.DeepEqual(before, after) || len(transactions.changeLog()) != 0 {
				t.Fatalf("failed Service.Stop changed committed state: before=%+v after=%+v changes=%+v err=%v", before, after, transactions.changeLog(), err)
			}
		})
	}
}

// Why: Invalid persisted policy values must be reported as corrupt storage rather than a normal domain rejection.
// Risk: Corrupt retention or collection limits could be mistaken for a valid authorization decision.
// Contract: core.restore / snapshot-invalid / ErrCorrupt adapter boundary
func TestPolicyRepositoryWrapsInvalidSnapshotAsCorrupt(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	policy, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	transactions := newMemoryTransactions()
	transactions.seed(policy)
	corrupt := policy.Snapshot()
	corrupt.MaxRetention = -1
	transactions.policies[id.String()] = clonePolicySnapshot(corrupt)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, id); !errors.Is(err, foundation.ErrCorrupt) {
			return errors.New("Load of invalid persisted state did not wrap ErrCorrupt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(transactions.policies[id.String()], corrupt) || len(transactions.changeLog()) != 0 {
		t.Fatalf("corrupt snapshot or change log changed: snapshot=%+v changes=%+v", transactions.policies[id.String()], transactions.changeLog())
	}
}

// Why: Policy repository writes must enforce owner scope and compare-and-swap even for concurrent callers.
// Risk: A lost update or cross-owner Save could widen collection access outside the intended account.
// Contract: ARCH-002 / core.tx / tx-owner-cas
func TestPolicyRepositoryOwnerAndCAS(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	now := created.Add(time.Minute)
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	otherPolicyID, _ := ParsePolicyID("policy-synthetic-2")
	policy, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	otherPolicy, _ := NewObservationPolicy(otherPolicyID, otherOwner, agent, []CollectionKind{foreground}, time.Hour, created)
	transactions := newMemoryTransactions()
	transactions.seed(policy)
	transactions.seed(otherPolicy)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, otherOwner, otherPolicyID); !errors.Is(err, foundation.ErrNotFound) {
			return errors.New("cross-owner Load did not return ErrNotFound")
		}
		next, err := otherPolicy.Stop(now)
		if err != nil {
			return err
		}
		snapshot := next.Snapshot()
		change := Change{Policy: otherPolicyID, Owner: otherOwner, Version: snapshot.Version, Stopped: snapshot.Stopped, At: snapshot.UpdatedAt}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrForbidden) {
			return errors.New("cross-owner Save did not return ErrForbidden")
		}
		next, err = policy.Stop(now)
		if err != nil {
			return err
		}
		snapshot = next.Snapshot()
		change = Change{Policy: id, Owner: owner, Version: snapshot.Version, Stopped: snapshot.Stopped, At: snapshot.UpdatedAt}
		if err := repository.Save(ctx, next, 0, []Change{change}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("stale expected version did not return ErrConflict")
		}
		if err := repository.Save(ctx, policy, 0, []Change{{Policy: id, Owner: owner, Version: 1, At: created}}); !errors.Is(err, foundation.ErrConflict) {
			return errors.New("insert with an existing ID did not return ErrConflict")
		}
		change.Policy = PolicyID{}
		if err := repository.Save(ctx, next, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("zero Change policy ID did not return ErrInvalid")
		}
		if err := transactions.Within(ctx, owner, func(context.Context, Repository) error { return nil }); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("nested Within did not return ErrInvalid")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := transactions.load(owner, id); loaded.Stopped || loaded.Version != 1 || len(transactions.changeLog()) != 0 {
		t.Fatalf("rejected CAS/owner writes changed state: %+v changes=%+v", loaded, transactions.changeLog())
	}

	parallelTransactions := newMemoryTransactions()
	parallelTransactions.seed(policy)
	service, _ := NewService(&fakeClock{now: now}, parallelTransactions)
	actor := mustPrincipal(t, owner)
	expectedWinner, err := policy.Stop(now)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := expectedWinner.Snapshot()
	winnerChange := Change{Policy: id, Owner: owner, Version: winnerSnapshot.Version, Stopped: winnerSnapshot.Stopped, At: winnerSnapshot.UpdatedAt}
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
			_, err := service.Stop(context.Background(), actor, id, 1)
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
			t.Fatalf("concurrent Stop error=%v, want success or ErrConflict", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent results success=%d conflict=%d, want one commit and one conflict", succeeded, conflicted)
	}
	loaded, err := parallelTransactions.load(owner, id)
	if err != nil || !reflect.DeepEqual(loaded, winnerSnapshot) {
		t.Fatalf("concurrent Stop stored snapshot=%+v err=%v, want winner %+v", loaded, err, winnerSnapshot)
	}
	if changes := parallelTransactions.changeLog(); !reflect.DeepEqual(changes, []Change{winnerChange}) {
		t.Fatalf("concurrent Stop changes=%+v, want winner change %+v", changes, winnerChange)
	}
}

// Why: A positive stale version must not overwrite a committed policy or append another change.
// Risk: A stale write could widen collection access or duplicate its audit record.
// Contract: core.tx / tx-owner-cas / sequential direct Save of positive stale expected after successful Save
func TestPolicySerializedTransactionCAS(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	now := created.Add(time.Minute)
	initial, err := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Snapshot().Version != 1 {
		t.Fatalf("seed version=%d, want 1", initial.Snapshot().Version)
	}
	next, err := initial.Stop(now)
	if err != nil {
		t.Fatal(err)
	}
	winnerSnapshot := next.Snapshot()
	if winnerSnapshot.Version != 2 {
		t.Fatalf("next version=%d, want 2", winnerSnapshot.Version)
	}
	change := Change{Policy: id, Owner: owner, Version: winnerSnapshot.Version, Stopped: winnerSnapshot.Stopped, At: winnerSnapshot.UpdatedAt}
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
	var reloaded PolicySnapshot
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

func mustPrincipal(t *testing.T, owner foundation.PersonID) foundation.Principal {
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

func isZeroPolicy(policy ObservationPolicy) bool {
	snapshot := policy.Snapshot()
	return snapshot.ID.IsZero() && snapshot.Owner.IsZero() && snapshot.Agent.IsZero() && snapshot.Version == 0
}
