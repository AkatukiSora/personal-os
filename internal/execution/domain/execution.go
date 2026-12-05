package domain

import (
	"context"
	"math"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

type ExecutionID struct{ executionID string }

func ParseExecutionID(raw string) (ExecutionID, error) {
	if _, err := foundation.ParseID(raw); err != nil {
		return ExecutionID{}, err
	}
	return ExecutionID{executionID: raw}, nil
}

func (v ExecutionID) String() string { return v.executionID }
func (v ExecutionID) IsZero() bool   { return v.executionID == "" }

type ExecutionState uint8

const (
	ExecutionPending ExecutionState = iota + 1
	ExecutionRunning
	ExecutionSucceeded
	ExecutionFailed
	ExecutionUnknown
	ExecutionCancelled
	ExecutionExpired
)

type Outcome uint8

const (
	OutcomeSucceeded Outcome = iota + 1
	OutcomeFailed
	OutcomeUnknown
)

type ExecutionSnapshot struct {
	ID            ExecutionID
	Owner         foundation.PersonID
	Command       foundation.ID
	State         ExecutionState
	Attempt       uint32
	StopRequested bool
	Deadline      foundation.Deadline
	Version       uint64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type Execution struct{ snapshot ExecutionSnapshot }

func NewExecution(id ExecutionID, owner foundation.PersonID, command foundation.ID, deadline foundation.Deadline, now time.Time) (Execution, error) {
	if id.IsZero() || owner.IsZero() || command.IsZero() || deadline.At().IsZero() || now.IsZero() {
		return Execution{}, foundation.ErrInvalid
	}
	if !deadline.Allows(now) {
		return Execution{}, foundation.ErrExpired
	}
	now = now.UTC()
	return Execution{snapshot: ExecutionSnapshot{
		ID: id, Owner: owner, Command: command, State: ExecutionPending, Deadline: deadline,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	}}, nil
}

func RestoreExecution(snapshot ExecutionSnapshot) (Execution, error) {
	if snapshot.ID.IsZero() || snapshot.Owner.IsZero() || snapshot.Command.IsZero() || snapshot.Deadline.At().IsZero() || snapshot.Version == 0 || !validTimestamp(snapshot.CreatedAt) || !validTimestamp(snapshot.UpdatedAt) || snapshot.UpdatedAt.Before(snapshot.CreatedAt) || !snapshot.CreatedAt.Before(snapshot.Deadline.At()) || !validExecutionSnapshot(snapshot) {
		return Execution{}, foundation.ErrInvalid
	}
	return Execution{snapshot: snapshot}, nil
}

func validExecutionSnapshot(snapshot ExecutionSnapshot) bool {
	switch snapshot.State {
	case ExecutionPending:
		return snapshot.Attempt == 0 && !snapshot.StopRequested
	case ExecutionRunning, ExecutionSucceeded, ExecutionFailed, ExecutionUnknown:
		return snapshot.Attempt == 1
	case ExecutionCancelled:
		return snapshot.Attempt == 0 && snapshot.StopRequested
	case ExecutionExpired:
		return snapshot.Attempt == 0 && !snapshot.StopRequested
	default:
		return false
	}
}

func (e Execution) Snapshot() ExecutionSnapshot { return e.snapshot }

func (e Execution) BeginAttempt(now time.Time) (Execution, error) {
	if err := e.validateTransitionTime(now); err != nil {
		return Execution{}, err
	}
	if e.snapshot.StopRequested {
		return Execution{}, foundation.ErrStopped
	}
	if !e.snapshot.Deadline.Allows(now) {
		return Execution{}, foundation.ErrExpired
	}
	if e.snapshot.State != ExecutionPending {
		return Execution{}, foundation.ErrTransition
	}
	if e.snapshot.Version == math.MaxUint64 {
		return Execution{}, foundation.ErrConflict
	}
	e.snapshot.State = ExecutionRunning
	e.snapshot.Attempt = 1
	e.snapshot.Version++
	e.snapshot.UpdatedAt = now.UTC()
	return e, nil
}

func (e Execution) Finish(outcome Outcome, now time.Time) (Execution, error) {
	if err := e.validateTransitionTime(now); err != nil {
		return Execution{}, err
	}
	if outcome != OutcomeSucceeded && outcome != OutcomeFailed && outcome != OutcomeUnknown {
		return Execution{}, foundation.ErrInvalid
	}
	if e.snapshot.State != ExecutionRunning {
		return Execution{}, foundation.ErrTransition
	}
	if e.snapshot.Version == math.MaxUint64 {
		return Execution{}, foundation.ErrConflict
	}
	switch outcome {
	case OutcomeSucceeded:
		e.snapshot.State = ExecutionSucceeded
	case OutcomeFailed:
		e.snapshot.State = ExecutionFailed
	case OutcomeUnknown:
		e.snapshot.State = ExecutionUnknown
	}
	e.snapshot.Version++
	e.snapshot.UpdatedAt = now.UTC()
	return e, nil
}

func (e Execution) RequestStop(now time.Time) (Execution, error) {
	if err := e.validateTransitionTime(now); err != nil {
		return Execution{}, err
	}
	if e.snapshot.StopRequested || e.snapshot.State != ExecutionPending && e.snapshot.State != ExecutionRunning {
		return e, nil
	}
	if e.snapshot.Version == math.MaxUint64 {
		return Execution{}, foundation.ErrConflict
	}
	if e.snapshot.State == ExecutionPending {
		e.snapshot.State = ExecutionCancelled
	}
	e.snapshot.StopRequested = true
	e.snapshot.Version++
	e.snapshot.UpdatedAt = now.UTC()
	return e, nil
}

func (e Execution) Expire(now time.Time) (Execution, error) {
	if err := e.validateTransitionTime(now); err != nil {
		return Execution{}, err
	}
	if e.snapshot.State == ExecutionExpired {
		return e, nil
	}
	if e.snapshot.State != ExecutionPending {
		return Execution{}, foundation.ErrTransition
	}
	if e.snapshot.Deadline.Allows(now) {
		return Execution{}, foundation.ErrTransition
	}
	if e.snapshot.Version == math.MaxUint64 {
		return Execution{}, foundation.ErrConflict
	}
	e.snapshot.State = ExecutionExpired
	e.snapshot.Version++
	e.snapshot.UpdatedAt = now.UTC()
	return e, nil
}

func (e Execution) validateTransitionTime(now time.Time) error {
	if now.IsZero() || now.Before(e.snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	return nil
}

type Clock interface{ Now() time.Time }

type Change struct {
	Execution     ExecutionID
	Owner         foundation.PersonID
	Version       uint64
	State         ExecutionState
	StopRequested bool
	At            time.Time
}

type Repository interface {
	Load(ctx context.Context, owner foundation.PersonID, id ExecutionID) (Execution, error)
	Save(ctx context.Context, next Execution, expectedVersion uint64, changes []Change) error
}

type Transactions interface {
	Within(ctx context.Context, owner foundation.PersonID, fn func(context.Context, Repository) error) error
}

type Service struct {
	clock Clock
	tx    Transactions
}

func NewService(clock Clock, tx Transactions) (*Service, error) {
	if clock == nil || tx == nil {
		return nil, foundation.ErrInvalid
	}
	return &Service{clock: clock, tx: tx}, nil
}

func (s *Service) Expire(ctx context.Context, owner foundation.PersonID, id ExecutionID, expectedVersion uint64) (ExecutionSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return ExecutionSnapshot{}, err
	}
	if owner.IsZero() || id.IsZero() {
		return ExecutionSnapshot{}, foundation.ErrInvalid
	}
	var result ExecutionSnapshot
	err := s.tx.Within(ctx, owner, func(txctx context.Context, repository Repository) error {
		if err := txctx.Err(); err != nil {
			return err
		}
		current, err := repository.Load(txctx, owner, id)
		if err != nil {
			return err
		}
		if current.snapshot.Version != expectedVersion {
			return foundation.ErrConflict
		}
		next, err := current.Expire(s.clock.Now())
		if err != nil {
			return err
		}
		if next.snapshot.Version != current.snapshot.Version {
			change := Change{Execution: id, Owner: owner, Version: next.snapshot.Version, State: next.snapshot.State, StopRequested: next.snapshot.StopRequested, At: next.snapshot.UpdatedAt}
			if err := repository.Save(txctx, next, expectedVersion, []Change{change}); err != nil {
				return err
			}
		}
		result = next.Snapshot()
		return nil
	})
	if err != nil {
		return ExecutionSnapshot{}, err
	}
	return result, nil
}

func (s *Service) Stop(ctx context.Context, actor foundation.Principal, id ExecutionID, expectedVersion uint64) (ExecutionSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return ExecutionSnapshot{}, err
	}
	if actor.Kind() != foundation.Human || actor.Subject().IsZero() || actor.Person().IsZero() {
		return ExecutionSnapshot{}, foundation.ErrForbidden
	}
	owner := actor.Person()
	if owner.IsZero() || id.IsZero() {
		return ExecutionSnapshot{}, foundation.ErrInvalid
	}
	var result ExecutionSnapshot
	err := s.tx.Within(ctx, owner, func(txctx context.Context, repository Repository) error {
		if err := txctx.Err(); err != nil {
			return err
		}
		current, err := repository.Load(txctx, owner, id)
		if err != nil {
			return err
		}
		if current.snapshot.Version != expectedVersion {
			return foundation.ErrConflict
		}
		next, err := current.RequestStop(s.clock.Now())
		if err != nil {
			return err
		}
		if next.snapshot.Version != current.snapshot.Version {
			change := Change{Execution: id, Owner: owner, Version: next.snapshot.Version, State: next.snapshot.State, StopRequested: next.snapshot.StopRequested, At: next.snapshot.UpdatedAt}
			if err := repository.Save(txctx, next, expectedVersion, []Change{change}); err != nil {
				return err
			}
		}
		result = next.Snapshot()
		return nil
	})
	if err != nil {
		return ExecutionSnapshot{}, err
	}
	return result, nil
}

func validTimestamp(value time.Time) bool { return !value.IsZero() && value.Location() == time.UTC }
