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

// Why: Expiration at the exclusive deadline must persist before execution can begin.
// Risk: A stale pending execution could be handed to an adapter after its authority expired.
// Contract: SEC-010 / execution-expire-usecase
func TestExecutionExpireUseCase(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	command, _ := foundation.ParseID("command-synthetic-1")
	executionID, _ := ParseExecutionID("execution-synthetic-1")
	deadline, err := foundation.NewDeadline(deadlineAt)
	if err != nil {
		t.Fatal(err)
	}
	execution, err := NewExecution(executionID, owner, command, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	transactions := newMemoryTransactions()
	transactions.seed(execution)
	service, err := NewService(&fakeClock{now: deadlineAt}, transactions)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Expire(context.Background(), owner, executionID, 1)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := transactions.load(owner, executionID)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != ExecutionExpired || result.Attempt != 0 || result.Version != 2 || !result.UpdatedAt.Equal(deadlineAt) {
		t.Fatalf("Expire result = %+v, want Expired/attempt 0/version 2 at deadline", result)
	}
	if loadedSnapshot := loaded.Snapshot(); loadedSnapshot.State != ExecutionExpired || loadedSnapshot.Version != 2 {
		t.Fatalf("reloaded execution = %+v, want committed expiration", loadedSnapshot)
	}
	if _, err := loaded.BeginAttempt(deadlineAt); !errors.Is(err, foundation.ErrExpired) {
		t.Fatalf("BeginAttempt after expiration error = %v, want ErrExpired", err)
	}
	changes := transactions.changeLog()
	if len(changes) != 1 || changes[0].Execution != executionID || changes[0].Owner != owner || changes[0].State != ExecutionExpired || changes[0].Version != 2 || !changes[0].At.Equal(deadlineAt) {
		t.Fatalf("changes = %+v, want one change matching committed expiration", changes)
	}
	if original := execution.Snapshot(); original.State != ExecutionPending || original.Version != 1 {
		t.Fatalf("original execution mutated: %+v", original)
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
	executions      map[string]ExecutionSnapshot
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
	return &memoryTransactions{executions: make(map[string]ExecutionSnapshot)}
}

func (m *memoryTransactions) seed(execution Execution) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := execution.Snapshot()
	m.executions[snapshot.ID.String()] = snapshot
}

func (m *memoryTransactions) load(owner foundation.PersonID, id ExecutionID) (Execution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	execution, ok := m.executions[id.String()]
	if !ok || execution.Owner != owner {
		return Execution{}, foundation.ErrNotFound
	}
	return RestoreExecution(execution)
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
	working := make(map[string]ExecutionSnapshot, len(m.executions))
	for id, execution := range m.executions {
		working[id] = execution
	}
	changes := make([]Change, 0)
	txctx := context.WithValue(ctx, transactionContextKey{}, true)
	if err := fn(txctx, memoryRepository{owner: owner, executions: working, changes: &changes, parent: m}); err != nil {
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
	m.executions = working
	m.changes = append(m.changes, changes...)
	return nil
}

type transactionContextKey struct{}

type memoryRepository struct {
	owner      foundation.PersonID
	executions map[string]ExecutionSnapshot
	changes    *[]Change
	parent     *memoryTransactions
}

func (r memoryRepository) Load(ctx context.Context, owner foundation.PersonID, id ExecutionID) (Execution, error) {
	if err := ctx.Err(); err != nil {
		return Execution{}, err
	}
	if owner.IsZero() || id.IsZero() {
		return Execution{}, foundation.ErrInvalid
	}
	r.parent.loadCalls++
	if owner != r.owner {
		return Execution{}, foundation.ErrNotFound
	}
	snapshot, ok := r.executions[id.String()]
	if !ok || snapshot.Owner != owner {
		return Execution{}, foundation.ErrNotFound
	}
	execution, err := RestoreExecution(snapshot)
	if err != nil {
		return Execution{}, fmt.Errorf("%w: invalid execution snapshot", foundation.ErrCorrupt)
	}
	return execution, nil
}

func (r memoryRepository) Save(ctx context.Context, next Execution, expectedVersion uint64, changes []Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot := next.Snapshot()
	if _, err := RestoreExecution(snapshot); err != nil {
		return foundation.ErrInvalid
	}
	if snapshot.Owner != r.owner {
		return foundation.ErrForbidden
	}
	if len(changes) != 1 || changes[0].Execution.IsZero() || changes[0].Owner.IsZero() || changes[0].Execution != snapshot.ID || changes[0].Owner != snapshot.Owner || changes[0].Version != snapshot.Version || changes[0].State != snapshot.State || changes[0].StopRequested != snapshot.StopRequested || !changes[0].At.Equal(snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	r.parent.saveCalls++
	current, exists := r.executions[snapshot.ID.String()]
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
	r.executions[snapshot.ID.String()] = snapshot
	*r.changes = append(*r.changes, changes...)
	if r.parent.cancelAfterSave != nil {
		r.parent.cancelAfterSave()
	}
	if r.parent.panicAfterSave {
		panic("injected save panic")
	}
	return nil
}
