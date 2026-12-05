package domain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: A policy must not broaden or change collection kinds through aliased slices.
// Risk: Callers could silently expand persisted collection permission after validation.
// Contract: core.immutability / policy-slice-isolation
func TestObservationPolicyNormalizesAndCopiesKinds(t *testing.T) {
	created, owner, agent, policyID, foreground, location := policyFixture(t)
	input := []CollectionKind{location, foreground, foreground}
	policy, err := NewObservationPolicy(policyID, owner, agent, input, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	input[0] = CollectionKind{}
	first := policy.Snapshot()
	if len(first.Kinds) != 2 || first.Kinds[0] != foreground || first.Kinds[1] != location {
		t.Fatalf("normalized kinds = %v, want [foreground location]", first.Kinds)
	}
	first.Kinds[0] = CollectionKind{}
	if second := policy.Snapshot(); len(second.Kinds) != 2 || second.Kinds[0] != foreground {
		t.Fatalf("mutating Snapshot changed aggregate kinds: %v", second.Kinds)
	}

	restoreInput := policy.Snapshot()
	restored, err := RestoreObservationPolicy(restoreInput)
	if err != nil {
		t.Fatal(err)
	}
	restoreInput.Kinds[0] = CollectionKind{}
	if got := restored.Snapshot().Kinds; len(got) != 2 || got[0] != foreground {
		t.Fatalf("mutating Restore input changed aggregate kinds: %v", got)
	}

	isolatedPolicy, err := NewObservationPolicy(policyID, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(isolatedPolicy)
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		loaded, err := repository.Load(ctx, owner, policyID)
		if err != nil {
			return err
		}
		loadedKinds := loaded.Snapshot().Kinds
		loadedKinds[0] = CollectionKind{}
		reloaded, err := repository.Load(ctx, owner, policyID)
		if err != nil {
			return err
		}
		if got := reloaded.Snapshot().Kinds; len(got) != 1 || got[0] != foreground {
			return errors.New("mutating a loaded snapshot changed the next repository load")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	committed, err := transactions.load(owner, policyID)
	if err != nil || len(committed.Kinds) != 1 || committed.Kinds[0] != foreground {
		t.Fatalf("loaded-value mutation changed committed repository: %+v err=%v", committed, err)
	}
}

// Why: Missing, zero, or unknown collection kinds must fail closed at the domain boundary.
// Risk: An absent or forged kind could be interpreted as permission to collect.
// Contract: core.id / core.id.opaque / opaque-CollectionKind / CollectionKind.Allows
func TestCollectionKindParseAndAllowsFailClosed(t *testing.T) {
	created, owner, agent, policyID, foreground, _ := policyFixture(t)
	for _, raw := range []string{"", " a", "a ", "日本語", "a/b", strings.Repeat("a", 129)} {
		kind, err := ParseCollectionKind(raw)
		if !errors.Is(err, foundation.ErrInvalid) || !kind.IsZero() {
			t.Errorf("ParseCollectionKind(%q) = (%q, %v), want zero and ErrInvalid", raw, kind.String(), err)
		}
	}
	parsed, err := ParseCollectionKind("foreground")
	if err != nil || parsed != foreground {
		t.Fatalf("ParseCollectionKind valid input = (%q, %v), want foreground", parsed.String(), err)
	}
	policy, err := NewObservationPolicy(policyID, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	if policy.Allows(CollectionKind{}, created) {
		t.Fatal("zero CollectionKind must never be allowed")
	}
	noRetention, err := NewObservationPolicy(policyID, owner, agent, []CollectionKind{foreground}, 0, created)
	if err != nil {
		t.Fatal(err)
	}
	if noRetention.Allows(foreground, created) {
		t.Fatal("zero retention must deny collection")
	}
	emptyKinds, err := NewObservationPolicy(policyID, owner, agent, nil, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	if emptyKinds.Allows(foreground, created) {
		t.Fatal("empty allowed-kind set must deny collection")
	}
}

// Why: Persisted policy snapshots must be canonical and internally consistent before use.
// Risk: Corrupt or ambiguous collection scope could become an effective permission.
// Contract: core.restore / snapshot-invalid
func TestRestorePolicyRejectsInvalidSnapshots(t *testing.T) {
	created, owner, agent, policyID, foreground, location := policyFixture(t)
	valid, err := NewObservationPolicy(policyID, owner, agent, []CollectionKind{foreground, location}, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	base := valid.Snapshot()
	cases := []struct {
		name string
		edit func(*PolicySnapshot)
	}{
		{name: "zero policy id", edit: func(s *PolicySnapshot) { s.ID = PolicyID{} }},
		{name: "zero owner", edit: func(s *PolicySnapshot) { s.Owner = foundation.PersonID{} }},
		{name: "zero agent", edit: func(s *PolicySnapshot) { s.Agent = foundation.AgentID{} }},
		{name: "zero kind", edit: func(s *PolicySnapshot) { s.Kinds[0] = CollectionKind{} }},
		{name: "duplicate kinds", edit: func(s *PolicySnapshot) { s.Kinds[1] = s.Kinds[0] }},
		{name: "unsorted kinds", edit: func(s *PolicySnapshot) { s.Kinds[0], s.Kinds[1] = s.Kinds[1], s.Kinds[0] }},
		{name: "negative retention", edit: func(s *PolicySnapshot) { s.MaxRetention = -1 }},
		{name: "version zero", edit: func(s *PolicySnapshot) { s.Version = 0 }},
		{name: "updated before created", edit: func(s *PolicySnapshot) { s.UpdatedAt = created.Add(-time.Nanosecond) }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			snapshot := base
			snapshot.Kinds = append([]CollectionKind(nil), base.Kinds...)
			testCase.edit(&snapshot)
			got, err := RestoreObservationPolicy(snapshot)
			if !errors.Is(err, foundation.ErrInvalid) || !got.snapshot.ID.IsZero() || !got.snapshot.Owner.IsZero() || !got.snapshot.Agent.IsZero() || len(got.snapshot.Kinds) != 0 || got.snapshot.Version != 0 {
				t.Fatalf("RestoreObservationPolicy() = (%+v, %v), want zero aggregate and ErrInvalid", got, err)
			}
		})
	}
}

// Why: Stop must enforce Human ownership and reject zero IDs before transaction work.
// Risk: A forged actor or missing identifier could mutate or disclose another owner's policy.
// Contract: core.principal / core.id.opaque / stop-actor-boundary / zero_boundaries
func TestPolicyStopRejectsInvalidActorAndID(t *testing.T) {
	created, owner, agent, policyID, foreground, _ := policyFixture(t)
	now := created.Add(time.Minute)
	subject, _ := foundation.ParseID("principal-synthetic-1")
	human, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	otherHuman, _ := foundation.NewPrincipal(foundation.Human, subject, otherOwner)
	nonHuman, _ := foundation.NewPrincipal(foundation.Agent, subject, owner)
	workload, _ := foundation.NewPrincipal(foundation.Workload, subject, owner)
	provider, _ := foundation.NewPrincipal(foundation.Provider, subject, owner)
	policy, _ := NewObservationPolicy(policyID, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	transactions := newMemoryTransactions()
	transactions.seed(policy)
	service, _ := NewService(&fakeClock{now: now}, transactions)

	cases := []struct {
		name  string
		ctx   context.Context
		actor foundation.Principal
		id    PolicyID
		want  error
	}{
		{name: "non-human", ctx: context.Background(), actor: nonHuman, id: policyID, want: foundation.ErrForbidden},
		{name: "non-human precedes zero policy id", ctx: context.Background(), actor: nonHuman, id: PolicyID{}, want: foundation.ErrForbidden},
		{name: "workload", ctx: context.Background(), actor: workload, id: policyID, want: foundation.ErrForbidden},
		{name: "workload precedes zero policy id", ctx: context.Background(), actor: workload, id: PolicyID{}, want: foundation.ErrForbidden},
		{name: "provider", ctx: context.Background(), actor: provider, id: policyID, want: foundation.ErrForbidden},
		{name: "provider precedes zero policy id", ctx: context.Background(), actor: provider, id: PolicyID{}, want: foundation.ErrForbidden},
		{name: "zero principal", ctx: context.Background(), actor: foundation.Principal{}, id: policyID, want: foundation.ErrForbidden},
		{name: "other owner", ctx: context.Background(), actor: otherHuman, id: policyID, want: foundation.ErrNotFound},
		{name: "zero policy id", ctx: context.Background(), actor: human, id: PolicyID{}, want: foundation.ErrInvalid},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := service.Stop(testCase.ctx, testCase.actor, testCase.id, 1)
			if !errors.Is(err, testCase.want) || !isZeroPolicySnapshot(got) {
				t.Fatalf("Stop() = (%+v, %v), want zero result and %v", got, err, testCase.want)
			}
		})
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := service.Stop(cancelled, nonHuman, PolicyID{}, 1); !errors.Is(err, context.Canceled) || !isZeroPolicySnapshot(got) {
		t.Fatalf("cancelled Stop() = (%+v, %v), want zero result and context.Canceled", got, err)
	}
	loaded, err := transactions.load(owner, policyID)
	if err != nil || loaded.Stopped || loaded.Version != 1 || len(transactions.changeLog()) != 0 {
		t.Fatalf("rejected Stop changed policy: snapshot=%+v changes=%+v err=%v", loaded, transactions.changeLog(), err)
	}
}

// Why: Direct policy ports must reject each zero reference without callback or committed mutation.
// Risk: Service-only guards could be bypassed by another consumer of the repository port.
// Contract: core.id.opaque / zero_boundaries / repository_scope
func TestPolicyPortsRejectZeroValues(t *testing.T) {
	created, owner, agent, policyID, foreground, _ := policyFixture(t)
	policy, _ := NewObservationPolicy(policyID, owner, agent, []CollectionKind{foreground}, time.Hour, created)
	transactions := newMemoryTransactions()
	transactions.seed(policy)
	callbackCalls := 0
	if err := transactions.Within(context.Background(), foundation.PersonID{}, func(context.Context, Repository) error {
		callbackCalls++
		return nil
	}); !errors.Is(err, foundation.ErrInvalid) || callbackCalls != 0 {
		t.Fatalf("Within(zero owner) = (%v, callback calls %d), want ErrInvalid before callback", err, callbackCalls)
	}
	if err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, PolicyID{}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero policy id) did not return ErrInvalid")
		}
		if err := repository.Save(ctx, ObservationPolicy{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func policyFixture(t *testing.T) (time.Time, foundation.PersonID, foundation.AgentID, PolicyID, CollectionKind, CollectionKind) {
	t.Helper()
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, err := foundation.ParsePersonID("person-synthetic-1")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := foundation.ParseAgentID("agent-synthetic-1")
	if err != nil {
		t.Fatal(err)
	}
	policyID, err := ParsePolicyID("policy-synthetic-1")
	if err != nil {
		t.Fatal(err)
	}
	foreground, err := ParseCollectionKind("foreground")
	if err != nil {
		t.Fatal(err)
	}
	location, err := ParseCollectionKind("location")
	if err != nil {
		t.Fatal(err)
	}
	return created, owner, agent, policyID, foreground, location
}

func isZeroPolicySnapshot(snapshot PolicySnapshot) bool {
	return snapshot.ID.IsZero() && snapshot.Owner.IsZero() && snapshot.Agent.IsZero() && len(snapshot.Kinds) == 0 && snapshot.MaxRetention == 0 && !snapshot.Stopped && snapshot.Version == 0 && snapshot.CreatedAt.IsZero() && snapshot.UpdatedAt.IsZero()
}
