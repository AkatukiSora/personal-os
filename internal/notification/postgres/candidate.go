package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AkatukiSora/personal-os/internal/notification/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourcepostgres "github.com/AkatukiSora/personal-os/internal/source/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const occurrenceColumns = `occurrence.source_id::text, occurrence.calendar_id, occurrence.occurrence_id,
       occurrence.recurring_event_id, occurrence.summary, occurrence.location, occurrence.time_zone,
       occurrence.start_at, occurrence.end_at, occurrence.start_date::text, occurrence.end_date::text,
       occurrence.original_start_at, occurrence.original_start_date::text, occurrence.provider_status,
       occurrence.provider_updated_at, occurrence.end_time_unspecified, occurrence.recurrence,
       occurrence.attendees_omitted, occurrence.self_response, occurrence.confirmed_at,
       occurrence.last_confirmed_at, occurrence.last_attempt_at, occurrence.last_confirmed_generation,
       occurrence.last_generation, occurrence.lookup_state, occurrence.error_code`

func loadCandidate(ctx context.Context, tx pgx.Tx, key planningdomain.OccurrenceKey, lock bool) (application.PlanCandidate, error) {
	query := `SELECT ` + occurrenceColumns + `,
       source.connection_state, source.enabled, calendar.selected,
       COALESCE(status.generation, 0), COALESCE(status.revision, 0), COALESCE(status.auth_epoch, -1),
       source.revision, source.auth_epoch
FROM public.calendar_occurrences AS occurrence
JOIN public.source_calendars AS calendar
  ON calendar.source_id = occurrence.source_id AND calendar.calendar_id = occurrence.calendar_id
JOIN public.external_sources AS source ON source.id = occurrence.source_id
LEFT JOIN public.source_status AS status
  ON status.source_id = occurrence.source_id AND status.kind = 'events' AND status.calendar_id = occurrence.calendar_id
WHERE occurrence.source_id = $1 AND occurrence.calendar_id = $2 AND occurrence.occurrence_id = $3`
	if lock {
		query += ` FOR UPDATE OF occurrence`
	}
	var connection string
	var enabled, selected bool
	var generation, statusRevision, statusEpoch, sourceRevision, sourceEpoch int64
	occurrence, err := sourcepostgres.ScanOccurrence(tx.QueryRow(ctx, query, key.SourceID, key.CalendarID, key.OccurrenceID),
		&connection, &enabled, &selected, &generation, &statusRevision, &statusEpoch, &sourceRevision, &sourceEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return application.PlanCandidate{}, planningdomain.ErrNotFound
	}
	if err != nil {
		return application.PlanCandidate{}, planningdomain.ErrCorrupt
	}
	candidate := application.PlanCandidate{
		Occurrence: occurrence, SourceAvailable: connection == "connected" && enabled && statusRevision == sourceRevision && statusEpoch == sourceEpoch,
		CalendarSelected: selected, Generation: generation,
	}
	if err := tx.QueryRow(ctx, `SELECT display_timezone FROM public.calendar_preferences WHERE singleton`).Scan(&candidate.DisplayTimezone); errors.Is(err, pgx.ErrNoRows) {
		return application.PlanCandidate{}, planningdomain.ErrCorrupt
	} else if err != nil {
		return application.PlanCandidate{}, err
	}
	candidate.Preferences, err = readPreferences(ctx, tx)
	if err != nil {
		return application.PlanCandidate{}, err
	}
	candidate.Routes, err = readRoutes(ctx, tx)
	if err != nil {
		return application.PlanCandidate{}, err
	}
	candidate.Override, err = readOverride(ctx, tx, key)
	if err != nil {
		return application.PlanCandidate{}, err
	}
	return candidate, nil
}

func readPreferences(ctx context.Context, tx pgx.Tx) (planningdomain.PreferenceValues, error) {
	var preparation, margin, travel sql.NullInt32
	var transport, origin sql.NullString
	var revision int64
	var updatedAt time.Time
	err := tx.QueryRow(ctx, `
SELECT preparation_minutes, margin_minutes, travel_minutes, transport, origin_alias, revision, updated_at
FROM public.planning_preferences WHERE singleton`).Scan(&preparation, &margin, &travel, &transport, &origin, &revision, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return planningdomain.PreferenceValues{}, planningdomain.ErrCorrupt
	}
	if err != nil {
		return planningdomain.PreferenceValues{}, err
	}
	preferences, err := planningdomain.RestorePreferences(planningdomain.Preferences{
		PreferenceValues: planningdomain.PreferenceValues{
			PreparationMinutes: minutesPointer(preparation), MarginMinutes: minutesPointer(margin), TravelMinutes: minutesPointer(travel),
			Transport: transportPointer(transport), OriginAlias: stringPointer(origin),
		},
		Revision: revision, UpdatedAt: updatedAt.UTC(),
	})
	if err != nil {
		return planningdomain.PreferenceValues{}, planningdomain.ErrCorrupt
	}
	return preferences.PreferenceValues, nil
}

func readRoutes(ctx context.Context, tx pgx.Tx) ([]planningdomain.Route, error) {
	rows, err := tx.Query(ctx, `
SELECT route_id::text, origin_alias, destination_alias, transport, travel_minutes, revision, created_at, updated_at
FROM public.planning_routes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routes := make([]planningdomain.Route, 0)
	for rows.Next() {
		var idText, origin, destination, transport string
		var travel int32
		var revision int64
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&idText, &origin, &destination, &transport, &travel, &revision, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(idText)
		if err != nil {
			return nil, planningdomain.ErrCorrupt
		}
		route, err := planningdomain.RestoreRoute(planningdomain.Route{
			ID: id, Values: planningdomain.RouteValues{OriginAlias: origin, DestinationAlias: destination,
				Transport: planningdomain.Transport(transport), TravelMinutes: planningdomain.Minutes(travel)},
			Revision: revision, CreatedAt: createdAt.UTC(), UpdatedAt: updatedAt.UTC(),
		})
		if err != nil {
			return nil, planningdomain.ErrCorrupt
		}
		routes = append(routes, route)
	}
	return routes, rows.Err()
}

func readOverride(ctx context.Context, tx pgx.Tx, key planningdomain.OccurrenceKey) (*planningdomain.OverrideValues, error) {
	var preparation, margin, travel, arrival sql.NullInt32
	var transport, origin, destination sql.NullString
	var travelRequired sql.NullBool
	var originUnknown bool
	err := tx.QueryRow(ctx, `
SELECT preparation_minutes, margin_minutes, travel_minutes, transport, origin_alias,
       destination_alias, travel_required, arrival_advance_minutes, origin_unknown
FROM public.planning_overrides
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, key.SourceID, key.CalendarID, key.OccurrenceID).
		Scan(&preparation, &margin, &travel, &transport, &origin, &destination, &travelRequired, &arrival, &originUnknown)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	values, err := planningdomain.NewOverrideValues(planningdomain.OverrideValues{
		PreparationMinutes: minutesPointer(preparation), MarginMinutes: minutesPointer(margin), TravelMinutes: minutesPointer(travel),
		Transport: transportPointer(transport), OriginAlias: stringPointer(origin), OriginUnknown: originUnknown,
		DestinationAlias: stringPointer(destination), TravelRequired: boolPointer(travelRequired),
		ArrivalAdvanceMinutes: minutesPointer(arrival),
	})
	if err != nil {
		return nil, planningdomain.ErrCorrupt
	}
	return &values, nil
}

func minutesPointer(value sql.NullInt32) *planningdomain.Minutes {
	if !value.Valid {
		return nil
	}
	minutes := planningdomain.Minutes(value.Int32)
	return &minutes
}

func transportPointer(value sql.NullString) *planningdomain.Transport {
	if !value.Valid {
		return nil
	}
	transport := planningdomain.Transport(value.String)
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
