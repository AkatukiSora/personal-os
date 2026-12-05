package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Stop is limited to the Human owner, with context and actor checks preceding identifier checks.
// Risk: A non-human or cross-owner caller could cancel an execution or probe another person's state.
// Contract: core.principal / stop-actor-boundary / shared_state_rules.error_precedence
func TestExecutionStopActorAndIDBoundaries(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	otherOwner, _ := foundation.ParsePersonID("person-synthetic-2")
	command, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseExecutionID("execution-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	human, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	otherHuman, _ := foundation.NewPrincipal(foundation.Human, subject, otherOwner)
	agent, _ := foundation.NewPrincipal(foundation.Agent, subject, owner)
	workload, _ := foundation.NewPrincipal(foundation.Workload, subject, owner)
	provider, _ := foundation.NewPrincipal(foundation.Provider, subject, owner)
	execution, err := NewExecution(id, owner, command, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	clock := &fakeClock{now: created.Add(30 * time.Minute)}
	service, err := NewService(clock, transactions)
	if err != nil {
		t.Fatal(err)
	}
	initialWithin := transactions.withinCalls
	for _, testCase := range []struct {
		name  string
		actor foundation.Principal
		id    ExecutionID
	}{
		{name: "Agent", actor: agent, id: id},
		{name: "Agent precedes zero ID", actor: agent, id: ExecutionID{}},
		{name: "Workload", actor: workload, id: id},
		{name: "Workload precedes zero ID", actor: workload, id: ExecutionID{}},
		{name: "Provider", actor: provider, id: id},
		{name: "Provider precedes zero ID", actor: provider, id: ExecutionID{}},
		{name: "zero Principal", actor: foundation.Principal{}, id: id},
		{name: "zero Principal precedes zero ID", actor: foundation.Principal{}, id: ExecutionID{}},
	} {
		got, err := service.Stop(context.Background(), testCase.actor, testCase.id, 1)
		if !errors.Is(err, foundation.ErrForbidden) || got != (ExecutionSnapshot{}) {
			t.Errorf("Stop(%s)=(%+v, %v), want zero result and ErrForbidden", testCase.name, got, err)
		}
	}
	if transactions.withinCalls != initialWithin || clock.calls.Load() != 0 {
		t.Fatalf("rejected actor reached transaction/clock: within=%d clock=%d", transactions.withinCalls, clock.calls.Load())
	}
	if got, err := service.Stop(context.Background(), otherHuman, id, 1); !errors.Is(err, foundation.ErrNotFound) || got != (ExecutionSnapshot{}) {
		t.Fatalf("Stop(other owner)=(%+v, %v), want zero result and ErrNotFound", got, err)
	}
	if got, err := service.Stop(context.Background(), human, ExecutionID{}, 1); !errors.Is(err, foundation.ErrInvalid) || got != (ExecutionSnapshot{}) {
		t.Fatalf("Stop(zero ID)=(%+v, %v), want zero result and ErrInvalid", got, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := service.Stop(cancelled, agent, ExecutionID{}, 1); !errors.Is(err, context.Canceled) || got != (ExecutionSnapshot{}) {
		t.Fatalf("Stop(cancelled, non-human, zero ID)=(%+v, %v), want zero result and context.Canceled", got, err)
	}
	loaded, err := transactions.load(owner, id)
	if err != nil || loaded.Snapshot() != execution.Snapshot() || len(transactions.changeLog()) != 0 || clock.calls.Load() != 0 {
		t.Fatalf("rejected Stop changed execution: loaded=%+v changes=%+v clock=%d err=%v", loaded.Snapshot(), transactions.changeLog(), clock.calls.Load(), err)
	}
}
