package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Each opaque identity reference must be rejected at construction, transaction, and repository boundaries.
// Risk: A zero or malformed owner/agent could create ambiguous ownership or bypass service guards.
// Contract: core.id.opaque / opaque-AgentID / opaque-PersonID / zero_boundaries / repository_scope
func TestRegistrationZeroReferencesFailBeforePersistence(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	if got, err := NewAgentRegistration(foundation.AgentID{}, owner, created); !errors.Is(err, foundation.ErrInvalid) || got != (AgentRegistration{}) {
		t.Fatalf("NewAgentRegistration(zero agent)=(%+v, %v), want zero and ErrInvalid", got, err)
	}
	if got, err := NewAgentRegistration(agent, foundation.PersonID{}, created); !errors.Is(err, foundation.ErrInvalid) || got != (AgentRegistration{}) {
		t.Fatalf("NewAgentRegistration(zero owner)=(%+v, %v), want zero and ErrInvalid", got, err)
	}
	registration, _ := NewAgentRegistration(agent, owner, created)
	transactions := newMemoryTransactions()
	transactions.seed(registration)
	before := transactions.loadSnapshotCopy()
	beforeChanges := transactions.changeLog()
	beforeWithin, beforeLoad, beforeSave := transactions.withinCalls, transactions.loadCalls, transactions.saveCalls
	if err := transactions.Within(context.Background(), foundation.PersonID{}, func(context.Context, Repository) error { return errors.New("zero owner reached callback") }); !errors.Is(err, foundation.ErrInvalid) {
		t.Fatalf("Within(zero owner)=%v, want ErrInvalid", err)
	}
	if transactions.withinCalls != beforeWithin {
		t.Fatalf("zero-owner transaction incremented callback/transaction count: %d -> %d", beforeWithin, transactions.withinCalls)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	callbackCalls := 0
	if err := transactions.Within(cancelled, owner, func(context.Context, Repository) error { callbackCalls++; return nil }); !errors.Is(err, context.Canceled) || callbackCalls != 0 || transactions.withinCalls != beforeWithin {
		t.Fatalf("Within(cancelled context)=%v callbacks=%d within=%d, want context.Canceled before callback", err, callbackCalls, transactions.withinCalls)
	}
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, foundation.PersonID{}, agent); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero owner) did not return ErrInvalid")
		}
		if _, err := repository.Load(ctx, owner, foundation.AgentID{}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero agent ID) did not return ErrInvalid")
		}
		if err := repository.Save(ctx, AgentRegistration{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		next, err := registration.Revoke(created.Add(time.Minute))
		if err != nil {
			return err
		}
		for _, edit := range []func(*RegistrationSnapshot){
			func(snapshot *RegistrationSnapshot) { snapshot.ID = foundation.AgentID{} },
			func(snapshot *RegistrationSnapshot) { snapshot.Owner = foundation.PersonID{} },
		} {
			snapshot := next.Snapshot()
			edit(&snapshot)
			forged := AgentRegistration{snapshot: snapshot}
			change := Change{Agent: snapshot.ID, Owner: snapshot.Owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt}
			if err := repository.Save(ctx, forged, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero snapshot reference did not return ErrInvalid")
			}
		}
		snapshot := next.Snapshot()
		for _, invalid := range []Change{
			{Owner: owner, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt},
			{Agent: agent, Version: snapshot.Version, State: snapshot.State, At: snapshot.UpdatedAt},
			{Agent: agent, Owner: owner, Version: snapshot.Version + 1, State: snapshot.State, At: snapshot.UpdatedAt},
		} {
			if err := repository.Save(ctx, next, 1, []Change{invalid}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero/mismatched Change reference did not return ErrInvalid")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if after := transactions.loadSnapshotCopy(); !sameRegistrationMap(before, after) || len(transactions.changeLog()) != len(beforeChanges) {
		t.Fatalf("invalid reference calls changed committed state: before=%+v after=%+v changes=%+v", before, after, transactions.changeLog())
	}
	if transactions.loadCalls != beforeLoad || transactions.saveCalls != beforeSave {
		t.Fatalf("invalid references performed repository I/O: loads %d->%d saves %d->%d", beforeLoad, transactions.loadCalls, beforeSave, transactions.saveCalls)
	}
	valid := registration.Snapshot()
	for _, edit := range []func(*RegistrationSnapshot){
		func(snapshot *RegistrationSnapshot) { snapshot.ID = foundation.AgentID{} },
		func(snapshot *RegistrationSnapshot) { snapshot.Owner = foundation.PersonID{} },
	} {
		snapshot := valid
		edit(&snapshot)
		if got, err := RestoreAgentRegistration(snapshot); !errors.Is(err, foundation.ErrInvalid) || got != (AgentRegistration{}) {
			t.Fatalf("RestoreAgentRegistration(%+v)=(%+v, %v), want zero and ErrInvalid", snapshot, got, err)
		}
	}
}
