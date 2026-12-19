package application

import (
	"context"
	"math"

	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type Repository interface {
	GetPreferences(context.Context) (domain.Preferences, error)
	SavePreferences(context.Context, int64, domain.PreferenceValues) (domain.Preferences, error)
	GetRoute(context.Context, uuid.UUID) (domain.Route, error)
	ListRoutes(context.Context, *uuid.UUID, int) ([]domain.Route, bool, error)
	CreateRoute(context.Context, uuid.UUID, domain.RouteValues) (domain.Route, error)
	UpdateRoute(context.Context, uuid.UUID, int64, domain.RouteValues) (domain.Route, error)
	DeleteRoute(context.Context, uuid.UUID, int64) error
	GetOverride(context.Context, domain.OccurrenceKey) (domain.Override, error)
	SaveOverride(context.Context, domain.OccurrenceKey, int64, domain.OccurrenceSnapshot, domain.OverrideValues) (domain.Override, error)
	DeleteOverride(context.Context, domain.OccurrenceKey, int64) error
	GetOverrideTarget(context.Context, domain.OccurrenceKey) (OverrideTarget, error)
	GetOverrideHistory(context.Context, domain.OccurrenceKey) (OverrideHistory, error)
	RestoreOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision, targetRevision int64, expected domain.OccurrenceSnapshot) (domain.Override, error)
	GetRouteHistory(context.Context, uuid.UUID) (RouteHistory, error)
	RestoreRoute(ctx context.Context, id uuid.UUID, expectedRevision, targetRevision int64) (domain.Route, error)
	AcknowledgeChange(ctx context.Context, key domain.OccurrenceKey, noticeRevision int64) error
}

type Planning struct {
	repository Repository
}

func NewPlanning(repository Repository) *Planning {
	return &Planning{repository: repository}
}

func (p *Planning) GetPreferences(ctx context.Context) (domain.Preferences, error) {
	return p.repository.GetPreferences(ctx)
}

func (p *Planning) SavePreferences(ctx context.Context, expectedRevision int64, values domain.PreferenceValues) (domain.Preferences, error) {
	validated, err := domain.NewPreferenceValues(values)
	if err != nil || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.Preferences{}, domain.ErrInvalid
	}
	return p.repository.SavePreferences(ctx, expectedRevision, validated)
}

func (p *Planning) GetRoute(ctx context.Context, id uuid.UUID) (domain.Route, error) {
	if id == uuid.Nil {
		return domain.Route{}, domain.ErrInvalid
	}
	return p.repository.GetRoute(ctx, id)
}

func (p *Planning) ListRoutes(ctx context.Context, after *uuid.UUID, limit int) ([]domain.Route, bool, error) {
	if limit < 1 || limit > 20 || after != nil && *after == uuid.Nil {
		return nil, false, domain.ErrInvalid
	}
	return p.repository.ListRoutes(ctx, after, limit)
}

func (p *Planning) CreateRoute(ctx context.Context, values domain.RouteValues) (domain.Route, error) {
	validated, err := domain.NewRouteValues(values)
	if err != nil {
		return domain.Route{}, domain.ErrInvalid
	}
	return p.repository.CreateRoute(ctx, uuid.New(), validated)
}

func (p *Planning) UpdateRoute(ctx context.Context, id uuid.UUID, expectedRevision int64, values domain.RouteValues) (domain.Route, error) {
	validated, err := domain.NewRouteValues(values)
	if err != nil || id == uuid.Nil || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.Route{}, domain.ErrInvalid
	}
	return p.repository.UpdateRoute(ctx, id, expectedRevision, validated)
}

func (p *Planning) DeleteRoute(ctx context.Context, id uuid.UUID, expectedRevision int64) error {
	if id == uuid.Nil || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.ErrInvalid
	}
	return p.repository.DeleteRoute(ctx, id, expectedRevision)
}

func (p *Planning) GetOverride(ctx context.Context, key domain.OccurrenceKey) (domain.Override, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil {
		return domain.Override{}, domain.ErrInvalid
	}
	return p.repository.GetOverride(ctx, key)
}

func (p *Planning) SaveOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision int64, snapshot domain.OccurrenceSnapshot, values domain.OverrideValues) (domain.Override, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil || expectedRevision < 0 || expectedRevision == math.MaxInt64 {
		return domain.Override{}, domain.ErrInvalid
	}
	validatedSnapshot, err := domain.RestoreOccurrenceSnapshot(snapshot)
	if err != nil {
		return domain.Override{}, domain.ErrInvalid
	}
	validatedValues, err := domain.NewOverrideValues(values)
	if err != nil {
		return domain.Override{}, domain.ErrInvalid
	}
	return p.repository.SaveOverride(ctx, key, expectedRevision, validatedSnapshot, validatedValues)
}

func (p *Planning) DeleteOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision int64) error {
	if _, err := domain.NewOccurrenceKey(key); err != nil || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.ErrInvalid
	}
	return p.repository.DeleteOverride(ctx, key, expectedRevision)
}
