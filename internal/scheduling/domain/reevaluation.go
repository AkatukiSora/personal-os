package domain

import (
	"context"
	"math"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

type ReevaluationID struct{ reevaluationID string }

func ParseReevaluationID(raw string) (ReevaluationID, error) {
	if _, err := foundation.ParseID(raw); err != nil {
		return ReevaluationID{}, err
	}
	return ReevaluationID{reevaluationID: raw}, nil
}

func (v ReevaluationID) String() string { return v.reevaluationID }
func (v ReevaluationID) IsZero() bool   { return v.reevaluationID == "" }

type ReevaluationState uint8

const (
	ReevaluationPending ReevaluationState = iota + 1
	ReevaluationCancelled
	ReevaluationCompleted
)

type ReevaluationSnapshot struct {
	ID        ReevaluationID
	Owner     foundation.PersonID
	Target    foundation.ID
	RunAt     time.Time
	Deadline  foundation.Deadline
	State     ReevaluationState
	Version   uint64
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Reevaluation struct{ snapshot ReevaluationSnapshot }

func NewReevaluation(id ReevaluationID, owner foundation.PersonID, target foundation.ID, runAt time.Time, deadline foundation.Deadline, now time.Time) (Reevaluation, error) {
	if id.IsZero() || owner.IsZero() || target.IsZero() || runAt.IsZero() || deadline.At().IsZero() || now.IsZero() || !runAt.Before(deadline.At()) {
		return Reevaluation{}, foundation.ErrInvalid
	}
	if !deadline.Allows(now) {
		return Reevaluation{}, foundation.ErrExpired
	}
	now = now.UTC()
	return Reevaluation{snapshot: ReevaluationSnapshot{
		ID: id, Owner: owner, Target: target, RunAt: runAt.UTC(), Deadline: deadline,
		State: ReevaluationPending, Version: 1, CreatedAt: now, UpdatedAt: now,
	}}, nil
}

func RestoreReevaluation(snapshot ReevaluationSnapshot) (Reevaluation, error) {
	if snapshot.ID.IsZero() || snapshot.Owner.IsZero() || snapshot.Target.IsZero() || !validTimestamp(snapshot.RunAt) || snapshot.Deadline.At().IsZero() || !snapshot.RunAt.Before(snapshot.Deadline.At()) || !validReevaluationState(snapshot.State) || snapshot.Version == 0 || !validTimestamp(snapshot.CreatedAt) || !validTimestamp(snapshot.UpdatedAt) || snapshot.UpdatedAt.Before(snapshot.CreatedAt) || !snapshot.CreatedAt.Before(snapshot.Deadline.At()) {
		return Reevaluation{}, foundation.ErrInvalid
	}
	return Reevaluation{snapshot: snapshot}, nil
}

func validReevaluationState(state ReevaluationState) bool {
	return state == ReevaluationPending || state == ReevaluationCancelled || state == ReevaluationCompleted
}

func (r Reevaluation) Snapshot() ReevaluationSnapshot { return r.snapshot }

func (r Reevaluation) Due(now time.Time) bool {
	return r.snapshot.State == ReevaluationPending && !now.IsZero() && !now.Before(r.snapshot.RunAt) && r.snapshot.Deadline.Allows(now)
}

func (r Reevaluation) Cancel(now time.Time) (Reevaluation, error) {
	if err := r.validateTransitionTime(now); err != nil {
		return Reevaluation{}, err
	}
	if r.snapshot.State == ReevaluationCancelled {
		return r, nil
	}
	if r.snapshot.State != ReevaluationPending {
		return Reevaluation{}, foundation.ErrTransition
	}
	if r.snapshot.Version == math.MaxUint64 {
		return Reevaluation{}, foundation.ErrConflict
	}
	r.snapshot.State = ReevaluationCancelled
	r.snapshot.Version++
	r.snapshot.UpdatedAt = now.UTC()
	return r, nil
}

func (r Reevaluation) Complete(now time.Time) (Reevaluation, error) {
	if err := r.validateTransitionTime(now); err != nil {
		return Reevaluation{}, err
	}
	if r.snapshot.State != ReevaluationPending {
		return Reevaluation{}, foundation.ErrTransition
	}
	if !r.snapshot.Deadline.Allows(now) {
		return Reevaluation{}, foundation.ErrExpired
	}
	if now.Before(r.snapshot.RunAt) {
		return Reevaluation{}, foundation.ErrTransition
	}
	if r.snapshot.Version == math.MaxUint64 {
		return Reevaluation{}, foundation.ErrConflict
	}
	r.snapshot.State = ReevaluationCompleted
	r.snapshot.Version++
	r.snapshot.UpdatedAt = now.UTC()
	return r, nil
}

func (r Reevaluation) validateTransitionTime(now time.Time) error {
	if now.IsZero() || now.Before(r.snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	return nil
}

type Clock interface{ Now() time.Time }

type Change struct {
	Reevaluation ReevaluationID
	Owner        foundation.PersonID
	Version      uint64
	State        ReevaluationState
	At           time.Time
}

type Repository interface {
	Load(ctx context.Context, owner foundation.PersonID, id ReevaluationID) (Reevaluation, error)
	Save(ctx context.Context, next Reevaluation, expectedVersion uint64, changes []Change) error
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
func (s *Service) Cancel(ctx context.Context, actor foundation.Principal, id ReevaluationID, expectedVersion uint64) (ReevaluationSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return ReevaluationSnapshot{}, err
	}
	if actor.Kind() != foundation.Human || actor.Subject().IsZero() || actor.Person().IsZero() {
		return ReevaluationSnapshot{}, foundation.ErrForbidden
	}
	owner := actor.Person()
	if owner.IsZero() || id.IsZero() {
		return ReevaluationSnapshot{}, foundation.ErrInvalid
	}
	var result ReevaluationSnapshot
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
		next, err := current.Cancel(s.clock.Now())
		if err != nil {
			return err
		}
		if next.snapshot.Version != current.snapshot.Version {
			change := Change{Reevaluation: id, Owner: owner, Version: next.snapshot.Version, State: next.snapshot.State, At: next.snapshot.UpdatedAt}
			if err := repository.Save(txctx, next, expectedVersion, []Change{change}); err != nil {
				return err
			}
		}
		result = next.Snapshot()
		return nil
	})
	if err != nil {
		return ReevaluationSnapshot{}, err
	}
	return result, nil
}

func validTimestamp(value time.Time) bool { return !value.IsZero() && value.Location() == time.UTC }
