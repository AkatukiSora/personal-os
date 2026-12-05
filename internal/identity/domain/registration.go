package domain

import (
	"context"
	"math"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

type RegistrationState uint8

const (
	RegistrationPending RegistrationState = iota + 1
	RegistrationApproved
	RegistrationRevoked
)

type RegistrationSnapshot struct {
	ID        foundation.AgentID
	Owner     foundation.PersonID
	State     RegistrationState
	Version   uint64
	CreatedAt time.Time
	UpdatedAt time.Time
}

type AgentRegistration struct{ snapshot RegistrationSnapshot }

func NewAgentRegistration(id foundation.AgentID, owner foundation.PersonID, now time.Time) (AgentRegistration, error) {
	if id.IsZero() || owner.IsZero() || now.IsZero() {
		return AgentRegistration{}, foundation.ErrInvalid
	}
	now = now.UTC()
	return AgentRegistration{snapshot: RegistrationSnapshot{
		ID: id, Owner: owner, State: RegistrationPending, Version: 1, CreatedAt: now, UpdatedAt: now,
	}}, nil
}

func RestoreAgentRegistration(snapshot RegistrationSnapshot) (AgentRegistration, error) {
	if snapshot.ID.IsZero() || snapshot.Owner.IsZero() || !validRegistrationState(snapshot.State) || snapshot.Version == 0 || !validTimestamp(snapshot.CreatedAt) || !validTimestamp(snapshot.UpdatedAt) || snapshot.UpdatedAt.Before(snapshot.CreatedAt) {
		return AgentRegistration{}, foundation.ErrInvalid
	}
	return AgentRegistration{snapshot: snapshot}, nil
}

func validRegistrationState(state RegistrationState) bool {
	return state == RegistrationPending || state == RegistrationApproved || state == RegistrationRevoked
}

func validTimestamp(value time.Time) bool { return !value.IsZero() && value.Location() == time.UTC }

func (a AgentRegistration) Snapshot() RegistrationSnapshot { return a.snapshot }

func (a AgentRegistration) Approve(now time.Time) (AgentRegistration, error) {
	if err := a.validateTransitionTime(now); err != nil {
		return AgentRegistration{}, err
	}
	if a.snapshot.State == RegistrationRevoked {
		return AgentRegistration{}, foundation.ErrStopped
	}
	if a.snapshot.State != RegistrationPending {
		return AgentRegistration{}, foundation.ErrTransition
	}
	if a.snapshot.Version == math.MaxUint64 {
		return AgentRegistration{}, foundation.ErrConflict
	}
	a.snapshot.State = RegistrationApproved
	a.snapshot.Version++
	a.snapshot.UpdatedAt = now.UTC()
	return a, nil
}

func (a AgentRegistration) Revoke(now time.Time) (AgentRegistration, error) {
	if err := a.validateTransitionTime(now); err != nil {
		return AgentRegistration{}, err
	}
	if a.snapshot.State == RegistrationRevoked {
		return a, nil
	}
	if a.snapshot.State != RegistrationPending && a.snapshot.State != RegistrationApproved {
		return AgentRegistration{}, foundation.ErrTransition
	}
	if a.snapshot.Version == math.MaxUint64 {
		return AgentRegistration{}, foundation.ErrConflict
	}
	a.snapshot.State = RegistrationRevoked
	a.snapshot.Version++
	a.snapshot.UpdatedAt = now.UTC()
	return a, nil
}

func (a AgentRegistration) validateTransitionTime(now time.Time) error {
	if now.IsZero() || now.Before(a.snapshot.UpdatedAt) {
		return foundation.ErrInvalid
	}
	return nil
}

type Clock interface{ Now() time.Time }

type Change struct {
	Agent   foundation.AgentID
	Owner   foundation.PersonID
	Version uint64
	State   RegistrationState
	At      time.Time
}

type Repository interface {
	Load(ctx context.Context, owner foundation.PersonID, id foundation.AgentID) (AgentRegistration, error)
	Save(ctx context.Context, next AgentRegistration, expectedVersion uint64, changes []Change) error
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

func (s *Service) Stop(ctx context.Context, actor foundation.Principal, id foundation.AgentID, expectedVersion uint64) (RegistrationSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return RegistrationSnapshot{}, err
	}
	if actor.Kind() != foundation.Human || actor.Subject().IsZero() || actor.Person().IsZero() {
		return RegistrationSnapshot{}, foundation.ErrForbidden
	}
	owner := actor.Person()
	if owner.IsZero() || id.IsZero() {
		return RegistrationSnapshot{}, foundation.ErrInvalid
	}
	var result RegistrationSnapshot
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
		next, err := current.Revoke(s.clock.Now())
		if err != nil {
			return err
		}
		if next.snapshot.Version != current.snapshot.Version {
			change := Change{Agent: id, Owner: owner, Version: next.snapshot.Version, State: next.snapshot.State, At: next.snapshot.UpdatedAt}
			if err := repository.Save(txctx, next, expectedVersion, []Change{change}); err != nil {
				return err
			}
		}
		result = next.Snapshot()
		return nil
	})
	if err != nil {
		return RegistrationSnapshot{}, err
	}
	return result, nil
}
