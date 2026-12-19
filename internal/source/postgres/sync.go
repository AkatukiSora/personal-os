package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) BeginFetch(ctx context.Context, sourceID sourcedomain.ID, kind sourcedomain.FetchKind, calendarID string, revision, authEpoch int64, startedAt time.Time) (sourcedomain.FetchStatus, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceBeginFetch)
	if sourceID == (sourcedomain.ID{}) || revision < 1 || authEpoch < 0 || startedAt.IsZero() ||
		(kind == sourcedomain.FetchCatalog && calendarID != "") || (kind == sourcedomain.FetchEvents && calendarID == "") ||
		(kind != sourcedomain.FetchCatalog && kind != sourcedomain.FetchEvents) {
		return sourcedomain.FetchStatus{}, sourcedomain.ErrInvalidSource
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return sourcedomain.FetchStatus{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var connection string
	var enabled bool
	var currentRevision, currentEpoch int64
	if err := tx.QueryRow(ctx, `
SELECT connection_state, enabled, revision, auth_epoch
FROM public.external_sources WHERE id = $1 FOR UPDATE`, uuid.UUID(sourceID)).Scan(&connection, &enabled, &currentRevision, &currentEpoch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.FetchStatus{}, sourcedomain.ErrNotFound
		}
		return sourcedomain.FetchStatus{}, persistenceError(err)
	}
	if connection != string(sourcedomain.ConnectionConnected) || currentRevision != revision || currentEpoch != authEpoch {
		return sourcedomain.FetchStatus{}, r.conflict(ctx, staleReason(currentRevision, currentEpoch, revision, authEpoch))
	}
	if kind == sourcedomain.FetchEvents {
		var selected bool
		if err := tx.QueryRow(ctx, `
SELECT selected AND access_role <> 'freeBusyReader'
FROM public.source_calendars WHERE source_id = $1 AND calendar_id = $2`, uuid.UUID(sourceID), calendarID).Scan(&selected); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return sourcedomain.FetchStatus{}, sourcedomain.ErrNotFound
			}
			return sourcedomain.FetchStatus{}, persistenceError(err)
		}
		if !enabled || !selected {
			return sourcedomain.FetchStatus{}, r.conflict(ctx, diagnostics.ReasonRevisionConflict)
		}
	}
	status, err := scanFetchStatus(tx.QueryRow(ctx, `
INSERT INTO public.source_status
    (source_id, kind, calendar_id, generation, started_at, outcome, revision, auth_epoch)
VALUES ($1, $2, $3, 1, $4, 'running', $5, $6)
ON CONFLICT (source_id, kind, calendar_id) DO UPDATE
SET generation = source_status.generation + 1, started_at = EXCLUDED.started_at,
    completed_at = NULL, outcome = 'running', error_code = NULL,
    candidates_truncated = false, recheck_truncated = false,
    revision = EXCLUDED.revision, auth_epoch = EXCLUDED.auth_epoch
RETURNING source_id::text, kind, calendar_id, generation, started_at, completed_at,
          last_success_at, outcome, error_code, candidates_truncated, recheck_truncated,
          recheck_cursor, revision, auth_epoch`, uuid.UUID(sourceID), kind, calendarID, startedAt.UTC(), revision, authEpoch))
	if err != nil {
		return sourcedomain.FetchStatus{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return sourcedomain.FetchStatus{}, persistenceError(err)
	}
	return status, nil
}

func (r *Repository) SaveFetchStatus(ctx context.Context, status sourcedomain.FetchStatus) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceSaveFetchStatus)
	status, err := sourcedomain.RestoreFetchStatus(status)
	if err != nil {
		return err
	}
	if status.StartedAt == nil || (status.Outcome == sourcedomain.FetchRunning) != (status.CompletedAt == nil) {
		return sourcedomain.ErrInvalidSource
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var connection string
	var enabled bool
	var currentRevision, currentEpoch int64
	if err := tx.QueryRow(ctx, `
SELECT connection_state, enabled, revision, auth_epoch
FROM public.external_sources WHERE id = $1 FOR UPDATE`, uuid.UUID(status.SourceID)).Scan(&connection, &enabled, &currentRevision, &currentEpoch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.ErrNotFound
		}
		return persistenceError(err)
	}
	if connection != string(sourcedomain.ConnectionConnected) || currentRevision != status.Revision || currentEpoch != status.AuthEpoch {
		return r.conflict(ctx, staleReason(currentRevision, currentEpoch, status.Revision, status.AuthEpoch))
	}
	if status.Kind == sourcedomain.FetchEvents {
		var selected bool
		if err := tx.QueryRow(ctx, `
SELECT selected AND access_role <> 'freeBusyReader'
FROM public.source_calendars WHERE source_id = $1 AND calendar_id = $2`, uuid.UUID(status.SourceID), status.CalendarID).Scan(&selected); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return r.conflict(ctx, diagnostics.ReasonRevisionConflict)
			}
			return persistenceError(err)
		}
		if !enabled || !selected {
			return r.conflict(ctx, diagnostics.ReasonRevisionConflict)
		}
	}
	tag, err := tx.Exec(ctx, `
UPDATE public.source_status AS status
SET started_at = $5, completed_at = $6,
    last_success_at = CASE WHEN $7 = 'success' THEN COALESCE($8::timestamptz, $6::timestamptz) ELSE status.last_success_at END,
    outcome = $7, error_code = $9, candidates_truncated = $10,
    recheck_truncated = $11, recheck_cursor = $12
WHERE status.source_id = $1 AND status.kind = $2 AND status.calendar_id = $3 AND status.generation = $4
AND status.revision = $13 AND status.auth_epoch = $14`,
		uuid.UUID(status.SourceID), status.Kind, status.CalendarID, status.Generation,
		status.StartedAt, status.CompletedAt, status.Outcome, status.LastSuccessAt, status.Error,
		status.CandidatesTruncated, status.RecheckTruncated, status.RecheckCursor,
		status.Revision, status.AuthEpoch)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) SaveOccurrence(ctx context.Context, occurrence calendardomain.Occurrence, revision, authEpoch, generation int64) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceSaveOccurrence)
	occurrence, err := calendardomain.RestoreOccurrence(occurrence)
	if err != nil {
		return err
	}
	if revision < 1 || authEpoch < 0 || generation < 1 || occurrence.LastGeneration != generation {
		return sourcedomain.ErrConflict
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var connection string
	var enabled bool
	var currentRevision, currentEpoch int64
	if err := tx.QueryRow(ctx, `
SELECT connection_state, enabled, revision, auth_epoch
FROM public.external_sources WHERE id = $1 FOR UPDATE`, occurrence.SourceID).Scan(&connection, &enabled, &currentRevision, &currentEpoch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.ErrNotFound
		}
		return persistenceError(err)
	}
	if connection != string(sourcedomain.ConnectionConnected) || !enabled || currentRevision != revision || currentEpoch != authEpoch {
		return r.conflict(ctx, staleReason(currentRevision, currentEpoch, revision, authEpoch))
	}
	var selected bool
	if err := tx.QueryRow(ctx, `
SELECT selected AND access_role <> 'freeBusyReader'
FROM public.source_calendars WHERE source_id = $1 AND calendar_id = $2`, occurrence.SourceID, occurrence.CalendarID).Scan(&selected); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.ErrNotFound
		}
		return persistenceError(err)
	}
	if !selected {
		return r.conflict(ctx, diagnostics.ReasonRevisionConflict)
	}
	var currentGeneration int64
	if err := tx.QueryRow(ctx, `
SELECT generation FROM public.source_status
WHERE source_id = $1 AND kind = 'events' AND calendar_id = $2
  AND revision = $3 AND auth_epoch = $4`, occurrence.SourceID, occurrence.CalendarID, revision, authEpoch).Scan(&currentGeneration); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
		}
		return persistenceError(err)
	}
	if currentGeneration != generation {
		return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
	}
	// Lock the stored occurrence before the upsert so the before/after
	// comparison and the notice write see one consistent row.
	var beforeStart, beforeEnd *time.Time
	var beforeStartDate, beforeEndDate, beforeLocation *string
	var beforeLookup string
	hadBefore := true
	if err := tx.QueryRow(ctx, `
SELECT start_at, end_at, start_date::text, end_date::text, location, lookup_state
FROM public.calendar_occurrences
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
FOR UPDATE`, occurrence.SourceID, occurrence.CalendarID, occurrence.OccurrenceID).Scan(
		&beforeStart, &beforeEnd, &beforeStartDate, &beforeEndDate, &beforeLocation, &beforeLookup); errors.Is(err, pgx.ErrNoRows) {
		hadBefore = false
	} else if err != nil {
		return persistenceError(err)
	}
	now := time.Now().UTC()
	occurrence.LastAttemptAt = &now
	if occurrence.LookupState == calendardomain.LookupFound {
		occurrence.ConfirmedAt = &now
		occurrence.LastConfirmedAt = &now
		occurrence.LastConfirmedGeneration = &generation
	} else {
		occurrence.ConfirmedAt = nil
		occurrence.LastConfirmedAt = nil
		occurrence.LastConfirmedGeneration = nil
	}
	recurrence := occurrence.Recurrence
	if recurrence == nil {
		recurrence = []string{}
	}
	var storedStatus string
	var afterStart, afterEnd *time.Time
	var afterStartDate, afterEndDate, afterLocation *string
	err = tx.QueryRow(ctx, `
INSERT INTO public.calendar_occurrences (
    source_id, calendar_id, occurrence_id, recurring_event_id, summary, location, time_zone,
    start_at, end_at, start_date, end_date, original_start_at, original_start_date,
    provider_status, provider_updated_at, end_time_unspecified, recurrence, attendees_omitted,
    self_response, confirmed_at, last_confirmed_at, last_attempt_at,
    last_confirmed_generation, last_generation, lookup_state, error_code
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16,
    $17, $18, $19, $20, $21, $22, $23, $24, $25, $26
)
ON CONFLICT (source_id, calendar_id, occurrence_id) DO UPDATE SET
    recurring_event_id = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.recurring_event_id ELSE EXCLUDED.recurring_event_id END,
    summary = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.summary ELSE EXCLUDED.summary END,
    location = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.location ELSE EXCLUDED.location END,
    time_zone = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.time_zone ELSE EXCLUDED.time_zone END,
    start_at = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.start_at ELSE EXCLUDED.start_at END,
    end_at = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.end_at ELSE EXCLUDED.end_at END,
    start_date = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.start_date ELSE EXCLUDED.start_date END,
    end_date = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.end_date ELSE EXCLUDED.end_date END,
    original_start_at = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.original_start_at ELSE EXCLUDED.original_start_at END,
    original_start_date = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.original_start_date ELSE EXCLUDED.original_start_date END,
    provider_status = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.provider_status ELSE EXCLUDED.provider_status END,
    provider_updated_at = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL AND EXCLUDED.provider_updated_at IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.provider_updated_at ELSE EXCLUDED.provider_updated_at END,
    end_time_unspecified = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.end_time_unspecified ELSE EXCLUDED.end_time_unspecified END,
    recurrence = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.recurrence ELSE EXCLUDED.recurrence END,
    attendees_omitted = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.attendees_omitted ELSE EXCLUDED.attendees_omitted END,
    self_response = CASE WHEN EXCLUDED.lookup_state = 'unknown' OR (EXCLUDED.provider_status = 'cancelled' AND EXCLUDED.start_at IS NULL AND EXCLUDED.end_at IS NULL AND EXCLUDED.start_date IS NULL AND EXCLUDED.end_date IS NULL) OR
        (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN calendar_occurrences.self_response ELSE EXCLUDED.self_response END,
    confirmed_at = CASE WHEN EXCLUDED.lookup_state = 'found' AND NOT (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN COALESCE(calendar_occurrences.confirmed_at, EXCLUDED.confirmed_at) ELSE calendar_occurrences.confirmed_at END,
    last_confirmed_at = CASE WHEN EXCLUDED.lookup_state = 'found' AND NOT (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN EXCLUDED.last_confirmed_at ELSE calendar_occurrences.last_confirmed_at END,
    last_attempt_at = EXCLUDED.last_attempt_at,
    last_confirmed_generation = CASE WHEN EXCLUDED.lookup_state = 'found' AND NOT (EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at) THEN EXCLUDED.last_confirmed_generation ELSE calendar_occurrences.last_confirmed_generation END,
    last_generation = EXCLUDED.last_generation,
    lookup_state = CASE WHEN EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at THEN 'unknown' ELSE EXCLUDED.lookup_state END,
    error_code = CASE WHEN EXCLUDED.provider_updated_at IS NOT NULL AND calendar_occurrences.provider_updated_at IS NOT NULL AND EXCLUDED.provider_updated_at < calendar_occurrences.provider_updated_at THEN 'invalid' ELSE EXCLUDED.error_code END
WHERE calendar_occurrences.last_generation <= EXCLUDED.last_generation
RETURNING provider_status, start_at, end_at, start_date::text, end_date::text, location`,
		occurrence.SourceID, occurrence.CalendarID, occurrence.OccurrenceID, occurrence.RecurringEventID,
		occurrence.Summary, occurrence.Location, occurrence.TimeZone, occurrence.StartAt, occurrence.EndAt,
		occurrence.StartDate, occurrence.EndDate, occurrence.OriginalStartAt, occurrence.OriginalStartDate,
		occurrence.ProviderStatus, occurrence.ProviderUpdatedAt, occurrence.EndTimeUnspecified, recurrence,
		occurrence.AttendeesOmitted, occurrence.SelfResponse, occurrence.ConfirmedAt, occurrence.LastConfirmedAt,
		occurrence.LastAttemptAt, occurrence.LastConfirmedGeneration, occurrence.LastGeneration,
		occurrence.LookupState, occurrence.Error).Scan(&storedStatus, &afterStart, &afterEnd, &afterStartDate, &afterEndDate, &afterLocation)
	// No returned row means a newer stored generation left the row untouched, so there is nothing to compare.
	stored := !errors.Is(err, pgx.ErrNoRows)
	if err != nil && stored {
		return persistenceError(err)
	}
	// Compare what was stored before and after, not what the response carried:
	// unknown or older responses keep the stored values and so make no notice,
	// and a cancellation row is left to the existing cancelled display. A row
	// that was only an unknown placeholder has no earlier content, so its first
	// real value is not a change.
	if stored && hadBefore && storedStatus != string(calendardomain.ProviderCancelled) {
		before := calendardomain.NewChangeSnapshot(beforeStart, beforeEnd, beforeStartDate, beforeEndDate, beforeLocation)
		after := calendardomain.NewChangeSnapshot(afterStart, afterEnd, afterStartDate, afterEndDate, afterLocation)
		placeholder := before.Kind == calendardomain.ChangeMissing && beforeLookup == string(calendardomain.LookupUnknown)
		if !placeholder && !calendardomain.SameChangeSnapshot(before, after) {
			beforeJSON, err := json.Marshal(before)
			if err != nil {
				return err
			}
			afterJSON, err := json.Marshal(after)
			if err != nil {
				return err
			}
			// The first unread "before" is kept while unread; after an acknowledgement
			// this change's "before" replaces it. The revision always advances, so
			// A to B to A stays unread. A failure here rolls the occurrence update back.
			if _, err := tx.Exec(ctx, `
INSERT INTO public.planning_occurrence_changes AS existing
    (source_id, calendar_id, occurrence_id, before_snapshot, after_snapshot, notice_revision, acknowledged_revision, changed_at)
VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, 1, 0, now())
ON CONFLICT (source_id, calendar_id, occurrence_id) DO UPDATE SET
    before_snapshot = CASE WHEN existing.notice_revision > existing.acknowledged_revision
                           THEN existing.before_snapshot ELSE EXCLUDED.before_snapshot END,
    after_snapshot = EXCLUDED.after_snapshot,
    notice_revision = existing.notice_revision + 1,
    changed_at = EXCLUDED.changed_at`,
				occurrence.SourceID, occurrence.CalendarID, occurrence.OccurrenceID, string(beforeJSON), string(afterJSON)); err != nil {
				return persistenceError(err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) GetOccurrence(ctx context.Context, sourceID uuid.UUID, calendarID, occurrenceID string) (calendardomain.Occurrence, error) {
	occurrence, err := scanOccurrence(r.pool.QueryRow(ctx, `
SELECT source_id::text, calendar_id, occurrence_id, recurring_event_id, summary, location, time_zone,
       start_at, end_at, start_date::text, end_date::text, original_start_at, original_start_date::text,
       provider_status, provider_updated_at, end_time_unspecified, recurrence, attendees_omitted,
       self_response, confirmed_at, last_confirmed_at, last_attempt_at, last_confirmed_generation,
       last_generation, lookup_state, error_code
FROM public.calendar_occurrences
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceID, calendarID, occurrenceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return calendardomain.Occurrence{}, sourcedomain.ErrNotFound
	}
	if err != nil {
		return calendardomain.Occurrence{}, persistenceError(err)
	}
	return occurrence, nil
}

func (r *Repository) CheckFetch(ctx context.Context, sourceID sourcedomain.ID, kind sourcedomain.FetchKind, calendarID string, revision, authEpoch, generation int64) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceCheckFetch)
	if sourceID == (sourcedomain.ID{}) || revision < 1 || authEpoch < 0 || generation < 1 ||
		(kind == sourcedomain.FetchCatalog && calendarID != "") || (kind == sourcedomain.FetchEvents && calendarID == "") ||
		(kind != sourcedomain.FetchCatalog && kind != sourcedomain.FetchEvents) {
		return sourcedomain.ErrInvalidSource
	}
	var connection string
	var enabled bool
	var currentRevision, currentEpoch, currentGeneration int64
	var selected bool
	err := r.pool.QueryRow(ctx, `
SELECT source.connection_state, source.enabled, source.revision, source.auth_epoch,
       status.generation, COALESCE(calendar.selected AND calendar.access_role <> 'freeBusyReader', false)
FROM public.external_sources AS source
JOIN public.source_status AS status
  ON status.source_id = source.id AND status.kind = $2 AND status.calendar_id = $3
LEFT JOIN public.source_calendars AS calendar
  ON calendar.source_id = source.id AND calendar.calendar_id = $3
WHERE source.id = $1`, uuid.UUID(sourceID), kind, calendarID).Scan(
		&connection, &enabled, &currentRevision, &currentEpoch, &currentGeneration, &selected)
	if errors.Is(err, pgx.ErrNoRows) {
		// BeginFetch stored the status row before this check, and the row is
		// removed only with its source, so no row means the source was deleted.
		return r.conflict(ctx, diagnostics.ReasonSourceNotFound)
	}
	if err != nil {
		return persistenceError(err)
	}
	if connection != string(sourcedomain.ConnectionConnected) || currentRevision != revision || currentEpoch != authEpoch {
		return r.conflict(ctx, staleReason(currentRevision, currentEpoch, revision, authEpoch))
	}
	if currentGeneration != generation {
		return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
	}
	if kind == sourcedomain.FetchEvents && (!enabled || !selected) {
		return r.conflict(ctx, diagnostics.ReasonRevisionConflict)
	}
	return nil
}

func (r *Repository) SaveCatalogProgress(ctx context.Context, sourceID sourcedomain.ID, revision, authEpoch, generation int64, pageToken *string, sweepStartedAt, sweepEndedAt *time.Time) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceSaveCatalogProgress)
	if sourceID == (sourcedomain.ID{}) || revision < 1 || authEpoch < 0 || generation < 1 ||
		pageToken != nil && (len(*pageToken) == 0 || len(*pageToken) > 8192) ||
		sweepStartedAt != nil && sweepStartedAt.IsZero() || sweepEndedAt != nil && sweepEndedAt.IsZero() ||
		sweepStartedAt != nil && sweepEndedAt != nil && sweepEndedAt.Before(*sweepStartedAt) {
		return sourcedomain.ErrInvalidSource
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var connection string
	var currentRevision, currentEpoch int64
	if err := tx.QueryRow(ctx, `
SELECT connection_state, revision, auth_epoch FROM public.external_sources WHERE id = $1 FOR UPDATE`, uuid.UUID(sourceID)).Scan(
		&connection, &currentRevision, &currentEpoch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.ErrNotFound
		}
		return persistenceError(err)
	}
	if connection != string(sourcedomain.ConnectionConnected) || currentRevision != revision || currentEpoch != authEpoch {
		return r.conflict(ctx, staleReason(currentRevision, currentEpoch, revision, authEpoch))
	}
	var currentGeneration int64
	if err := tx.QueryRow(ctx, `
SELECT generation FROM public.source_status
WHERE source_id = $1 AND kind = 'catalog' AND calendar_id = '' AND revision = $2 AND auth_epoch = $3`,
		uuid.UUID(sourceID), revision, authEpoch).Scan(&currentGeneration); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
		}
		return persistenceError(err)
	}
	if currentGeneration != generation {
		return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
	}
	_, err = tx.Exec(ctx, `
UPDATE public.external_sources
SET catalog_page_token = $4, catalog_sweep_started_at = $5,
    catalog_sweep_ended_at = $6, updated_at = now()
WHERE id = $1 AND revision = $2 AND auth_epoch = $3`,
		uuid.UUID(sourceID), revision, authEpoch, pageToken, sweepStartedAt, sweepEndedAt)
	if err != nil {
		return persistenceError(err)
	}
	if sweepEndedAt != nil && sweepStartedAt != nil {
		_, err = tx.Exec(ctx, `
UPDATE public.source_calendars
SET last_full_sweep_at = $3
WHERE source_id = $1 AND catalog_seen_at >= $2`, uuid.UUID(sourceID), sweepStartedAt, sweepEndedAt)
		if err != nil {
			return persistenceError(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) ListCalendars(ctx context.Context, sourceID uuid.UUID, after *string, limit int, selectedOnly bool) ([]calendardomain.Calendar, bool, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceListCalendars)
	if sourceID == uuid.Nil || limit < 1 || limit > 20 || after != nil && (*after == "" || len(*after) > 2048 || !utf8.ValidString(*after)) {
		return nil, false, calendardomain.ErrCorruptCalendar
	}
	rows, err := r.pool.Query(ctx, `
SELECT source_id, calendar_id, name, time_zone, access_role, selected,
       catalog_seen_at, last_full_sweep_at, last_seen_generation
FROM public.source_calendars
WHERE source_id = $1 AND ($2::text IS NULL OR calendar_id > $2)
  AND (NOT $3::boolean OR (selected AND access_role <> 'freeBusyReader'))
ORDER BY calendar_id
LIMIT $4`, sourceID, after, selectedOnly, limit+1)
	if err != nil {
		return nil, false, persistenceError(err)
	}
	defer rows.Close()
	calendars := make([]calendardomain.Calendar, 0, limit+1)
	for rows.Next() {
		var calendar calendardomain.Calendar
		if err := rows.Scan(&calendar.SourceID, &calendar.ID, &calendar.Name, &calendar.TimeZone, &calendar.AccessRole,
			&calendar.Selected, &calendar.CatalogSeenAt, &calendar.LastFullSweepAt, &calendar.LastSeenGeneration); err != nil {
			return nil, false, persistenceError(err)
		}
		calendar, err = calendardomain.RestoreCalendar(calendar)
		if err != nil {
			return nil, false, ErrCorruptData
		}
		calendars = append(calendars, calendar)
	}
	if err := rows.Err(); err != nil {
		return nil, false, persistenceError(err)
	}
	hasMore := len(calendars) > limit
	if hasMore {
		calendars = calendars[:limit]
	}
	return calendars, hasMore, nil
}

func (r *Repository) SetCalendarCursor(ctx context.Context, sourceID sourcedomain.ID, revision, authEpoch int64, cursor *string) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceSetCalendarCursor)
	if sourceID == (sourcedomain.ID{}) || revision < 1 || authEpoch < 0 || cursor != nil && (*cursor == "" || len(*cursor) > 2048 || !utf8.ValidString(*cursor)) {
		return sourcedomain.ErrInvalidSource
	}
	tag, err := r.pool.Exec(ctx, `
UPDATE public.external_sources
SET calendar_cursor = $4, updated_at = now()
WHERE id = $1 AND connection_state = 'connected' AND revision = $2 AND auth_epoch = $3`,
		uuid.UUID(sourceID), revision, authEpoch, cursor)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return classifySourceRevision(ctx, r, sourceID)
	}
	return nil
}

func (r *Repository) ListOccurrenceIDs(ctx context.Context, sourceID uuid.UUID, calendarID string, after *string, limit int, now time.Time) ([]string, bool, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceListOccurrenceIDs)
	if sourceID == uuid.Nil || calendarID == "" || len(calendarID) > 2048 || !utf8.ValidString(calendarID) ||
		limit < 1 || limit > 21 || after != nil && (*after == "" || len(*after) > 1024 || !utf8.ValidString(*after)) || now.IsZero() {
		return nil, false, calendardomain.ErrCorruptCalendar
	}
	rows, err := r.pool.Query(ctx, `
SELECT occurrence.occurrence_id
FROM public.calendar_occurrences AS occurrence
JOIN public.source_calendars AS calendar
  ON calendar.source_id = occurrence.source_id AND calendar.calendar_id = occurrence.calendar_id
WHERE occurrence.source_id = $1 AND occurrence.calendar_id = $2
  AND occurrence.provider_status <> 'cancelled'
  AND (occurrence.end_at > $4 OR occurrence.end_date > (($4::timestamptz AT TIME ZONE COALESCE(calendar.time_zone, 'Etc/UTC'))::date))
ORDER BY CASE WHEN $3::text IS NULL THEN false ELSE occurrence.occurrence_id > $3 END DESC,
         occurrence.occurrence_id
LIMIT $5`, sourceID, calendarID, after, now.UTC(), limit+1)
	if err != nil {
		return nil, false, persistenceError(err)
	}
	defer rows.Close()
	ids := make([]string, 0, limit+1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, false, persistenceError(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, false, persistenceError(err)
	}
	hasMore := len(ids) > limit
	if hasMore {
		ids = ids[:limit]
	}
	return ids, hasMore, nil
}

func scanFetchStatus(row pgx.Row) (sourcedomain.FetchStatus, error) {
	var sourceText, kind, calendarID, outcome string
	var generation, revision, authEpoch int64
	var startedAt, completedAt, lastSuccessAt *time.Time
	var errorText, cursor *string
	var candidatesTruncated, recheckTruncated bool
	if err := row.Scan(&sourceText, &kind, &calendarID, &generation, &startedAt, &completedAt,
		&lastSuccessAt, &outcome, &errorText, &candidatesTruncated, &recheckTruncated,
		&cursor, &revision, &authEpoch); err != nil {
		return sourcedomain.FetchStatus{}, err
	}
	sourceID, err := uuid.Parse(sourceText)
	if err != nil {
		return sourcedomain.FetchStatus{}, ErrCorruptData
	}
	var fetchError *sourcedomain.FetchError
	if errorText != nil {
		value := sourcedomain.FetchError(*errorText)
		fetchError = &value
	}
	status, err := sourcedomain.RestoreFetchStatus(sourcedomain.FetchStatus{
		SourceID: sourcedomain.ID(sourceID), Kind: sourcedomain.FetchKind(kind), CalendarID: calendarID,
		Generation: generation, StartedAt: startedAt, CompletedAt: completedAt, LastSuccessAt: lastSuccessAt,
		Outcome: sourcedomain.FetchOutcome(outcome), Error: fetchError, CandidatesTruncated: candidatesTruncated,
		RecheckTruncated: recheckTruncated, RecheckCursor: cursor, Revision: revision, AuthEpoch: authEpoch,
	})
	if err != nil {
		return sourcedomain.FetchStatus{}, ErrCorruptData
	}
	return status, nil
}

func scanOccurrence(row pgx.Row) (calendardomain.Occurrence, error) {
	return scanOccurrenceWith(row)
}

// ScanOccurrence restores one calendar_occurrences row for readers outside this
// package. The caller's SELECT must list the stored columns in the order used
// here, followed by the extra columns it passes as destinations.
func ScanOccurrence(row pgx.Row, extra ...any) (calendardomain.Occurrence, error) {
	return scanOccurrenceWith(row, extra...)
}

func scanOccurrenceWith(row pgx.Row, extra ...any) (calendardomain.Occurrence, error) {
	var sourceText, calendarID, occurrenceID, providerStatus, selfResponse, lookupState string
	var recurringEventID, summary, location, timezone *string
	var startAt, endAt, originalStartAt, providerUpdatedAt *time.Time
	var startDate, endDate, originalStartDate *string
	var endTimeUnspecified, attendeesOmitted bool
	var recurrence []string
	var confirmedAt, lastConfirmedAt, lastAttemptAt *time.Time
	var lastConfirmedGeneration *int64
	var lastGeneration int64
	var errorText *string
	destinations := []any{
		&sourceText, &calendarID, &occurrenceID, &recurringEventID, &summary, &location, &timezone,
		&startAt, &endAt, &startDate, &endDate, &originalStartAt, &originalStartDate, &providerStatus,
		&providerUpdatedAt, &endTimeUnspecified, &recurrence, &attendeesOmitted, &selfResponse,
		&confirmedAt, &lastConfirmedAt, &lastAttemptAt, &lastConfirmedGeneration, &lastGeneration,
		&lookupState, &errorText,
	}
	destinations = append(destinations, extra...)
	if err := row.Scan(destinations...); err != nil {
		return calendardomain.Occurrence{}, err
	}
	sourceID, err := uuid.Parse(sourceText)
	if err != nil {
		return calendardomain.Occurrence{}, ErrCorruptData
	}
	var errorCode *calendardomain.ErrorCode
	if errorText != nil {
		value := calendardomain.ErrorCode(*errorText)
		errorCode = &value
	}
	occurrence, err := calendardomain.RestoreOccurrence(calendardomain.Occurrence{
		SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID,
		RecurringEventID: recurringEventID, Summary: summary, Location: location, TimeZone: timezone,
		StartAt: startAt, EndAt: endAt, StartDate: startDate, EndDate: endDate,
		OriginalStartAt: originalStartAt, OriginalStartDate: originalStartDate,
		ProviderStatus: calendardomain.ProviderStatus(providerStatus), ProviderUpdatedAt: providerUpdatedAt,
		EndTimeUnspecified: endTimeUnspecified, Recurrence: recurrence, AttendeesOmitted: attendeesOmitted,
		SelfResponse: calendardomain.SelfResponse(selfResponse), ConfirmedAt: confirmedAt,
		LastConfirmedAt: lastConfirmedAt, LastAttemptAt: lastAttemptAt,
		LastConfirmedGeneration: lastConfirmedGeneration, LastGeneration: lastGeneration,
		LookupState: calendardomain.LookupState(lookupState), Error: errorCode,
	})
	if err != nil {
		return calendardomain.Occurrence{}, ErrCorruptData
	}
	return occurrence, nil
}
