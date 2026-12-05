package domain

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: A human stop request must persist the revoked registration and its change together.
// Risk: A stopped agent could remain usable or emit a change without matching state.
// Contract: core.tx / registration-stop-usecase
func TestRegistrationStopUseCase(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(45 * time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, err := foundation.NewPrincipal(foundation.Human, subject, owner)
	if err != nil {
		t.Fatal(err)
	}
	registration, err := NewAgentRegistration(agent, owner, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(registration)
	service, err := NewService(&fakeClock{now: now}, transactions)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Stop(context.Background(), actor, agent, 1)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := transactions.load(owner, agent)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != RegistrationRevoked || result.Version != 2 || !result.UpdatedAt.Equal(now) {
		t.Fatalf("Stop result = %+v, want Revoked version 2 at %v", result, now)
	}
	if loaded.State != RegistrationRevoked || loaded.Version != 2 || !loaded.UpdatedAt.Equal(now) {
		t.Fatalf("reloaded registration = %+v, want committed revocation", loaded)
	}
	changes := transactions.changeLog()
	if len(changes) != 1 || changes[0].Agent != agent || changes[0].Owner != owner || changes[0].Version != 2 || changes[0].State != RegistrationRevoked || !changes[0].At.Equal(now) {
		t.Fatalf("changes = %+v, want one change matching committed registration", changes)
	}
	if original := registration.Snapshot(); original.State != RegistrationPending || original.Version != 1 {
		t.Fatalf("original registration mutated: %+v", original)
	}
}

type fakeClock struct {
	now   time.Time
	calls atomic.Int64
}

func (c *fakeClock) Now() time.Time {
	c.calls.Add(1)
	return c.now
}

type memoryTransactions struct {
	mu              sync.Mutex
	registrations   map[string]RegistrationSnapshot
	changes         []Change
	withinCalls     int
	loadCalls       int
	saveCalls       int
	failSave        error
	failCallback    error
	failCommit      error
	cancelAfterSave context.CancelFunc
	panicAfterSave  bool
}

func newMemoryTransactions() *memoryTransactions {
	return &memoryTransactions{registrations: make(map[string]RegistrationSnapshot)}
}

func (m *memoryTransactions) seed(registration AgentRegistration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := registration.Snapshot()
	m.registrations[snapshot.ID.String()] = snapshot
}

func (m *memoryTransactions) load(owner foundation.PersonID, id foundation.AgentID) (RegistrationSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	registration, ok := m.registrations[id.String()]
	if !ok || registration.Owner != owner {
		return RegistrationSnapshot{}, foundation.ErrNotFound
	}
	return registration, nil
}

func (m *memoryTransactions) changeLog() []Change {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Change(nil), m.changes...)
}

func (m *memoryTransactions) loadSnapshotCopy() map[string]RegistrationSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	copy := make(map[string]RegistrationSnapshot, len(m.registrations))
	for id, snapshot := range m.registrations {
		copy[id] = snapshot
	}
	return copy
}

func sameRegistrationMap(left, right map[string]RegistrationSnapshot) bool {
	if len(left) != len(right) {
		return false
	}
	for id, snapshot := range left {
		if right[id] != snapshot {
			return false
		}
	}
	return true
}

func (m *memoryTransactions) Within(ctx context.Context, owner foundation.PersonID, fn func(context.Context, Repository) error) error {
	if owner.IsZero() {
		return foundation.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ctx.Value(transactionContextKey{}) != nil {
		return foundation.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.withinCalls++
	working := make(map[string]RegistrationSnapshot, len(m.registrations))
	for id, registration := range m.registrations {
		working[id] = registration
	}
	changes := make([]Change, 0)
	txctx := context.WithValue(ctx, transactionContextKey{}, true)
	if err := fn(txctx, memoryRepository{owner: owner, registrations: working, changes: &changes, parent: m}); err != nil {
		return err
	}
	if m.failCallback != nil {
		return m.failCallback
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.failCommit != nil {
		return m.failCommit
	}
	m.registrations = working
	m.changes = append(m.changes, changes...)
	return nil
}

type transactionContextKey struct{}

type memoryRepository struct {
	owner         foundation.PersonID
	registrations map[string]RegistrationSnapshot
	changes       *[]Change
	parent        *memoryTransactions
}

func (r memoryRepository) Load(ctx context.Context, owner foundation.PersonID, id foundation.AgentID) (AgentRegistration, error) {
	if err := ctx.Err(); err != nil {
		return AgentRegistration{}, err
	}
	if owner.IsZero() || id.IsZero() {
		return AgentRegistration{}, foundation.ErrInvalid
	}
	r.parent.loadCalls++
	if owner != r.owner {
		return AgentRegistration{}, foundation.ErrNotFound
	}
	snapshot, ok := r.registrations[id.String()]
	if !ok || snapshot.Owner != owner {
		return AgentRegistration{}, foundation.ErrNotFound
	}
	registration, err := RestoreAgentRegistration(snapshot)
	if err != nil {
		return AgentRegistration{}, fmt.Errorf("%w: invalid registration snapshot", foundation.ErrCorrupt)
	}
	return registration, nil
}

func (r memoryRepository) Save(ctx context.Context, next AgentRegistration, expectedVersion uint64, changes []Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot := next.Snapshot()
	if _, err := RestoreAgentRegistration(snapshot); err != nil {
		return foundation.ErrInvalid
	}
	if snapshot.Owner != r.owner {
		return foundation.ErrForbidden
	}
	if len(changes) != 1 || changes[0].Agent.IsZero() || changes[0].Owner.IsZero() || changes[0].Agent != snapshot.ID || changes[0].Owner != snapshot.Owner || changes[0].Version != snapshot.Version || changes[0].State != snapshot.State || !changes[0].At.Equal(snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	r.parent.saveCalls++
	current, exists := r.registrations[snapshot.ID.String()]
	if expectedVersion == 0 {
		if exists || snapshot.Version != 1 {
			return foundation.ErrConflict
		}
	} else if current.Version != expectedVersion || snapshot.Version != expectedVersion+1 {
		return foundation.ErrConflict
	}
	if r.parent.failSave != nil {
		return r.parent.failSave
	}
	r.registrations[snapshot.ID.String()] = snapshot
	*r.changes = append(*r.changes, changes...)
	if r.parent.cancelAfterSave != nil {
		r.parent.cancelAfterSave()
	}
	if r.parent.panicAfterSave {
		panic("injected save panic")
	}
	return nil
}
