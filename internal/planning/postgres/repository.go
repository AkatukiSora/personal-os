package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/AkatukiSora/personal-os/internal/planning/application"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/AkatukiSora/personal-os/internal/schemacheck"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ application.Repository = (*Repository)(nil)

type Repository struct {
	pool *pgxpool.Pool
}

func Open(ctx context.Context, databaseURL string) (*Repository, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return &Repository{pool: pool}, nil
}

func (r *Repository) Close() {
	r.pool.Close()
}

// CheckSchema verifies that the tables and columns this repository uses are
// readable by the runtime role and that the preferences singleton exists. It
// does not run migrations.
func (r *Repository) CheckSchema(ctx context.Context) error {
	return schemacheck.Check(ctx, r.pool, []string{
		`SELECT preparation_minutes, margin_minutes, travel_minutes, transport, origin_alias, revision, updated_at FROM public.planning_preferences LIMIT 0`,
		`SELECT route_id, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at FROM public.planning_routes LIMIT 0`,
		`SELECT ` + overrideColumns + ` FROM public.planning_overrides LIMIT 0`,
		`SELECT history_id, target_kind, preferences_singleton, route_id, source_id, calendar_id, occurrence_id, revision, settings FROM public.planning_settings_history LIMIT 0`,
		`SELECT source_id, calendar_id, occurrence_id, before_snapshot, after_snapshot, notice_revision, acknowledged_revision, changed_at FROM public.planning_occurrence_changes LIMIT 0`,
		`SELECT start_at, end_at, start_date, end_date, location, provider_status, self_response, end_time_unspecified FROM public.calendar_occurrences LIMIT 0`,
		`SELECT display_timezone, revision, scheduler_source_cursor, updated_at FROM public.calendar_preferences LIMIT 0`,
	}, []string{`SELECT 1 FROM public.planning_preferences WHERE singleton`})
}

func (r *Repository) GetPreferences(ctx context.Context) (domain.Preferences, error) {
	preferences, err := scanPreferences(r.pool.QueryRow(ctx, `
SELECT `+preferenceColumns+`
FROM public.planning_preferences WHERE singleton`))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Preferences{}, domain.ErrCorrupt
	}
	if err != nil {
		return domain.Preferences{}, persistenceError(err)
	}
	return preferences, nil
}

func (r *Repository) SavePreferences(ctx context.Context, expectedRevision int64, values domain.PreferenceValues) (domain.Preferences, error) {
	if expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.Preferences{}, domain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Preferences{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	preferences, err := scanPreferences(tx.QueryRow(ctx, `
UPDATE public.planning_preferences
SET preparation_minutes = $1, margin_minutes = $2, travel_minutes = $3, transport = $4, origin_alias = $5,
    revision = revision + 1, updated_at = now()
WHERE singleton AND revision = $6
RETURNING `+preferenceColumns,
		minutesArg(values.PreparationMinutes), minutesArg(values.MarginMinutes), minutesArg(values.TravelMinutes),
		transportArg(values.Transport), locationArg(values.OriginAlias), expectedRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.planning_preferences WHERE singleton)`).Scan(&exists); err != nil {
			return domain.Preferences{}, persistenceError(err)
		}
		if !exists {
			return domain.Preferences{}, domain.ErrCorrupt
		}
		return domain.Preferences{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Preferences{}, persistenceError(err)
	}
	singleton := true
	if err := recordHistory(ctx, tx, "preferences", &singleton, nil, nil, preferences.Revision, preferences.PreferenceValues); err != nil {
		return domain.Preferences{}, persistenceError(err)
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM public.planning_settings_history
WHERE target_kind = 'preferences' AND preferences_singleton IS TRUE AND history_id NOT IN (
    SELECT history_id FROM public.planning_settings_history
    WHERE target_kind = 'preferences' AND preferences_singleton IS TRUE
    ORDER BY revision DESC LIMIT 10
)`); err != nil {
		return domain.Preferences{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Preferences{}, persistenceError(err)
	}
	return preferences, nil
}

func (r *Repository) GetRoute(ctx context.Context, id uuid.UUID) (domain.Route, error) {
	if id == uuid.Nil {
		return domain.Route{}, domain.ErrInvalid
	}
	route, err := scanRoute(r.pool.QueryRow(ctx, `
SELECT route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at
FROM public.planning_routes WHERE route_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Route{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Route{}, persistenceError(err)
	}
	return route, nil
}

func (r *Repository) ListRoutes(ctx context.Context, after *uuid.UUID, limit int) ([]domain.Route, bool, error) {
	if limit < 1 || limit > 20 || after != nil && *after == uuid.Nil {
		return nil, false, domain.ErrInvalid
	}
	var afterID any
	if after != nil {
		afterID = *after
	}
	rows, err := r.pool.Query(ctx, `
SELECT route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at
FROM public.planning_routes
WHERE $1::uuid IS NULL OR route_id > $1
ORDER BY route_id
LIMIT $2`, afterID, limit+1)
	if err != nil {
		return nil, false, persistenceError(err)
	}
	defer rows.Close()
	routes := make([]domain.Route, 0, limit+1)
	for rows.Next() {
		route, err := scanRoute(rows)
		if err != nil {
			return nil, false, domain.ErrCorrupt
		}
		routes = append(routes, route)
	}
	if err := rows.Err(); err != nil {
		return nil, false, persistenceError(err)
	}
	hasMore := len(routes) > limit
	if hasMore {
		routes = routes[:limit]
	}
	return routes, hasMore, nil
}

func (r *Repository) CreateRoute(ctx context.Context, id uuid.UUID, values domain.RouteValues) (domain.Route, error) {
	if id == uuid.Nil {
		return domain.Route{}, domain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Route{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	route, err := scanRoute(tx.QueryRow(ctx, `
INSERT INTO public.planning_routes (route_id, origin_alias, destination_alias, transport, travel_minutes)
VALUES ($1, $2, $3, $4, $5)
RETURNING route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at`,
		id, values.OriginAlias, values.DestinationAlias, values.Transport, int32(values.TravelMinutes)))
	if err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := recordHistory(ctx, tx, "route", nil, &id, nil, route.Revision, route.Values); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	return route, nil
}

func (r *Repository) UpdateRoute(ctx context.Context, id uuid.UUID, expectedRevision int64, values domain.RouteValues) (domain.Route, error) {
	if id == uuid.Nil || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.Route{}, domain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Route{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	route, err := updateRouteRow(ctx, tx, id, expectedRevision, values)
	if errors.Is(err, pgx.ErrNoRows) {
		var revision int64
		if err := tx.QueryRow(ctx, `SELECT revision FROM public.planning_routes WHERE route_id = $1`, id).Scan(&revision); errors.Is(err, pgx.ErrNoRows) {
			return domain.Route{}, domain.ErrNotFound
		} else if err != nil {
			return domain.Route{}, persistenceError(err)
		}
		return domain.Route{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := recordHistory(ctx, tx, "route", nil, &id, nil, route.Revision, route.Values); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := trimRouteHistory(ctx, tx, id); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Route{}, routePersistenceError(err)
	}
	return route, nil
}

// updateRouteRow replaces a route's values at expectedRevision. pgx.ErrNoRows
// means the revision did not match.
func updateRouteRow(ctx context.Context, tx pgx.Tx, id uuid.UUID, expectedRevision int64, values domain.RouteValues) (domain.Route, error) {
	return scanRoute(tx.QueryRow(ctx, `
UPDATE public.planning_routes
SET origin_alias = $2, destination_alias = $3, transport = $4, travel_minutes = $5,
    revision = revision + 1, updated_at = now()
WHERE route_id = $1 AND revision = $6
RETURNING route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at`,
		id, values.OriginAlias, values.DestinationAlias, values.Transport, int32(values.TravelMinutes), expectedRevision))
}

func trimRouteHistory(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `
DELETE FROM public.planning_settings_history
WHERE target_kind = 'route' AND route_id = $1 AND history_id NOT IN (
    SELECT history_id FROM public.planning_settings_history
    WHERE target_kind = 'route' AND route_id = $1
    ORDER BY revision DESC LIMIT 10
)`, id)
	return err
}

func (r *Repository) DeleteRoute(ctx context.Context, id uuid.UUID, expectedRevision int64) error {
	if id == uuid.Nil || expectedRevision < 1 {
		return domain.ErrInvalid
	}
	tag, err := r.pool.Exec(ctx, `DELETE FROM public.planning_routes WHERE route_id = $1 AND revision = $2`, id, expectedRevision)
	if err != nil {
		return routePersistenceError(err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := r.GetRoute(ctx, id); errors.Is(err, domain.ErrNotFound) {
		return domain.ErrNotFound
	} else if err != nil {
		return err
	}
	return domain.ErrConflict
}

func (r *Repository) GetOverride(ctx context.Context, key domain.OccurrenceKey) (domain.Override, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil {
		return domain.Override{}, domain.ErrInvalid
	}
	override, err := scanOverride(r.pool.QueryRow(ctx, `
SELECT `+overrideColumns+`
FROM public.planning_overrides
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, key.SourceID, key.CalendarID, key.OccurrenceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Override{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	return override, nil
}

func (r *Repository) SaveOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision int64, expectedSnapshot domain.OccurrenceSnapshot, values domain.OverrideValues) (domain.Override, error) {
	if _, err := domain.NewOccurrenceKey(key); err != nil || expectedRevision < 0 || expectedRevision == math.MaxInt64 {
		return domain.Override{}, domain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	snapshot, err := lockOverrideOccurrence(ctx, tx, key, expectedSnapshot)
	if err != nil {
		return domain.Override{}, err
	}
	var saved domain.Override
	if expectedRevision == 0 {
		saved, err = scanOverride(tx.QueryRow(ctx, `
INSERT INTO public.planning_overrides
    (source_id, calendar_id, occurrence_id, preparation_minutes, margin_minutes, travel_minutes,
     transport, origin_alias, destination_alias, travel_required, arrival_advance_minutes,
     confirmed_kind, confirmed_start_at, confirmed_end_at, confirmed_location, origin_unknown)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
ON CONFLICT (source_id, calendar_id, occurrence_id) DO NOTHING
RETURNING `+overrideColumns,
			key.SourceID, key.CalendarID, key.OccurrenceID,
			minutesArg(values.PreparationMinutes), minutesArg(values.MarginMinutes), minutesArg(values.TravelMinutes),
			transportArg(values.Transport), values.OriginAlias, values.DestinationAlias, values.TravelRequired,
			minutesArg(values.ArrivalAdvanceMinutes), snapshot.Kind, snapshot.StartAt, snapshot.EndAt, locationArg(snapshot.Location),
			values.OriginUnknown))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Override{}, domain.ErrConflict
		}
	} else {
		saved, err = updateOverrideRow(ctx, tx, key, expectedRevision, snapshot, values)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Override{}, domain.ErrConflict
		}
	}
	if err != nil {
		return domain.Override{}, persistenceError(err)
	}
	if err := recordOverrideHistory(ctx, tx, saved); err != nil {
		return domain.Override{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Override{}, persistenceError(err)
	}
	return saved, nil
}

func (r *Repository) DeleteOverride(ctx context.Context, key domain.OccurrenceKey, expectedRevision int64) error {
	if _, err := domain.NewOccurrenceKey(key); err != nil || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return domain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	reset, err := scanOverride(tx.QueryRow(ctx, `
UPDATE public.planning_overrides
SET preparation_minutes = NULL, margin_minutes = NULL, travel_minutes = NULL, transport = NULL,
    origin_alias = NULL, destination_alias = NULL, travel_required = NULL, arrival_advance_minutes = NULL,
    origin_unknown = false, revision = revision + 1, updated_at = now()
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND revision = $4
RETURNING `+overrideColumns, key.SourceID, key.CalendarID, key.OccurrenceID, expectedRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
SELECT 1 FROM public.planning_overrides WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
)`, key.SourceID, key.CalendarID, key.OccurrenceID).Scan(&exists); err != nil {
			return persistenceError(err)
		}
		if !exists {
			return domain.ErrNotFound
		}
		return domain.ErrConflict
	}
	if err != nil {
		return persistenceError(err)
	}
	if err := recordOverrideHistory(ctx, tx, reset); err != nil {
		return persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

const overrideColumns = `source_id::text, calendar_id, occurrence_id,
preparation_minutes, margin_minutes, travel_minutes, transport, origin_alias, destination_alias,
travel_required, arrival_advance_minutes, confirmed_kind, confirmed_start_at, confirmed_end_at,
confirmed_location, origin_unknown, revision, created_at, updated_at`

const preferenceColumns = `preparation_minutes, margin_minutes, travel_minutes, transport, origin_alias, revision, updated_at`

func scanPreferences(row pgx.Row) (domain.Preferences, error) {
	var preparation, margin, travel sql.NullInt32
	var transport, origin sql.NullString
	var revision int64
	var updatedAt time.Time
	if err := row.Scan(&preparation, &margin, &travel, &transport, &origin, &revision, &updatedAt); err != nil {
		return domain.Preferences{}, err
	}
	preferences, err := domain.RestorePreferences(domain.Preferences{
		PreferenceValues: domain.PreferenceValues{
			PreparationMinutes: minutesPointer(preparation), MarginMinutes: minutesPointer(margin),
			TravelMinutes: minutesPointer(travel), Transport: transportPointer(transport),
			OriginAlias: stringPointer(origin),
		},
		Revision: revision, UpdatedAt: updatedAt,
	})
	if err != nil {
		return domain.Preferences{}, domain.ErrCorrupt
	}
	return preferences, nil
}

func scanRoute(row pgx.Row) (domain.Route, error) {
	var idText, origin, destination, transport string
	var travel int32
	var revision int64
	var createdAt, updatedAt time.Time
	if err := row.Scan(&idText, &origin, &destination, &transport, &travel, &revision, &createdAt, &updatedAt); err != nil {
		return domain.Route{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return domain.Route{}, domain.ErrCorrupt
	}
	route, err := domain.RestoreRoute(domain.Route{
		ID: id, Values: domain.RouteValues{OriginAlias: origin, DestinationAlias: destination,
			Transport: domain.Transport(transport), TravelMinutes: domain.Minutes(travel)},
		Revision: revision, CreatedAt: createdAt, UpdatedAt: updatedAt,
	})
	if err != nil {
		return domain.Route{}, domain.ErrCorrupt
	}
	return route, nil
}

func scanOverride(row pgx.Row) (domain.Override, error) {
	var sourceText, calendarID, occurrenceID, confirmedKind string
	var preparation, margin, travel, arrivalAdvance sql.NullInt32
	var transport, origin, destination, confirmedLocation sql.NullString
	var travelRequired sql.NullBool
	var originUnknown bool
	var startAt, endAt time.Time
	var revision int64
	var createdAt, updatedAt time.Time
	if err := row.Scan(&sourceText, &calendarID, &occurrenceID,
		&preparation, &margin, &travel, &transport, &origin, &destination, &travelRequired,
		&arrivalAdvance, &confirmedKind, &startAt, &endAt, &confirmedLocation, &originUnknown, &revision, &createdAt, &updatedAt); err != nil {
		return domain.Override{}, err
	}
	sourceID, err := uuid.Parse(sourceText)
	if err != nil {
		return domain.Override{}, domain.ErrCorrupt
	}
	var start, end *time.Time
	start, end = &startAt, &endAt
	override, err := domain.RestoreOverride(domain.Override{
		Key: domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID},
		Values: domain.OverrideValues{
			PreparationMinutes: minutesPointer(preparation), MarginMinutes: minutesPointer(margin),
			TravelMinutes: minutesPointer(travel), Transport: transportPointer(transport),
			OriginAlias: stringPointer(origin), OriginUnknown: originUnknown, DestinationAlias: stringPointer(destination),
			TravelRequired: boolPointer(travelRequired), ArrivalAdvanceMinutes: minutesPointer(arrivalAdvance),
		},
		ConfirmedSnapshot: domain.OccurrenceSnapshot{Kind: domain.EventKind(confirmedKind), StartAt: start, EndAt: end, Location: stringPointer(confirmedLocation)},
		Revision:          revision, CreatedAt: createdAt, UpdatedAt: updatedAt,
	})
	if err != nil {
		return domain.Override{}, domain.ErrCorrupt
	}
	return override, nil
}

func occurrenceSnapshot(startAt, endAt *time.Time, startDate, endDate, location *string) (domain.OccurrenceSnapshot, error) {
	snapshot := domain.OccurrenceSnapshot{Location: location}
	switch {
	case startAt != nil && endAt != nil && startDate == nil && endDate == nil:
		snapshot.Kind = domain.EventTimed
		snapshot.StartAt, snapshot.EndAt = startAt, endAt
	case startAt == nil && endAt == nil && startDate != nil && endDate != nil:
		snapshot.Kind = domain.EventAllDay
		snapshot.StartDate, snapshot.EndDate = startDate, endDate
	default:
		return domain.OccurrenceSnapshot{}, domain.ErrConflict
	}
	return domain.RestoreOccurrenceSnapshot(snapshot)
}

// overrideSavable says whether a new override or a restore is accepted for an
// occurrence with this content: a confirmed timed event the person attends that
// has not ended. Stale or unknown lookups do not matter.
func overrideSavable(snapshot domain.OccurrenceSnapshot, providerStatus, selfResponse string, endTimeUnspecified bool, now time.Time) bool {
	return snapshot.Kind == domain.EventTimed && providerStatus == "confirmed" &&
		(selfResponse == "accepted" || selfResponse == "organizer") && !endTimeUnspecified &&
		snapshot.EndAt != nil && snapshot.EndAt.After(now)
}

// lockOverrideOccurrence locks the stored occurrence and returns its content if
// it is the one the person was shown and an override may be written for it. It
// leaves the stored freshness and fetch state untouched.
func lockOverrideOccurrence(ctx context.Context, tx pgx.Tx, key domain.OccurrenceKey, shown domain.OccurrenceSnapshot) (domain.OccurrenceSnapshot, error) {
	var startAt, endAt *time.Time
	var startDate, endDate, location *string
	var providerStatus, selfResponse string
	var endTimeUnspecified bool
	err := tx.QueryRow(ctx, `
SELECT start_at, end_at, start_date::text, end_date::text, location,
       provider_status, self_response, end_time_unspecified
FROM public.calendar_occurrences
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
FOR UPDATE`, key.SourceID, key.CalendarID, key.OccurrenceID).Scan(
		&startAt, &endAt, &startDate, &endDate, &location,
		&providerStatus, &selfResponse, &endTimeUnspecified)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OccurrenceSnapshot{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.OccurrenceSnapshot{}, persistenceError(err)
	}
	snapshot, err := occurrenceSnapshot(startAt, endAt, startDate, endDate, location)
	if errors.Is(err, domain.ErrConflict) {
		return domain.OccurrenceSnapshot{}, domain.ErrConflict
	}
	if err != nil {
		return domain.OccurrenceSnapshot{}, err
	}
	if !domain.SameOccurrenceSnapshot(snapshot, shown) || !overrideSavable(snapshot, providerStatus, selfResponse, endTimeUnspecified, time.Now().UTC()) {
		return domain.OccurrenceSnapshot{}, domain.ErrConflict
	}
	return snapshot, nil
}

// updateOverrideRow replaces every value of the override at expectedRevision and
// records the occurrence content the person confirmed it against. pgx.ErrNoRows
// means the revision did not match.
func updateOverrideRow(ctx context.Context, tx pgx.Tx, key domain.OccurrenceKey, expectedRevision int64, confirmed domain.OccurrenceSnapshot, values domain.OverrideValues) (domain.Override, error) {
	return scanOverride(tx.QueryRow(ctx, `
UPDATE public.planning_overrides
SET preparation_minutes = $4, margin_minutes = $5, travel_minutes = $6, transport = $7,
    origin_alias = $8, destination_alias = $9, travel_required = $10, arrival_advance_minutes = $11,
    confirmed_kind = $12, confirmed_start_at = $13, confirmed_end_at = $14, confirmed_location = $15,
    origin_unknown = $16, revision = revision + 1, updated_at = now()
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND revision = $17
RETURNING `+overrideColumns,
		key.SourceID, key.CalendarID, key.OccurrenceID,
		minutesArg(values.PreparationMinutes), minutesArg(values.MarginMinutes), minutesArg(values.TravelMinutes),
		transportArg(values.Transport), values.OriginAlias, values.DestinationAlias, values.TravelRequired,
		minutesArg(values.ArrivalAdvanceMinutes), confirmed.Kind, confirmed.StartAt, confirmed.EndAt, locationArg(confirmed.Location),
		values.OriginUnknown, expectedRevision))
}

func recordHistory(ctx context.Context, tx pgx.Tx, kind string, preferences *bool, routeID *uuid.UUID, key *domain.OccurrenceKey, revision int64, settings any) error {
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	var sourceID, calendarID, occurrenceID any
	if key != nil {
		sourceID, calendarID, occurrenceID = key.SourceID, key.CalendarID, key.OccurrenceID
	}
	_, err = tx.Exec(ctx, `
INSERT INTO public.planning_settings_history
    (history_id, target_kind, preferences_singleton, route_id, source_id, calendar_id, occurrence_id, revision, settings)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb)`,
		uuid.New(), kind, boolArg(preferences), uuidArg(routeID), sourceID, calendarID, occurrenceID, revision, string(encoded))
	return err
}

// overrideSettings is the JSON the settings history keeps for each override
// revision.
type overrideSettings struct {
	Values    domain.OverrideValues     `json:"values"`
	Confirmed domain.OccurrenceSnapshot `json:"confirmed"`
}

func recordOverrideHistory(ctx context.Context, tx pgx.Tx, override domain.Override) error {
	settings := overrideSettings{Values: override.Values, Confirmed: override.ConfirmedSnapshot}
	if err := recordHistory(ctx, tx, "override", nil, nil, &override.Key, override.Revision, settings); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
DELETE FROM public.planning_settings_history
WHERE target_kind = 'override' AND source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND history_id NOT IN (
    SELECT history_id FROM public.planning_settings_history
    WHERE target_kind = 'override' AND source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
    ORDER BY revision DESC LIMIT 10
)`, override.Key.SourceID, override.Key.CalendarID, override.Key.OccurrenceID)
	return err
}

func minutesArg(value *domain.Minutes) any {
	if value == nil {
		return nil
	}
	return int32(*value)
}

func minutesPointer(value sql.NullInt32) *domain.Minutes {
	if !value.Valid {
		return nil
	}
	minutes := domain.Minutes(value.Int32)
	return &minutes
}

func transportArg(value *domain.Transport) any {
	if value == nil {
		return nil
	}
	return string(*value)
}

func transportPointer(value sql.NullString) *domain.Transport {
	if !value.Valid {
		return nil
	}
	transport := domain.Transport(value.String)
	return &transport
}

func stringPointer(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	text := value.String
	return &text
}

func boolPointer(value sql.NullBool) *bool {
	if !value.Valid {
		return nil
	}
	boolean := value.Bool
	return &boolean
}

func locationArg(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func boolArg(value *bool) any {
	if value == nil {
		return nil
	}
	return *value
}

func uuidArg(value *uuid.UUID) any {
	if value == nil {
		return nil
	}
	return *value
}

func persistenceError(err error) error {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		switch pgError.Code {
		case "23505", "23P01":
			return domain.ErrConflict
		case "23503":
			return domain.ErrNotFound
		case "23514", "22003":
			return domain.ErrInvalid
		}
	}
	return err
}

func routePersistenceError(err error) error {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == "40P01" {
		return domain.ErrConflict
	}
	return persistenceError(err)
}
