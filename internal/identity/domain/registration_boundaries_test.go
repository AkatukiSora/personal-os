package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: A revoked registration must not be restored by later approval or repeated revocation.
// Risk: Learning or delayed work could override the person's irreversible stop request.
// Contract: ARCH-011 / registration-no-resume / no-op-version-clock
func TestRegistrationNoResume(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	registration, err := NewAgentRegistration(agent, owner, created)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := registration.Revoke(created.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	approved, err := revoked.Approve(created.Add(2 * time.Minute))
	if !errors.Is(err, foundation.ErrStopped) || approved != (AgentRegistration{}) {
		t.Fatalf("Approve(revoked) = (%+v, %v), want zero aggregate and ErrStopped", approved, err)
	}
	repeated, err := revoked.Revoke(created.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if repeated.Snapshot() != revoked.Snapshot() {
		t.Fatalf("repeated Revoke changed snapshot: got %+v want %+v", repeated.Snapshot(), revoked.Snapshot())
	}
}

// Why: Restore must reject corrupt identifiers, states, versions, and timestamp ordering.
// Risk: Invalid persisted state could become an authoritative identity decision.
// Contract: core.restore / snapshot-invalid
func TestRestoreRegistrationRejectsInvalidSnapshots(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	updated := created.Add(time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	valid := RegistrationSnapshot{ID: agent, Owner: owner, State: RegistrationPending, Version: 1, CreatedAt: created, UpdatedAt: created}
	cases := []struct {
		name string
		edit func(*RegistrationSnapshot)
	}{
		{name: "zero id", edit: func(s *RegistrationSnapshot) { s.ID = foundation.AgentID{} }},
		{name: "zero owner", edit: func(s *RegistrationSnapshot) { s.Owner = foundation.PersonID{} }},
		{name: "version zero", edit: func(s *RegistrationSnapshot) { s.Version = 0 }},
		{name: "unknown state", edit: func(s *RegistrationSnapshot) { s.State = 99 }},
		{name: "updated before created", edit: func(s *RegistrationSnapshot) { s.UpdatedAt = created.Add(-time.Nanosecond) }},
		{name: "non-UTC timestamp", edit: func(s *RegistrationSnapshot) { s.UpdatedAt = updated.In(time.FixedZone("offset", 3600)) }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			snapshot := valid
			testCase.edit(&snapshot)
			got, err := RestoreAgentRegistration(snapshot)
			if !errors.Is(err, foundation.ErrInvalid) || got != (AgentRegistration{}) {
				t.Fatalf("RestoreAgentRegistration() = (%+v, %v), want zero aggregate and ErrInvalid", got, err)
			}
		})
	}
}

// Why: Stop is reserved to the Human owner and zero IDs must fail before transaction work.
// Risk: A forged actor or missing identifier could disclose or mutate another owner's state.
// Contract: core.principal / opaque-AgentID / opaque-PersonID / shared_state_rules.error_precedence
func TestRegistrationStopActorAndIDBoundaries(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	human, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	otherHuman, _ := foundation.NewPrincipal(foundation.Human, subject, otherOwner)
	nonHuman, _ := foundation.NewPrincipal(foundation.Agent, subject, owner)
	workload, _ := foundation.NewPrincipal(foundation.Workload, subject, owner)
	provider, _ := foundation.NewPrincipal(foundation.Provider, subject, owner)
	registration, _ := NewAgentRegistration(agent, owner, created)
	transactions := newMemoryTransactions()
	transactions.seed(registration)
	service, _ := NewService(&fakeClock{now: now}, transactions)

	cases := []struct {
		name  string
		ctx   context.Context
		actor foundation.Principal
		id    foundation.AgentID
		want  error
	}{
		{name: "non-human", ctx: context.Background(), actor: nonHuman, id: agent, want: foundation.ErrForbidden},
		{name: "non-human precedes zero agent ID", ctx: context.Background(), actor: nonHuman, id: foundation.AgentID{}, want: foundation.ErrForbidden},
		{name: "workload", ctx: context.Background(), actor: workload, id: agent, want: foundation.ErrForbidden},
		{name: "workload precedes zero agent ID", ctx: context.Background(), actor: workload, id: foundation.AgentID{}, want: foundation.ErrForbidden},
		{name: "provider", ctx: context.Background(), actor: provider, id: agent, want: foundation.ErrForbidden},
		{name: "provider precedes zero agent ID", ctx: context.Background(), actor: provider, id: foundation.AgentID{}, want: foundation.ErrForbidden},
		{name: "zero principal", ctx: context.Background(), actor: foundation.Principal{}, id: agent, want: foundation.ErrForbidden},
		{name: "other owner", ctx: context.Background(), actor: otherHuman, id: agent, want: foundation.ErrNotFound},
		{name: "zero agent id", ctx: context.Background(), actor: human, id: foundation.AgentID{}, want: foundation.ErrInvalid},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := service.Stop(testCase.ctx, testCase.actor, testCase.id, 1)
			if !errors.Is(err, testCase.want) || got != (RegistrationSnapshot{}) {
				t.Fatalf("Stop() = (%+v, %v), want zero result and %v", got, err, testCase.want)
			}
		})
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := service.Stop(cancelled, nonHuman, foundation.AgentID{}, 1)
	if !errors.Is(err, context.Canceled) || got != (RegistrationSnapshot{}) {
		t.Fatalf("cancelled Stop() = (%+v, %v), want zero result and context.Canceled", got, err)
	}
	loaded, err := transactions.load(owner, agent)
	if err != nil || loaded.State != RegistrationPending || loaded.Version != 1 || len(transactions.changeLog()) != 0 {
		t.Fatalf("rejected Stop changed state: snapshot=%+v changes=%+v err=%v", loaded, transactions.changeLog(), err)
	}
}

// Why: Direct repository and transaction calls must reject zero references before callback or save.
// Risk: Bypassing service validation could persist or reveal records under an empty owner or ID.
// Contract: core.id.opaque / zero_boundaries / repository_scope
func TestRegistrationPortsRejectZeroValues(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	registration, _ := NewAgentRegistration(agent, owner, created)
	transactions := newMemoryTransactions()
	transactions.seed(registration)

	callbackCalls := 0
	if err := transactions.Within(context.Background(), foundation.PersonID{}, func(context.Context, Repository) error {
		callbackCalls++
		return nil
	}); !errors.Is(err, foundation.ErrInvalid) || callbackCalls != 0 {
		t.Fatalf("Within(zero owner) = (%v, callback calls %d), want ErrInvalid before callback", err, callbackCalls)
	}

	before := transactions.loadSnapshotCopy()
	beforeChanges := transactions.changeLog()
	err := transactions.Within(context.Background(), owner, func(ctx context.Context, repository Repository) error {
		if _, err := repository.Load(ctx, owner, foundation.AgentID{}); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Load(zero id) did not return ErrInvalid")
		}
		if err := repository.Save(ctx, AgentRegistration{}, 0, nil); !errors.Is(err, foundation.ErrInvalid) {
			return errors.New("Save(zero aggregate) did not return ErrInvalid")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if after := transactions.loadSnapshotCopy(); !sameRegistrationMap(before, after) || len(transactions.changeLog()) != len(beforeChanges) {
		t.Fatalf("zero port inputs changed committed state: before=%+v after=%+v", before, after)
	}
}
