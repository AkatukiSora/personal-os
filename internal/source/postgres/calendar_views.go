package postgres

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var _ sourceapplication.CalendarScreensRepository = (*Repository)(nil)

func (r *Repository) SaveCalendarPage(ctx context.Context, sourceID sourcedomain.ID, after *string, expectedPageIDs, selected []string, expectedRevision int64) error {
	if sourceID == (sourcedomain.ID{}) || expectedRevision < 1 || after != nil && (*after == "" || len(*after) > 2048 || !utf8.ValidString(*after)) || len(expectedPageIDs) == 0 || len(expectedPageIDs) > 20 || len(selected) > 20 {
		return sourcedomain.ErrInvalidSource
	}
	expectedPage := make(map[string]struct{}, len(expectedPageIDs))
	for _, id := range expectedPageIDs {
		if id == "" || len(id) > 2048 || !utf8.ValidString(id) {
			return sourcedomain.ErrInvalidSource
		}
		if _, exists := expectedPage[id]; exists {
			return sourcedomain.ErrInvalidSource
		}
		expectedPage[id] = struct{}{}
	}
	selectedIDs := make(map[string]struct{}, len(selected))
	for _, id := range selected {
		if id == "" || len(id) > 2048 || !utf8.ValidString(id) {
			return sourcedomain.ErrInvalidSource
		}
		if _, exists := selectedIDs[id]; exists {
			return sourcedomain.ErrInvalidSource
		}
		selectedIDs[id] = struct{}{}
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var revision int64
	var connection string
	if err := tx.QueryRow(ctx, `SELECT revision, connection_state FROM public.external_sources WHERE id = $1 FOR UPDATE`, uuid.UUID(sourceID)).Scan(&revision, &connection); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.ErrNotFound
		}
		return persistenceError(err)
	}
	if revision != expectedRevision || connection != string(sourcedomain.ConnectionConnected) {
		return sourcedomain.ErrConflict
	}
	rows, err := tx.Query(ctx, `
SELECT calendar.calendar_id, calendar.access_role, calendar.selected,
       calendar.catalog_seen_at, calendar.last_full_sweep_at,
       source.catalog_sweep_started_at, source.catalog_sweep_ended_at
FROM public.source_calendars AS calendar
JOIN public.external_sources AS source ON source.id = calendar.source_id
WHERE calendar.source_id = $1 AND ($2::text IS NULL OR calendar.calendar_id > $2)
ORDER BY calendar.calendar_id
LIMIT 21`, uuid.UUID(sourceID), after)
	if err != nil {
		return persistenceError(err)
	}
	type calendarChoice struct {
		id                                         string
		role                                       string
		selected                                   bool
		catalogSeenAt, lastFullSweepAt             *time.Time
		catalogSweepStartedAt, catalogSweepEndedAt *time.Time
	}
	page := make([]calendarChoice, 0, 21)
	for rows.Next() {
		var item calendarChoice
		if err := rows.Scan(&item.id, &item.role, &item.selected, &item.catalogSeenAt, &item.lastFullSweepAt,
			&item.catalogSweepStartedAt, &item.catalogSweepEndedAt); err != nil {
			rows.Close()
			return persistenceError(err)
		}
		page = append(page, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return persistenceError(err)
	}
	rows.Close()
	if len(page) > 20 {
		page = page[:20]
	}
	if len(page) == 0 || len(page) != len(expectedPageIDs) {
		return sourcedomain.ErrConflict
	}
	pageIDs := make([]string, 0, len(page))
	pageSelections := make([]string, 0, len(selectedIDs))
	for index, item := range page {
		if item.id != expectedPageIDs[index] {
			return sourcedomain.ErrConflict
		}
		pageIDs = append(pageIDs, item.id)
		if _, ok := selectedIDs[item.id]; ok {
			if item.role == string(calendardomain.RoleFreeBusyReader) ||
				!item.selected && !calendardomain.ConfirmedInCatalog(calendardomain.Calendar{
					CatalogSeenAt: item.catalogSeenAt, LastFullSweepAt: item.lastFullSweepAt,
				}, item.catalogSweepStartedAt, item.catalogSweepEndedAt) {
				return sourcedomain.ErrInvalidSource
			}
			pageSelections = append(pageSelections, item.id)
		}
	}
	if len(pageSelections) != len(selectedIDs) {
		return sourcedomain.ErrInvalidSource
	}
	if _, err := tx.Exec(ctx, `
UPDATE public.source_calendars
SET selected = calendar_id = ANY($3::text[])
WHERE source_id = $1 AND calendar_id = ANY($2::text[])`, uuid.UUID(sourceID), pageIDs, pageSelections); err != nil {
		return persistenceError(err)
	}
	if _, err := tx.Exec(ctx, `
UPDATE public.external_sources SET revision = revision + 1, updated_at = now()
WHERE id = $1 AND revision = $2`, uuid.UUID(sourceID), expectedRevision); err != nil {
		return persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) GetCalendarOverview(ctx context.Context, now time.Time) (sourceapplication.CalendarOverview, error) {
	if now.IsZero() {
		return sourceapplication.CalendarOverview{}, calendardomain.ErrCorruptCalendar
	}
	preferences, err := r.GetPreferences(ctx)
	if err != nil {
		return sourceapplication.CalendarOverview{}, err
	}
	statuses, err := r.listCalendarFetchStates(ctx)
	if err != nil {
		return sourceapplication.CalendarOverview{}, err
	}
	occurrences, more, err := r.listUpcomingOccurrences(ctx, now.UTC(), preferences.DisplayTimezone)
	if err != nil {
		return sourceapplication.CalendarOverview{}, err
	}
	return sourceapplication.CalendarOverview{Preferences: preferences, Statuses: statuses, Occurrences: occurrences, More: more}, nil
}

func (r *Repository) listCalendarFetchStates(ctx context.Context) ([]sourceapplication.CalendarFetchState, error) {
	rows, err := r.pool.Query(ctx, `
SELECT source.id::text, source.label, source.connection_state, source.enabled,
       'catalog'::text, ''::text, NULL::text,
       COALESCE(status.generation, 0), COALESCE(status.outcome, 'never'), status.error_code,
       status.started_at, status.completed_at, status.last_success_at,
       source.catalog_page_token IS NULL AND source.catalog_sweep_ended_at IS NOT NULL,
       COALESCE(status.candidates_truncated, false), COALESCE(status.recheck_truncated, false),
       source.revision, source.auth_epoch, source.revision
FROM public.external_sources AS source
LEFT JOIN public.source_status AS status
  ON status.source_id = source.id AND status.kind = 'catalog' AND status.calendar_id = ''
UNION ALL
SELECT source.id::text, source.label, source.connection_state, source.enabled,
       'events'::text, calendar.calendar_id, calendar.name,
       COALESCE(status.generation, 0), COALESCE(status.outcome, 'never'), status.error_code,
       status.started_at, status.completed_at, status.last_success_at,
       false, COALESCE(status.candidates_truncated, false), COALESCE(status.recheck_truncated, false),
       COALESCE(status.revision, source.revision), COALESCE(status.auth_epoch, source.auth_epoch), source.revision
FROM public.source_calendars AS calendar
JOIN public.external_sources AS source ON source.id = calendar.source_id
LEFT JOIN public.source_status AS status
  ON status.source_id = calendar.source_id AND status.kind = 'events' AND status.calendar_id = calendar.calendar_id
WHERE calendar.selected
ORDER BY 1, 5, 6`)
	if err != nil {
		return nil, persistenceError(err)
	}
	defer rows.Close()
	states := make([]sourceapplication.CalendarFetchState, 0)
	for rows.Next() {
		var sourceText, label, connection, kind, calendarID, outcome string
		var calendarName, errorText *string
		var enabled, catalogComplete, candidatesTruncated, recheckTruncated bool
		var generation, revision, authEpoch, sourceRevision int64
		var startedAt, completedAt, lastSuccessAt *time.Time
		if err := rows.Scan(&sourceText, &label, &connection, &enabled, &kind, &calendarID, &calendarName,
			&generation, &outcome, &errorText, &startedAt, &completedAt, &lastSuccessAt,
			&catalogComplete, &candidatesTruncated, &recheckTruncated, &revision, &authEpoch, &sourceRevision); err != nil {
			return nil, persistenceError(err)
		}
		sourceUUID, err := uuid.Parse(sourceText)
		if err != nil {
			return nil, ErrCorruptData
		}
		var fetchError *sourcedomain.FetchError
		if errorText != nil {
			value := sourcedomain.FetchError(*errorText)
			fetchError = &value
		}
		status, err := sourcedomain.RestoreFetchStatus(sourcedomain.FetchStatus{
			SourceID: sourcedomain.ID(sourceUUID), Kind: sourcedomain.FetchKind(kind), CalendarID: calendarID,
			Generation: generation, StartedAt: startedAt, CompletedAt: completedAt, LastSuccessAt: lastSuccessAt,
			Outcome: sourcedomain.FetchOutcome(outcome), Error: fetchError,
			CandidatesTruncated: candidatesTruncated, RecheckTruncated: recheckTruncated,
			Revision: revision, AuthEpoch: authEpoch,
		})
		if err != nil {
			return nil, ErrCorruptData
		}
		states = append(states, sourceapplication.CalendarFetchState{
			SourceID: sourceUUID, SourceRevision: sourceRevision, SourceLabel: label,
			Connection: sourcedomain.ConnectionState(connection), Enabled: enabled,
			Kind: status.Kind, CalendarID: calendarID, CalendarName: calendarName, Generation: status.Generation, Outcome: status.Outcome,
			Error: status.Error, StartedAt: status.StartedAt, CompletedAt: status.CompletedAt,
			LastSuccessAt: status.LastSuccessAt, CatalogComplete: catalogComplete,
			CandidatesTruncated: status.CandidatesTruncated, RecheckTruncated: status.RecheckTruncated,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, persistenceError(err)
	}
	return states, nil
}

func (r *Repository) listUpcomingOccurrences(ctx context.Context, now time.Time, displayTimezone string) ([]sourceapplication.CalendarOccurrence, bool, error) {
	rows, err := r.pool.Query(ctx, `
SELECT occurrence.source_id::text, occurrence.calendar_id, occurrence.occurrence_id,
       occurrence.recurring_event_id, occurrence.summary, occurrence.location, occurrence.time_zone,
       occurrence.start_at, occurrence.end_at, occurrence.start_date::text, occurrence.end_date::text,
       occurrence.original_start_at, occurrence.original_start_date::text, occurrence.provider_status,
       occurrence.provider_updated_at, occurrence.end_time_unspecified, occurrence.recurrence,
       occurrence.attendees_omitted, occurrence.self_response, occurrence.confirmed_at,
       occurrence.last_confirmed_at, occurrence.last_attempt_at, occurrence.last_confirmed_generation,
       occurrence.last_generation, occurrence.lookup_state, occurrence.error_code,
       source.label, calendar.name, source.connection_state, source.enabled,
       COALESCE(status.generation, 0), COALESCE(status.outcome, 'never'), status.error_code,
       status.started_at, status.completed_at, status.last_success_at,
       COALESCE(status.candidates_truncated, false), COALESCE(status.recheck_truncated, false),
       COALESCE(status.revision, source.revision), COALESCE(status.auth_epoch, source.auth_epoch)
FROM public.calendar_occurrences AS occurrence
JOIN public.source_calendars AS calendar
  ON calendar.source_id = occurrence.source_id AND calendar.calendar_id = occurrence.calendar_id
JOIN public.external_sources AS source ON source.id = occurrence.source_id
LEFT JOIN public.source_status AS status
  ON status.source_id = occurrence.source_id AND status.kind = 'events' AND status.calendar_id = occurrence.calendar_id
WHERE calendar.selected AND occurrence.provider_status <> 'cancelled'
  AND occurrence.self_response <> 'declined'
  AND (occurrence.end_at > $1 OR occurrence.end_date > (($1::timestamptz AT TIME ZONE COALESCE(calendar.time_zone, occurrence.time_zone, $2))::date))
ORDER BY COALESCE(occurrence.start_at, occurrence.start_date::timestamp AT TIME ZONE COALESCE(calendar.time_zone, occurrence.time_zone, $2)),
         occurrence.source_id, occurrence.calendar_id, occurrence.occurrence_id
LIMIT 21`, now.UTC(), displayTimezone)
	if err != nil {
		return nil, false, persistenceError(err)
	}
	defer rows.Close()
	items := make([]sourceapplication.CalendarOccurrence, 0, 21)
	for rows.Next() {
		var sourceLabel, connection, outcome string
		var calendarName *string
		var enabled, candidatesTruncated, recheckTruncated bool
		var generation, revision, authEpoch int64
		var statusErrorText *string
		var startedAt, completedAt, lastSuccessAt *time.Time
		occurrence, err := scanOccurrenceWith(rows,
			&sourceLabel, &calendarName, &connection, &enabled, &generation, &outcome,
			&statusErrorText, &startedAt, &completedAt, &lastSuccessAt,
			&candidatesTruncated, &recheckTruncated, &revision, &authEpoch)
		if err != nil {
			return nil, false, err
		}
		var statusError *sourcedomain.FetchError
		if statusErrorText != nil {
			value := sourcedomain.FetchError(*statusErrorText)
			statusError = &value
		}
		status, err := sourcedomain.RestoreFetchStatus(sourcedomain.FetchStatus{
			SourceID: sourcedomain.ID(occurrence.SourceID), Kind: sourcedomain.FetchEvents,
			CalendarID: occurrence.CalendarID, Generation: generation, StartedAt: startedAt,
			CompletedAt: completedAt, LastSuccessAt: lastSuccessAt, Outcome: sourcedomain.FetchOutcome(outcome),
			Error: statusError, CandidatesTruncated: candidatesTruncated, RecheckTruncated: recheckTruncated,
			Revision: revision, AuthEpoch: authEpoch,
		})
		if err != nil {
			return nil, false, ErrCorruptData
		}
		items = append(items, sourceapplication.CalendarOccurrence{
			Occurrence: occurrence, SourceLabel: sourceLabel, CalendarName: calendarName,
			Connection: sourcedomain.ConnectionState(connection), Enabled: enabled,
			FetchGeneration: status.Generation, FetchOutcome: status.Outcome, FetchError: status.Error, LastSuccessAt: status.LastSuccessAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, false, persistenceError(err)
	}
	more := len(items) > 20
	if more {
		items = items[:20]
	}
	return items, more, nil
}
