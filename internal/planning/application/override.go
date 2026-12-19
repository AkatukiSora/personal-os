package application

import (
	"context"
	"math"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

// UnreadChange is the change notice of one occurrence that the person has not
// closed yet. Before is the content before the first unread change.
type UnreadChange struct {
	Before, After        calendardomain.ChangeSnapshot
	NoticeRevision       int64
	AcknowledgedRevision int64
	ChangedAt            time.Time
}

// OverrideTarget is a stored occurrence as it is now, read together with the
// override saved for it. Savable says whether a new override or a restore would
// be accepted for it now; Snapshot is its content to send back with that write.
type OverrideTarget struct {
	Occurrence       calendardomain.Occurrence
	DisplayTimezone  string
	Savable          bool
	Snapshot         domain.OccurrenceSnapshot
	Override         *domain.Override
	UsualOriginAlias *string
	Change           *UnreadChange
}

// OverrideHistory is an OverrideTarget with its recent versions, newest first.
// The versions include the current one and are at most 10.
type OverrideHistory struct {
	OverrideTarget
	Versions []domain.OverrideVersion
}

// RouteHistory is a route with its recent versions, newest first, including the
// current one, at most 10.
type RouteHistory struct {
	Route    domain.Route
	Versions []domain.RouteVersion
}

func (p *Planning) GetOverrideTarget(ctx context.Context, key domain.OccurrenceKey) (OverrideTarget, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil {
		return OverrideTarget{}, domain.ErrInvalid
	}
	return p.repository.GetOverrideTarget(ctx, key)
}

func (p *Planning) GetOverrideHistory(ctx context.Context, key domain.OccurrenceKey) (OverrideHistory, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil {
		return OverrideHistory{}, domain.ErrInvalid
	}
	return p.repository.GetOverrideHistory(ctx, key)
}

// RestoreOverride saves the target revision's values as the next revision. The
// values come from the stored history of the same occurrence, never from the
// caller; expected is the occurrence content the person was shown.
func (p *Planning) RestoreOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision, targetRevision int64, expected domain.OccurrenceSnapshot) (domain.Override, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil || !restorableRevisions(expectedRevision, targetRevision) {
		return domain.Override{}, domain.ErrInvalid
	}
	snapshot, err := domain.RestoreOccurrenceSnapshot(expected)
	if err != nil {
		return domain.Override{}, domain.ErrInvalid
	}
	return p.repository.RestoreOverride(ctx, key, expectedRevision, targetRevision, snapshot)
}

func (p *Planning) GetRouteHistory(ctx context.Context, id uuid.UUID) (RouteHistory, error) {
	if id == uuid.Nil {
		return RouteHistory{}, domain.ErrInvalid
	}
	return p.repository.GetRouteHistory(ctx, id)
}

func (p *Planning) RestoreRoute(ctx context.Context, id uuid.UUID, expectedRevision, targetRevision int64) (domain.Route, error) {
	if id == uuid.Nil || !restorableRevisions(expectedRevision, targetRevision) {
		return domain.Route{}, domain.ErrInvalid
	}
	return p.repository.RestoreRoute(ctx, id, expectedRevision, targetRevision)
}

// AcknowledgeChange closes the unread notice of an occurrence. Repeating it for
// the same notice revision succeeds; a notice that changed since is a conflict.
func (p *Planning) AcknowledgeChange(ctx context.Context, key domain.OccurrenceKey, noticeRevision int64) error {
	if _, err := domain.NewOccurrenceKey(key); err != nil || noticeRevision < 1 {
		return domain.ErrInvalid
	}
	return p.repository.AcknowledgeChange(ctx, key, noticeRevision)
}

func restorableRevisions(expectedRevision, targetRevision int64) bool {
	return expectedRevision >= 1 && expectedRevision < math.MaxInt64 && targetRevision >= 1
}
