package domain

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Policy ID, owner, agent, and collection-kind references must fail closed at every domain boundary.
// Risk: Empty references or forged kinds can create or authorize collection outside the user's scope.
// Contract: core.id.opaque / opaque-PolicyID / opaque-CollectionKind / zero_boundaries / repository_scope
func TestPolicyZeroReferencesFailBeforePersistence(t *testing.T) {
	created, owner, agent, id, foreground, _ := policyFixture(t)
	for _, testCase := range []struct {
		name  string
		id    PolicyID
		owner foundation.PersonID
		agent foundation.AgentID
	}{
		{name: "zero policy ID", id: PolicyID{}, owner: owner, agent: agent},
		{name: "zero owner", id: id, owner: foundation.PersonID{}, agent: agent},
		{name: "zero agent", id: id, owner: owner, agent: foundation.AgentID{}},
	} {
		if got, err := NewObservationPolicy(testCase.id, testCase.owner, testCase.agent, []CollectionKind{foreground}, time.Hour, created); !errors.Is(err, foundation.ErrInvalid) || !isZeroPolicy(got) {
			t.Errorf("NewObservationPolicy(%s)=(%+v, %v), want zero and ErrInvalid", testCase.name, got, err)
		}
		valid, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
		snapshot := valid.Snapshot()
		snapshot.ID, snapshot.Owner, snapshot.Agent = testCase.id, testCase.owner, testCase.agent
		if got, err := RestoreObservationPolicy(snapshot); !errors.Is(err, foundation.ErrInvalid) || !isZeroPolicy(got) {
			t.Errorf("RestoreObservationPolicy(%s)=(%+v, %v), want zero and ErrInvalid", testCase.name, got, err)
		}
	}
	if kind, err := ParsePolicyID("invalid/id"); !errors.Is(err, foundation.ErrInvalid) || !kind.IsZero() {
		t.Fatalf("ParsePolicyID invalid=(%q, %v), want zero and ErrInvalid", kind.String(), err)
	}
	if kind, err := ParseCollectionKind("invalid/kind"); !errors.Is(err, foundation.ErrInvalid) || !kind.IsZero() {
		t.Fatalf("ParseCollectionKind invalid=(%q, %v), want zero and ErrInvalid", kind.String(), err)
	}
	if policy, err := NewObservationPolicy(id, owner, agent, []CollectionKind{CollectionKind{}}, time.Hour, created); !errors.Is(err, foundation.ErrInvalid) || !isZeroPolicy(policy) {
		t.Fatalf("NewObservationPolicy(zero kind)=(%+v, %v), want zero and ErrInvalid", policy, err)
	}

	policy, _ := NewObservationPolicy(id, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	transactions := newMemoryTransactions()
	transactions.seed(policy)
	before, _ := transactions.load(owner, id)
	beforeCalls := struct{ within, load, save int }{transactions.withinCalls, transactions.loadCalls, transactions.saveCalls}
	beforeChanges := transactions.changeLog()
	clock := &fakeClock{now: created.Add(time.Minute)}
	service, _ := NewService(clock, transactions)
	actor := mustPrincipal(t, owner)
	if got, err := service.Stop(context.Background(), actor, PolicyID{}, 1); !errors.Is(err, foundation.ErrInvalid) || !isZeroPolicySnapshot(got) || clock.calls.Load() != 0 {
		t.Fatalf("Stop(zero ID)=(%+v, %v), clock=%d, want zero result, ErrInvalid, and no clock read", got, err, clock.calls.Load())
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
			id    PolicyID
		}{
			{owner: foundation.PersonID{}, id: id},
			{owner: owner, id: PolicyID{}},
		} {
			if _, err := repository.Load(ctx, args.owner, args.id); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Load with zero owner/ID did not return ErrInvalid")
			}
		}
		if err := repository.Save(ctx, ObservationPolicy{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		next, err := policy.Stop(created.Add(time.Minute))
		if err != nil {
			return err
		}
		snapshot := next.Snapshot()
		for _, edit := range []func(*PolicySnapshot){
			func(value *PolicySnapshot) { value.ID = PolicyID{} },
			func(value *PolicySnapshot) { value.Owner = foundation.PersonID{} },
			func(value *PolicySnapshot) { value.Agent = foundation.AgentID{} },
			func(value *PolicySnapshot) { value.Kinds[0] = CollectionKind{} },
		} {
			forgedSnapshot := snapshot
			forgedSnapshot.Kinds = append([]CollectionKind(nil), snapshot.Kinds...)
			edit(&forgedSnapshot)
			forged := ObservationPolicy{snapshot: forgedSnapshot}
			change := Change{Policy: forgedSnapshot.ID, Owner: forgedSnapshot.Owner, Version: forgedSnapshot.Version, Stopped: forgedSnapshot.Stopped, At: forgedSnapshot.UpdatedAt}
			if err := repository.Save(ctx, forged, 1, []Change{change}); !errors.Is(err, foundation.ErrInvalid) {
				return errors.New("Save with zero snapshot reference did not return ErrInvalid")
			}
		}
		for _, change := range []Change{
			{Owner: owner, Version: snapshot.Version, Stopped: true, At: snapshot.UpdatedAt},
			{Policy: id, Version: snapshot.Version, Stopped: true, At: snapshot.UpdatedAt},
			{Policy: id, Owner: owner, Version: snapshot.Version + 1, Stopped: true, At: snapshot.UpdatedAt},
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
	if err != nil || !samePolicySnapshot(before, after) || len(transactions.changeLog()) != len(beforeChanges) {
		t.Fatalf("zero references changed policy: before=%+v after=%+v changes=%+v err=%v", before, after, transactions.changeLog(), err)
	}
	if transactions.withinCalls != beforeCalls.within+1 || transactions.loadCalls != beforeCalls.load || transactions.saveCalls != beforeCalls.save || clock.calls.Load() != 0 {
		t.Fatalf("zero references caused work: within=%d load=%d save=%d clock=%d", transactions.withinCalls, transactions.loadCalls, transactions.saveCalls, clock.calls.Load())
	}
}

func samePolicySnapshot(left, right PolicySnapshot) bool {
	return left.ID == right.ID && left.Owner == right.Owner && left.Agent == right.Agent && slices.Equal(left.Kinds, right.Kinds) && left.MaxRetention == right.MaxRetention && left.Stopped == right.Stopped && left.Version == right.Version && left.CreatedAt.Equal(right.CreatedAt) && left.UpdatedAt.Equal(right.UpdatedAt)
}
