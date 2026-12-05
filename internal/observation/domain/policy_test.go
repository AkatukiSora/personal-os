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

// Why: A person's stop must disable collection in the committed policy and record one matching change.
// Risk: Collection could continue after withdrawal or state could diverge from its change history.
// Contract: SEC-014 / policy-stop-usecase / core.tx
func TestPolicyStopUseCase(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(45 * time.Minute)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	agent, _ := foundation.ParseAgentID("agent-synthetic-1")
	policyID, _ := ParsePolicyID("policy-synthetic-1")
	kind, _ := ParseCollectionKind("foreground")
	actorID, _ := foundation.ParseID("principal-synthetic-1")
	actor, err := foundation.NewPrincipal(foundation.Human, actorID, owner)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := NewObservationPolicy(policyID, owner, agent, []CollectionKind{kind}, time.Hour, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(policy)
	service, err := NewService(&fakeClock{now: now}, transactions)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Stop(context.Background(), actor, policyID, 1)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := transactions.load(owner, policyID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Stopped || result.Version != 2 || !result.UpdatedAt.Equal(now) {
		t.Fatalf("Stop result = %+v, want stopped version 2 at %v", result, now)
	}
	loadedPolicy, err := RestoreObservationPolicy(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Stopped || loaded.Version != 2 || loadedPolicy.Allows(kind, now) {
		t.Fatalf("reloaded policy = %+v, want stopped policy that denies collection", loaded)
	}
	changes := transactions.changeLog()
	if len(changes) != 1 || changes[0].Policy != policyID || changes[0].Owner != owner || changes[0].Version != 2 || !changes[0].Stopped || !changes[0].At.Equal(now) {
		t.Fatalf("changes = %+v, want one change matching committed policy", changes)
	}
	if original := policy.Snapshot(); original.Stopped || original.Version != 1 {
		t.Fatalf("original policy mutated: %+v", original)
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
	policies        map[string]PolicySnapshot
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
	return &memoryTransactions{policies: make(map[string]PolicySnapshot)}
}

func (m *memoryTransactions) seed(policy ObservationPolicy) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := policy.Snapshot()
	m.policies[snapshot.ID.String()] = clonePolicySnapshot(snapshot)
}

func (m *memoryTransactions) load(owner foundation.PersonID, id PolicyID) (PolicySnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	policy, ok := m.policies[id.String()]
	if !ok || policy.Owner != owner {
		return PolicySnapshot{}, foundation.ErrNotFound
	}
	return clonePolicySnapshot(policy), nil
}

func (m *memoryTransactions) changeLog() []Change {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Change(nil), m.changes...)
}

func clonePolicySnapshot(snapshot PolicySnapshot) PolicySnapshot {
	snapshot.Kinds = append([]CollectionKind(nil), snapshot.Kinds...)
	return snapshot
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
	working := make(map[string]PolicySnapshot, len(m.policies))
	for id, policy := range m.policies {
		working[id] = clonePolicySnapshot(policy)
	}
	changes := make([]Change, 0)
	txctx := context.WithValue(ctx, transactionContextKey{}, true)
	if err := fn(txctx, memoryRepository{owner: owner, policies: working, changes: &changes, parent: m}); err != nil {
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
	m.policies = working
	m.changes = append(m.changes, changes...)
	return nil
}

type transactionContextKey struct{}

type memoryRepository struct {
	owner    foundation.PersonID
	policies map[string]PolicySnapshot
	changes  *[]Change
	parent   *memoryTransactions
}

func (r memoryRepository) Load(ctx context.Context, owner foundation.PersonID, id PolicyID) (ObservationPolicy, error) {
	if err := ctx.Err(); err != nil {
		return ObservationPolicy{}, err
	}
	if owner.IsZero() || id.IsZero() {
		return ObservationPolicy{}, foundation.ErrInvalid
	}
	r.parent.loadCalls++
	if owner != r.owner {
		return ObservationPolicy{}, foundation.ErrNotFound
	}
	snapshot, ok := r.policies[id.String()]
	if !ok || snapshot.Owner != owner {
		return ObservationPolicy{}, foundation.ErrNotFound
	}
	policy, err := RestoreObservationPolicy(clonePolicySnapshot(snapshot))
	if err != nil {
		return ObservationPolicy{}, fmt.Errorf("%w: invalid policy snapshot", foundation.ErrCorrupt)
	}
	return policy, nil
}

func (r memoryRepository) Save(ctx context.Context, next ObservationPolicy, expectedVersion uint64, changes []Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot := next.Snapshot()
	if _, err := RestoreObservationPolicy(snapshot); err != nil {
		return foundation.ErrInvalid
	}
	if snapshot.Owner != r.owner {
		return foundation.ErrForbidden
	}
	if len(changes) != 1 || changes[0].Policy.IsZero() || changes[0].Owner.IsZero() || changes[0].Policy != snapshot.ID || changes[0].Owner != snapshot.Owner || changes[0].Version != snapshot.Version || changes[0].Stopped != snapshot.Stopped || !changes[0].At.Equal(snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	r.parent.saveCalls++
	current, exists := r.policies[snapshot.ID.String()]
	if expectedVersion == 0 {
		if exists || snapshot.Version != 1 {
			return foundation.ErrConflict
		}
	} else if current.Version != expectedVersion || expectedVersion == ^uint64(0) || snapshot.Version != expectedVersion+1 {
		return foundation.ErrConflict
	}
	if r.parent.failSave != nil {
		return r.parent.failSave
	}
	r.policies[snapshot.ID.String()] = clonePolicySnapshot(snapshot)
	*r.changes = append(*r.changes, changes...)
	if r.parent.cancelAfterSave != nil {
		r.parent.cancelAfterSave()
	}
	if r.parent.panicAfterSave {
		panic("injected save panic")
	}
	return nil
}
