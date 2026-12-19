package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/planning/application"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourcepostgres "github.com/AkatukiSora/personal-os/internal/source/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// historyLimit is how many versions of one target the history keeps, the
// current one included.
const historyLimit = 10

// GetOverrideTarget reads one stored occurrence, its saved override, the usual
// origin and its unread change notice from one consistent view.
func (r *Repository) GetOverrideTarget(ctx context.Context, key domain.OccurrenceKey) (application.OverrideTarget, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return application.OverrideTarget{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	target, err := readOverrideTarget(ctx, tx, key)
	if err != nil {
		return application.OverrideTarget{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return application.OverrideTarget{}, persistenceError(err)
	}
	return target, nil
}

// GetOverrideHistory reads the target and the newest versions of its override
// from one consistent view. Any version that cannot be restored fails the read.
func (r *Repository) GetOverrideHistory(ctx context.Context, key domain.OccurrenceKey) (application.OverrideHistory, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return application.OverrideHistory{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	target, err := readOverrideTarget(ctx, tx, key)
	if err != nil {
		return application.OverrideHistory{}, err
	}
	rows, err := tx.Query(ctx, `
SELECT revision, settings::text, changed_at
FROM public.planning_settings_history
WHERE target_kind = 'override' AND source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
ORDER BY revision DESC
LIMIT $4`, key.SourceID, key.CalendarID, key.OccurrenceID, historyLimit)
	if err != nil {
		return application.OverrideHistory{}, persistenceError(err)
	}
	defer rows.Close()
	history := application.OverrideHistory{OverrideTarget: target}
	for rows.Next() {
		var revision int64
		var settings string
		var changedAt time.Time
		if err := rows.Scan(&revision, &settings, &changedAt); err != nil {
			return application.OverrideHistory{}, persistenceError(err)
		}
		version, err := decodeOverrideVersion(revision, settings, changedAt)
		if err != nil {
			return application.OverrideHistory{}, err
		}
		history.Versions = append(history.Versions, version)
	}
	if err := rows.Err(); err != nil {
		return application.OverrideHistory{}, persistenceError(err)
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return application.OverrideHistory{}, persistenceError(err)
	}
	return history, nil
}

// RestoreOverride writes the stored values of targetRevision as the next
// revision of the override. The values are read from the history of the same
// occurrence inside the transaction; the confirmed content of the new revision
// is the occurrence as it is now. Nothing changes unless every check passes.
func (r *Repository) RestoreOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision, targetRevision int64, expected domain.OccurrenceSnapshot) (domain.Override, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := lockOverrideOccurrence(ctx, tx, key, expected)
	if err != nil {
		return domain.Override{}, err
	}
	var revision int64
	err = tx.QueryRow(ctx, `
SELECT revision FROM public.planning_overrides
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
FOR UPDATE`, key.SourceID, key.CalendarID, key.OccurrenceID).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Override{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	if revision != expectedRevision {
		return domain.Override{}, domain.ErrConflict
	}
	if targetRevision == revision {
		return domain.Override{}, domain.ErrInvalid
	}
	var settings string
	var changedAt time.Time
	err = tx.QueryRow(ctx, `
SELECT settings::text, changed_at FROM public.planning_settings_history
WHERE target_kind = 'override' AND source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND revision = $4`,
		key.SourceID, key.CalendarID, key.OccurrenceID, targetRevision).Scan(&settings, &changedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Override{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	version, err := decodeOverrideVersion(targetRevision, settings, changedAt)
	if err != nil {
		return domain.Override{}, err
	}
	restored, err := updateOverrideRow(ctx, tx, key, expectedRevision, current, version.Values)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Override{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	if err := recordOverrideHistory(ctx, tx, restored); err != nil {
		return domain.Override{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Override{}, persistenceError(err)
	}
	return restored, nil
}

func (r *Repository) GetRouteHistory(ctx context.Context, id uuid.UUID) (application.RouteHistory, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return application.RouteHistory{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	route, err := scanRoute(tx.QueryRow(ctx, `
SELECT route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at
FROM public.planning_routes WHERE route_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return application.RouteHistory{}, domain.ErrNotFound
	}
	if err != nil {
		return application.RouteHistory{}, persistenceError(err)
	}
	rows, err := tx.Query(ctx, `
SELECT revision, settings::text, changed_at
FROM public.planning_settings_history
WHERE target_kind = 'route' AND route_id = $1
ORDER BY revision DESC
LIMIT $2`, id, historyLimit)
	if err != nil {
		return application.RouteHistory{}, persistenceError(err)
	}
	defer rows.Close()
	history := application.RouteHistory{Route: route}
	for rows.Next() {
		var revision int64
		var settings string
		var changedAt time.Time
		if err := rows.Scan(&revision, &settings, &changedAt); err != nil {
			return application.RouteHistory{}, persistenceError(err)
		}
		version, err := decodeRouteVersion(revision, settings, changedAt)
		if err != nil {
			return application.RouteHistory{}, err
		}
		history.Versions = append(history.Versions, version)
	}
	if err := rows.Err(); err != nil {
		return application.RouteHistory{}, persistenceError(err)
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return application.RouteHistory{}, persistenceError(err)
	}
	return history, nil
}

// RestoreRoute writes the stored values of targetRevision as the route's next
// revision. A restored identity that another route already uses is a conflict.
func (r *Repository) RestoreRoute(ctx context.Context, id uuid.UUID, expectedRevision, targetRevision int64) (domain.Route, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Route{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var revision int64
	err = tx.QueryRow(ctx, `SELECT revision FROM public.planning_routes WHERE route_id = $1 FOR UPDATE`, id).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Route{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if revision != expectedRevision {
		return domain.Route{}, domain.ErrConflict
	}
	if targetRevision == revision {
		return domain.Route{}, domain.ErrInvalid
	}
	var settings string
	var changedAt time.Time
	err = tx.QueryRow(ctx, `
SELECT settings::text, changed_at FROM public.planning_settings_history
WHERE target_kind = 'route' AND route_id = $1 AND revision = $2`, id, targetRevision).Scan(&settings, &changedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Route{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	version, err := decodeRouteVersion(targetRevision, settings, changedAt)
	if err != nil {
		return domain.Route{}, err
	}
	restored, err := updateRouteRow(ctx, tx, id, expectedRevision, version.Values)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Route{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := recordHistory(ctx, tx, "route", nil, &id, nil, restored.Revision, restored.Values); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := trimRouteHistory(ctx, tx, id); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	return restored, nil
}

// AcknowledgeChange closes the notice if it is still at noticeRevision. It
// writes nothing else: not the notice content, the occurrence, nor its
// freshness.
func (r *Repository) AcknowledgeChange(ctx context.Context, key domain.OccurrenceKey, noticeRevision int64) error {
	tag, err := r.pool.Exec(ctx, `
UPDATE public.planning_occurrence_changes
SET acknowledged_revision = notice_revision
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND notice_revision = $4`,
		key.SourceID, key.CalendarID, key.OccurrenceID, noticeRevision)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := r.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM public.planning_occurrence_changes WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3)`,
		key.SourceID, key.CalendarID, key.OccurrenceID).Scan(&exists); err != nil {
		return persistenceError(err)
	}
	if !exists {
		return domain.ErrNotFound
	}
	return domain.ErrConflict
}

func readOverrideTarget(ctx context.Context, tx pgx.Tx, key domain.OccurrenceKey) (application.OverrideTarget, error) {
	occurrence, err := sourcepostgres.ScanOccurrence(tx.QueryRow(ctx, `
SELECT `+occurrenceColumns+`
FROM public.calendar_occurrences AS occurrence
WHERE occurrence.source_id = $1 AND occurrence.calendar_id = $2 AND occurrence.occurrence_id = $3`,
		key.SourceID, key.CalendarID, key.OccurrenceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return application.OverrideTarget{}, domain.ErrNotFound
	}
	if err != nil {
		return application.OverrideTarget{}, readError(err)
	}
	target := application.OverrideTarget{Occurrence: occurrence}
	// A stored date shape that cannot be restored is shown as not savable, and
	// a write still rejects it.
	if snapshot, err := occurrenceSnapshot(occurrence.StartAt, occurrence.EndAt, occurrence.StartDate, occurrence.EndDate, occurrence.Location); err == nil {
		target.Snapshot = snapshot
		target.Savable = overrideSavable(snapshot, string(occurrence.ProviderStatus), string(occurrence.SelfResponse), occurrence.EndTimeUnspecified, time.Now().UTC())
	}
	calendarPreferences, err := readCalendarPreferences(ctx, tx)
	if err != nil {
		return application.OverrideTarget{}, readError(err)
	}
	target.DisplayTimezone = calendarPreferences.DisplayTimezone
	preferences, err := scanPreferences(tx.QueryRow(ctx, `SELECT `+preferenceColumns+` FROM public.planning_preferences WHERE singleton`))
	if errors.Is(err, pgx.ErrNoRows) {
		return application.OverrideTarget{}, domain.ErrCorrupt
	}
	if err != nil {
		return application.OverrideTarget{}, readError(err)
	}
	target.UsualOriginAlias = preferences.OriginAlias
	override, err := scanOverride(tx.QueryRow(ctx, `
SELECT `+overrideColumns+`
FROM public.planning_overrides
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, key.SourceID, key.CalendarID, key.OccurrenceID))
	switch {
	case err == nil:
		target.Override = &override
	case !errors.Is(err, pgx.ErrNoRows):
		return application.OverrideTarget{}, readError(err)
	}
	var beforeText, afterText string
	change := application.UnreadChange{}
	err = tx.QueryRow(ctx, `
SELECT before_snapshot::text, after_snapshot::text, notice_revision, acknowledged_revision, changed_at
FROM public.planning_occurrence_changes
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND notice_revision > acknowledged_revision`,
		key.SourceID, key.CalendarID, key.OccurrenceID).Scan(&beforeText, &afterText, &change.NoticeRevision, &change.AcknowledgedRevision, &change.ChangedAt)
	switch {
	case err == nil:
		if change.Before, err = calendardomain.ParseChangeSnapshot([]byte(beforeText)); err != nil {
			return application.OverrideTarget{}, readError(err)
		}
		if change.After, err = calendardomain.ParseChangeSnapshot([]byte(afterText)); err != nil {
			return application.OverrideTarget{}, readError(err)
		}
		change.ChangedAt = change.ChangedAt.UTC()
		target.Change = &change
	case !errors.Is(err, pgx.ErrNoRows):
		return application.OverrideTarget{}, readError(err)
	}
	return target, nil
}

// decodeOverrideVersion restores one stored override revision. A field a
// version predates reads as its zero value; a field it does not know, or any
// value that fails restoration, is corruption.
func decodeOverrideVersion(revision int64, settings string, changedAt time.Time) (domain.OverrideVersion, error) {
	var stored overrideSettings
	if err := decodeSettings(settings, &stored); err != nil {
		return domain.OverrideVersion{}, err
	}
	return domain.RestoreOverrideVersion(domain.OverrideVersion{Revision: revision, Values: stored.Values, Confirmed: stored.Confirmed, ChangedAt: changedAt})
}

func decodeRouteVersion(revision int64, settings string, changedAt time.Time) (domain.RouteVersion, error) {
	var stored domain.RouteValues
	if err := decodeSettings(settings, &stored); err != nil {
		return domain.RouteVersion{}, err
	}
	return domain.RestoreRouteVersion(domain.RouteVersion{Revision: revision, Values: stored, ChangedAt: changedAt})
}

func decodeSettings(settings string, into any) error {
	decoder := json.NewDecoder(strings.NewReader(settings))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return domain.ErrCorrupt
	}
	return nil
}
