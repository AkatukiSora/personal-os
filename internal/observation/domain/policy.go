package domain

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

type PolicyID struct{ policyID string }

func ParsePolicyID(raw string) (PolicyID, error) {
	if _, err := foundation.ParseID(raw); err != nil {
		return PolicyID{}, err
	}
	return PolicyID{policyID: raw}, nil
}

func (v PolicyID) String() string { return v.policyID }
func (v PolicyID) IsZero() bool   { return v.policyID == "" }

type CollectionKind struct{ collectionKind string }

func ParseCollectionKind(raw string) (CollectionKind, error) {
	if _, err := foundation.ParseID(raw); err != nil {
		return CollectionKind{}, err
	}
	return CollectionKind{collectionKind: raw}, nil
}

func (v CollectionKind) String() string { return v.collectionKind }
func (v CollectionKind) IsZero() bool   { return v.collectionKind == "" }

type PolicySnapshot struct {
	ID           PolicyID
	Owner        foundation.PersonID
	Agent        foundation.AgentID
	Kinds        []CollectionKind
	MaxRetention time.Duration
	Stopped      bool
	Version      uint64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type ObservationPolicy struct{ snapshot PolicySnapshot }

func NewObservationPolicy(id PolicyID, owner foundation.PersonID, agent foundation.AgentID, kinds []CollectionKind, maxRetention time.Duration, now time.Time) (ObservationPolicy, error) {
	if id.IsZero() || owner.IsZero() || agent.IsZero() || maxRetention < 0 || now.IsZero() {
		return ObservationPolicy{}, foundation.ErrInvalid
	}
	unique := make(map[string]CollectionKind, len(kinds))
	for _, kind := range kinds {
		if kind.IsZero() {
			return ObservationPolicy{}, foundation.ErrInvalid
		}
		unique[kind.String()] = kind
	}
	normalized := make([]CollectionKind, 0, len(unique))
	for _, kind := range unique {
		normalized = append(normalized, kind)
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].String() < normalized[j].String() })
	now = now.UTC()
	return ObservationPolicy{snapshot: PolicySnapshot{
		ID: id, Owner: owner, Agent: agent, Kinds: normalized, MaxRetention: maxRetention,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	}}, nil
}

func RestoreObservationPolicy(snapshot PolicySnapshot) (ObservationPolicy, error) {
	if snapshot.ID.IsZero() || snapshot.Owner.IsZero() || snapshot.Agent.IsZero() || snapshot.MaxRetention < 0 || snapshot.Version == 0 || !validTimestamp(snapshot.CreatedAt) || !validTimestamp(snapshot.UpdatedAt) || snapshot.UpdatedAt.Before(snapshot.CreatedAt) {
		return ObservationPolicy{}, foundation.ErrInvalid
	}
	for i, kind := range snapshot.Kinds {
		if kind.IsZero() || i > 0 && snapshot.Kinds[i-1].String() >= kind.String() {
			return ObservationPolicy{}, foundation.ErrInvalid
		}
	}
	snapshot.Kinds = append([]CollectionKind(nil), snapshot.Kinds...)
	return ObservationPolicy{snapshot: snapshot}, nil
}

func (p ObservationPolicy) Snapshot() PolicySnapshot {
	snapshot := p.snapshot
	snapshot.Kinds = append([]CollectionKind(nil), snapshot.Kinds...)
	return snapshot
}

func (p ObservationPolicy) Stop(now time.Time) (ObservationPolicy, error) {
	if now.IsZero() || now.Before(p.snapshot.UpdatedAt) {
		return ObservationPolicy{}, foundation.ErrInvalid
	}
	if p.snapshot.Stopped {
		return p, nil
	}
	if p.snapshot.Version == math.MaxUint64 {
		return ObservationPolicy{}, foundation.ErrConflict
	}
	p.snapshot.Stopped = true
	p.snapshot.Version++
	p.snapshot.UpdatedAt = now.UTC()
	return p, nil
}

func (p ObservationPolicy) Allows(kind CollectionKind, now time.Time) bool {
	if p.snapshot.Stopped || p.snapshot.MaxRetention <= 0 || kind.IsZero() || now.IsZero() {
		return false
	}
	for _, allowed := range p.snapshot.Kinds {
		if allowed == kind {
			return true
		}
	}
	return false
}

type Clock interface{ Now() time.Time }

type Change struct {
	Policy  PolicyID
	Owner   foundation.PersonID
	Version uint64
	Stopped bool
	At      time.Time
}

type Repository interface {
	Load(ctx context.Context, owner foundation.PersonID, id PolicyID) (ObservationPolicy, error)
	Save(ctx context.Context, next ObservationPolicy, expectedVersion uint64, changes []Change) error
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

func (s *Service) Stop(ctx context.Context, actor foundation.Principal, id PolicyID, expectedVersion uint64) (PolicySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return PolicySnapshot{}, err
	}
	if actor.Kind() != foundation.Human || actor.Subject().IsZero() || actor.Person().IsZero() {
		return PolicySnapshot{}, foundation.ErrForbidden
	}
	owner := actor.Person()
	if owner.IsZero() || id.IsZero() {
		return PolicySnapshot{}, foundation.ErrInvalid
	}
	var result PolicySnapshot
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
		next, err := current.Stop(s.clock.Now())
		if err != nil {
			return err
		}
		if next.snapshot.Version != current.snapshot.Version {
			change := Change{Policy: id, Owner: owner, Version: next.snapshot.Version, Stopped: next.snapshot.Stopped, At: next.snapshot.UpdatedAt}
			if err := repository.Save(txctx, next, expectedVersion, []Change{change}); err != nil {
				return err
			}
		}
		result = next.Snapshot()
		return nil
	})
	if err != nil {
		return PolicySnapshot{}, err
	}
	return result, nil
}

func validTimestamp(value time.Time) bool { return !value.IsZero() && value.Location() == time.UTC }
