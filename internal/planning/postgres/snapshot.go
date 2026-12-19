package postgres

import (
	"context"
	"errors"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/planning/application"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	sourcepostgres "github.com/AkatukiSora/personal-os/internal/source/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var _ application.SnapshotRepository = (*Repository)(nil)

// The occurrence SELECT and joins repeat the existing Calendar overview query, so
// the candidate selection, ordering and per-row fetch quality are the same. They
// must change together with calendar_views.go in the source package.
const occurrenceColumns = `occurrence.source_id::text, occurrence.calendar_id, occurrence.occurrence_id,
       occurrence.recurring_event_id, occurrence.summary, occurrence.location, occurrence.time_zone,
       occurrence.start_at, occurrence.end_at, occurrence.start_date::text, occurrence.end_date::text,
       occurrence.original_start_at, occurrence.original_start_date::text, occurrence.provider_status,
       occurrence.provider_updated_at, occurrence.end_time_unspecified, occurrence.recurrence,
       occurrence.attendees_omitted, occurrence.self_response, occurrence.confirmed_at,
       occurrence.last_confirmed_at, occurrence.last_attempt_at, occurrence.last_confirmed_generation,
       occurrence.last_generation, occurrence.lookup_state, occurrence.error_code`

const occurrenceSelect = `
SELECT ` + occurrenceColumns + `,
       source.label, calendar.name, source.connection_state, source.enabled,
       COALESCE(status.generation, 0), COALESCE(status.outcome, 'never'), status.error_code,
       status.started_at, status.completed_at, status.last_success_at,
       COALESCE(status.candidates_truncated, false), COALESCE(status.recheck_truncated, false),
       COALESCE(status.revision, source.revision), COALESCE(status.auth_epoch, source.auth_epoch)`

const occurrenceJoins = `
FROM public.calendar_occurrences AS occurrence
JOIN public.source_calendars AS calendar
  ON calendar.source_id = occurrence.source_id AND calendar.calendar_id = occurrence.calendar_id
JOIN public.external_sources AS source ON source.id = occurrence.source_id
LEFT JOIN public.source_status AS status
  ON status.source_id = occurrence.source_id AND status.kind = 'events' AND status.calendar_id = occurrence.calendar_id`

const upcomingQuery = occurrenceSelect + occurrenceJoins + `
WHERE calendar.selected AND occurrence.provider_status <> 'cancelled'
  AND occurrence.self_response <> 'declined'
  AND (occurrence.end_at > $1 OR occurrence.end_date > (($1::timestamptz AT TIME ZONE COALESCE(calendar.time_zone, occurrence.time_zone, $2))::date))
ORDER BY COALESCE(occurrence.start_at, occurrence.start_date::timestamp AT TIME ZONE COALESCE(calendar.time_zone, occurrence.time_zone, $2)),
         occurrence.source_id, occurrence.calendar_id, occurrence.occurrence_id
LIMIT 21`

// Unread notices stay visible after the occurrence ended, became all-day or was
// cancelled, as long as its Calendar is still selected.
const noticeQuery = occurrenceSelect + `,
       occurrence_change.before_snapshot::text, occurrence_change.after_snapshot::text,
       occurrence_change.notice_revision, occurrence_change.acknowledged_revision, occurrence_change.changed_at` +
	occurrenceJoins + `
JOIN public.planning_occurrence_changes AS occurrence_change
  ON occurrence_change.source_id = occurrence.source_id AND occurrence_change.calendar_id = occurrence.calendar_id
 AND occurrence_change.occurrence_id = occurrence.occurrence_id
WHERE calendar.selected AND occurrence_change.notice_revision > occurrence_change.acknowledged_revision
  AND ($1::uuid IS NULL OR (occurrence.source_id, occurrence.calendar_id, occurrence.occurrence_id) > ($1::uuid, $2::text, $3::text))
ORDER BY occurrence.source_id, occurrence.calendar_id, occurrence.occurrence_id
LIMIT 21`

const fetchStateQuery = `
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
ORDER BY 1, 5, 6`

// ReadCalendarSnapshot reads the Calendar candidates and their fetch quality, the
// planning inputs for them, and one page of unread change notices inside a single
// read-only repeatable-read transaction. A failure of any part fails the whole
// read; nothing is replaced by an empty list or a default.
func (r *Repository) ReadCalendarSnapshot(ctx context.Context, now time.Time, noticeAfter *domain.OccurrenceKey) (application.CalendarSnapshot, error) {
	if now.IsZero() {
		return application.CalendarSnapshot{}, domain.ErrInvalid
	}
	if noticeAfter != nil {
		if _, err := domain.NewOccurrenceKey(*noticeAfter); err != nil {
			return application.CalendarSnapshot{}, domain.ErrInvalid
		}
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return application.CalendarSnapshot{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var snapshot application.CalendarSnapshot
	if snapshot.Calendar, err = readCalendarPreferences(ctx, tx); err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if snapshot.Planning, err = scanPreferences(tx.QueryRow(ctx, `SELECT `+preferenceColumns+` FROM public.planning_preferences WHERE singleton`)); errors.Is(err, pgx.ErrNoRows) {
		return application.CalendarSnapshot{}, domain.ErrCorrupt
	} else if err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if snapshot.Statuses, err = readFetchStates(ctx, tx); err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if snapshot.Upcoming, err = readOccurrences(ctx, tx, upcomingQuery, now.UTC(), snapshot.Calendar.DisplayTimezone); err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if len(snapshot.Upcoming) > 20 {
		snapshot.Upcoming, snapshot.MoreUpcoming = snapshot.Upcoming[:20], true
	}
	if snapshot.Notices, err = readNotices(ctx, tx, noticeAfter); err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if len(snapshot.Notices) > 20 {
		snapshot.Notices, snapshot.MoreNotices = snapshot.Notices[:20], true
	}

	candidates := make([]sourceapplication.CalendarOccurrence, 0, len(snapshot.Upcoming)+len(snapshot.Notices))
	candidates = append(candidates, snapshot.Upcoming...)
	for _, notice := range snapshot.Notices {
		candidates = append(candidates, notice.Occurrence)
	}
	if snapshot.Overrides, err = readOverrides(ctx, tx, candidates); err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if snapshot.Routes, err = readCandidateRoutes(ctx, tx, snapshot.Planning.PreferenceValues, candidates, snapshot.Overrides); err != nil {
		return application.CalendarSnapshot{}, readError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return application.CalendarSnapshot{}, persistenceError(err)
	}
	return snapshot, nil
}

func readCalendarPreferences(ctx context.Context, tx pgx.Tx) (calendardomain.Preferences, error) {
	var timezone string
	var revision int64
	var cursorText *string
	var updatedAt time.Time
	if err := tx.QueryRow(ctx, `
SELECT display_timezone, revision, scheduler_source_cursor::text, updated_at
FROM public.calendar_preferences WHERE singleton`).Scan(&timezone, &revision, &cursorText, &updatedAt); errors.Is(err, pgx.ErrNoRows) {
		return calendardomain.Preferences{}, domain.ErrCorrupt
	} else if err != nil {
		return calendardomain.Preferences{}, err
	}
	var cursor *uuid.UUID
	if cursorText != nil {
		parsed, err := uuid.Parse(*cursorText)
		if err != nil {
			return calendardomain.Preferences{}, domain.ErrCorrupt
		}
		cursor = &parsed
	}
	return calendardomain.RestorePreferences(calendardomain.Preferences{
		DisplayTimezone: timezone, Revision: revision, SchedulerSourceCursor: cursor, UpdatedAt: updatedAt,
	})
}

func readFetchStates(ctx context.Context, tx pgx.Tx) ([]sourceapplication.CalendarFetchState, error) {
	rows, err := tx.Query(ctx, fetchStateQuery)
	if err != nil {
		return nil, err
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
			return nil, err
		}
		sourceID, err := uuid.Parse(sourceText)
		if err != nil {
			return nil, domain.ErrCorrupt
		}
		var fetchError *sourcedomain.FetchError
		if errorText != nil {
			value := sourcedomain.FetchError(*errorText)
			fetchError = &value
		}
		status, err := sourcedomain.RestoreFetchStatus(sourcedomain.FetchStatus{
			SourceID: sourcedomain.ID(sourceID), Kind: sourcedomain.FetchKind(kind), CalendarID: calendarID,
			Generation: generation, StartedAt: startedAt, CompletedAt: completedAt, LastSuccessAt: lastSuccessAt,
			Outcome: sourcedomain.FetchOutcome(outcome), Error: fetchError,
			CandidatesTruncated: candidatesTruncated, RecheckTruncated: recheckTruncated,
			Revision: revision, AuthEpoch: authEpoch,
		})
		if err != nil {
			return nil, domain.ErrCorrupt
		}
		states = append(states, sourceapplication.CalendarFetchState{
			SourceID: sourceID, SourceRevision: sourceRevision, SourceLabel: label,
			Connection: sourcedomain.ConnectionState(connection), Enabled: enabled,
			Kind: status.Kind, CalendarID: calendarID, CalendarName: calendarName, Generation: status.Generation, Outcome: status.Outcome,
			Error: status.Error, StartedAt: status.StartedAt, CompletedAt: status.CompletedAt,
			LastSuccessAt: status.LastSuccessAt, CatalogComplete: catalogComplete,
			CandidatesTruncated: status.CandidatesTruncated, RecheckTruncated: status.RecheckTruncated,
		})
	}
	return states, rows.Err()
}

// scanCandidate restores the occurrence columns and the per-row fetch quality
// that follow them, then any extra destinations the caller appended.
func scanCandidate(row pgx.Row, extra ...any) (sourceapplication.CalendarOccurrence, error) {
	var sourceLabel, connection, outcome string
	var calendarName, statusErrorText *string
	var enabled, candidatesTruncated, recheckTruncated bool
	var generation, revision, authEpoch int64
	var startedAt, completedAt, lastSuccessAt *time.Time
	destinations := append([]any{
		&sourceLabel, &calendarName, &connection, &enabled, &generation, &outcome,
		&statusErrorText, &startedAt, &completedAt, &lastSuccessAt,
		&candidatesTruncated, &recheckTruncated, &revision, &authEpoch,
	}, extra...)
	occurrence, err := sourcepostgres.ScanOccurrence(row, destinations...)
	if err != nil {
		return sourceapplication.CalendarOccurrence{}, err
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
		return sourceapplication.CalendarOccurrence{}, domain.ErrCorrupt
	}
	return sourceapplication.CalendarOccurrence{
		Occurrence: occurrence, SourceLabel: sourceLabel, CalendarName: calendarName,
		Connection: sourcedomain.ConnectionState(connection), Enabled: enabled,
		FetchGeneration: status.Generation, FetchOutcome: status.Outcome, FetchError: status.Error, LastSuccessAt: status.LastSuccessAt,
	}, nil
}

func readOccurrences(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]sourceapplication.CalendarOccurrence, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]sourceapplication.CalendarOccurrence, 0, 21)
	for rows.Next() {
		item, err := scanCandidate(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func readNotices(ctx context.Context, tx pgx.Tx, after *domain.OccurrenceKey) ([]application.StoredNotice, error) {
	var sourceID, calendarID, occurrenceID any
	if after != nil {
		sourceID, calendarID, occurrenceID = after.SourceID, after.CalendarID, after.OccurrenceID
	}
	rows, err := tx.Query(ctx, noticeQuery, sourceID, calendarID, occurrenceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notices := make([]application.StoredNotice, 0, 21)
	for rows.Next() {
		var beforeText, afterText string
		var notice application.StoredNotice
		if notice.Occurrence, err = scanCandidate(rows, &beforeText, &afterText, &notice.NoticeRevision, &notice.AcknowledgedRevision, &notice.ChangedAt); err != nil {
			return nil, err
		}
		if notice.NoticeRevision < 1 || notice.AcknowledgedRevision < 0 || notice.AcknowledgedRevision > notice.NoticeRevision {
			return nil, domain.ErrCorrupt
		}
		if notice.Before, err = calendardomain.ParseChangeSnapshot([]byte(beforeText)); err != nil {
			return nil, err
		}
		if notice.After, err = calendardomain.ParseChangeSnapshot([]byte(afterText)); err != nil {
			return nil, err
		}
		notice.ChangedAt = notice.ChangedAt.UTC()
		notices = append(notices, notice)
	}
	return notices, rows.Err()
}

func readOverrides(ctx context.Context, tx pgx.Tx, candidates []sourceapplication.CalendarOccurrence) ([]domain.Override, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	sources, calendars, occurrences := make([]string, 0, len(candidates)), make([]string, 0, len(candidates)), make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		sources = append(sources, candidate.Occurrence.SourceID.String())
		calendars = append(calendars, candidate.Occurrence.CalendarID)
		occurrences = append(occurrences, candidate.Occurrence.OccurrenceID)
	}
	rows, err := tx.Query(ctx, `
SELECT `+overrideColumns+`
FROM public.planning_overrides
WHERE (source_id, calendar_id, occurrence_id) IN (
    SELECT wanted.source_id::uuid, wanted.calendar_id, wanted.occurrence_id
    FROM unnest($1::text[], $2::text[], $3::text[]) AS wanted(source_id, calendar_id, occurrence_id)
)`, sources, calendars, occurrences)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var overrides []domain.Override
	for rows.Next() {
		override, err := scanOverride(rows)
		if err != nil {
			return nil, err
		}
		overrides = append(overrides, override)
	}
	return overrides, rows.Err()
}

// readCandidateRoutes loads only the routes whose origin and destination match
// what a displayed occurrence resolves to; the calculation then selects by
// transport, so every transport for a matching pair is returned.
func readCandidateRoutes(ctx context.Context, tx pgx.Tx, preferences domain.PreferenceValues, candidates []sourceapplication.CalendarOccurrence, overrides []domain.Override) ([]domain.Route, error) {
	byKey := make(map[domain.OccurrenceKey]*domain.OverrideValues, len(overrides))
	for index := range overrides {
		byKey[overrides[index].Key] = &overrides[index].Values
	}
	type pair struct{ origin, destination string }
	seen := make(map[pair]struct{}, len(candidates))
	origins, destinations := make([]string, 0, len(candidates)), make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		occurrence := candidate.Occurrence
		override := byKey[domain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}]
		origin, destination := domain.ResolveOrigin(preferences, override), domain.ResolveDestination(occurrence, override)
		if origin.Value == nil || destination.Value == nil {
			continue
		}
		key := pair{*origin.Value, *destination.Value}
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			origins, destinations = append(origins, key.origin), append(destinations, key.destination)
		}
	}
	if len(origins) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
SELECT route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at
FROM public.planning_routes
WHERE (origin_alias, destination_alias) IN (
    SELECT wanted.origin_alias, wanted.destination_alias
    FROM unnest($1::text[], $2::text[]) AS wanted(origin_alias, destination_alias)
)
ORDER BY route_id`, origins, destinations)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var routes []domain.Route
	for rows.Next() {
		route, err := scanRoute(rows)
		if err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}
	return routes, rows.Err()
}

// readError separates stored data that fails restoration, which callers report
// as a fixed corruption error, from database failures.
func readError(err error) error {
	if errors.Is(err, domain.ErrCorrupt) || errors.Is(err, calendardomain.ErrCorruptCalendar) || errors.Is(err, sourcepostgres.ErrCorruptData) {
		return domain.ErrCorrupt
	}
	return persistenceError(err)
}
