package domain

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: A cancelled reevaluation must remain cancelled after reload and must not complete later.
// Risk: Background scheduling could revive work after the person withdrew it.
// Contract: NFR-009 / reevaluation-cancel-usecase / core.tx
func TestReevaluationCancelUseCase(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := created.Add(45 * time.Minute)
	runAt := created.Add(30 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	subject, _ := foundation.ParseID("principal-synthetic-1")
	actor, _ := foundation.NewPrincipal(foundation.Human, subject, owner)
	reevaluation, err := NewReevaluation(id, owner, target, runAt, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(reevaluation)
	service, err := NewService(&fakeClock{now: now}, transactions)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Cancel(context.Background(), actor, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := transactions.load(owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != ReevaluationCancelled || result.Version != 2 || !result.UpdatedAt.Equal(now) || loaded.Snapshot() != result {
		t.Fatalf("cancel result=%+v reloaded=%+v, want committed cancellation", result, loaded.Snapshot())
	}
	if loaded.Due(now) {
		t.Fatal("cancelled reevaluation must not be due")
	}
	if got, err := loaded.Complete(now); !errors.Is(err, foundation.ErrTransition) || got != (Reevaluation{}) {
		t.Fatalf("Complete(cancelled) = (%+v, %v), want zero aggregate and ErrTransition", got, err)
	}
	if original := reevaluation.Snapshot(); original.State != ReevaluationPending || original.Version != 1 {
		t.Fatalf("original reevaluation mutated: %+v", original)
	}
	changes := transactions.changeLog()
	if len(changes) != 1 || changes[0].Reevaluation != id || changes[0].Owner != owner || changes[0].Version != 2 || changes[0].State != ReevaluationCancelled || !changes[0].At.Equal(now) {
		t.Fatalf("changes = %+v, want one change matching committed cancellation", changes)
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
	reevaluations   map[string]ReevaluationSnapshot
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
	return &memoryTransactions{reevaluations: make(map[string]ReevaluationSnapshot)}
}

func (m *memoryTransactions) seed(reevaluation Reevaluation) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := reevaluation.Snapshot()
	m.reevaluations[snapshot.ID.String()] = snapshot
}

func (m *memoryTransactions) load(owner foundation.PersonID, id ReevaluationID) (Reevaluation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	reevaluation, ok := m.reevaluations[id.String()]
	if !ok || reevaluation.Owner != owner {
		return Reevaluation{}, foundation.ErrNotFound
	}
	return RestoreReevaluation(reevaluation)
}

func (m *memoryTransactions) changeLog() []Change {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Change(nil), m.changes...)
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
	working := make(map[string]ReevaluationSnapshot, len(m.reevaluations))
	for id, reevaluation := range m.reevaluations {
		working[id] = reevaluation
	}
	changes := make([]Change, 0)
	txctx := context.WithValue(ctx, transactionContextKey{}, true)
	if err := fn(txctx, memoryRepository{owner: owner, reevaluations: working, changes: &changes, parent: m}); err != nil {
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
	m.reevaluations = working
	m.changes = append(m.changes, changes...)
	return nil
}

type transactionContextKey struct{}

type memoryRepository struct {
	owner         foundation.PersonID
	reevaluations map[string]ReevaluationSnapshot
	changes       *[]Change
	parent        *memoryTransactions
}

func (r memoryRepository) Load(ctx context.Context, owner foundation.PersonID, id ReevaluationID) (Reevaluation, error) {
	if err := ctx.Err(); err != nil {
		return Reevaluation{}, err
	}
	if owner.IsZero() || id.IsZero() {
		return Reevaluation{}, foundation.ErrInvalid
	}
	r.parent.loadCalls++
	if owner != r.owner {
		return Reevaluation{}, foundation.ErrNotFound
	}
	snapshot, ok := r.reevaluations[id.String()]
	if !ok || snapshot.Owner != owner {
		return Reevaluation{}, foundation.ErrNotFound
	}
	reevaluation, err := RestoreReevaluation(snapshot)
	if err != nil {
		return Reevaluation{}, fmt.Errorf("%w: invalid reevaluation snapshot", foundation.ErrCorrupt)
	}
	return reevaluation, nil
}

func (r memoryRepository) Save(ctx context.Context, next Reevaluation, expectedVersion uint64, changes []Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot := next.Snapshot()
	if _, err := RestoreReevaluation(snapshot); err != nil {
		return foundation.ErrInvalid
	}
	if snapshot.Owner != r.owner {
		return foundation.ErrForbidden
	}
	if len(changes) != 1 || changes[0].Reevaluation.IsZero() || changes[0].Owner.IsZero() || changes[0].Reevaluation != snapshot.ID || changes[0].Owner != snapshot.Owner || changes[0].Version != snapshot.Version || changes[0].State != snapshot.State || !changes[0].At.Equal(snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	r.parent.saveCalls++
	current, exists := r.reevaluations[snapshot.ID.String()]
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
	r.reevaluations[snapshot.ID.String()] = snapshot
	*r.changes = append(*r.changes, changes...)
	if r.parent.cancelAfterSave != nil {
		r.parent.cancelAfterSave()
	}
	if r.parent.panicAfterSave {
		panic("injected save panic")
	}
	return nil
}
