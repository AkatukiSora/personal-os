package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/planning/application"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Contract: ADR-0096 / additive-planning-storage
// Why: Planning writes must preserve nullable values, reject stale revisions, remain source-scoped, and cascade with their owner.
// Risk: Lost zero/null distinctions, cross-source collisions, or retained orphan settings can change a person's schedule.
func TestRepositoryPersistsPlanningSettingsAndEnforcesOwnership(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	assertPlanningRuntimePrivileges(t, ctx, repository)

	sourceA, sourceB := uuid.New(), uuid.New()
	calendarID, occurrenceID := "synthetic-calendar", "same-event-id"
	for _, sourceID := range []uuid.UUID{sourceA, sourceB} {
		if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.external_sources (id, kind, label) VALUES ($1, 'google_calendar', $2)`, sourceID, "Synthetic planning source"); err != nil {
			t.Fatalf("create synthetic source: %v", err)
		}
	}
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.calendar_preferences
SET display_timezone = 'Asia/Tokyo', revision = 19, scheduler_source_cursor = $1
WHERE singleton`, sourceA); err != nil {
		t.Fatalf("seed calendar preference state: %v", err)
	}
	var calendarTimezoneBefore string
	var calendarRevisionBefore int64
	var calendarCursorBefore sql.NullString
	if err := repository.pool.QueryRow(ctx, `
SELECT display_timezone, revision, scheduler_source_cursor::text
FROM public.calendar_preferences WHERE singleton`).Scan(&calendarTimezoneBefore, &calendarRevisionBefore, &calendarCursorBefore); err != nil {
		t.Fatalf("read calendar preference state: %v", err)
	}

	preferences, err := service.GetPreferences(ctx)
	if err != nil || preferences.Revision != 1 || preferences.PreparationMinutes != nil || preferences.MarginMinutes != nil || preferences.TravelMinutes != nil {
		t.Fatal("planning preferences did not start as unset")
	}
	zero := domain.Minutes(0)
	preferences, err = service.SavePreferences(ctx, preferences.Revision, domain.PreferenceValues{
		PreparationMinutes: &zero, TravelMinutes: &zero,
	})
	if err != nil {
		t.Fatalf("save explicit-zero preferences: %v", err)
	}
	if preferences.PreparationMinutes == nil || *preferences.PreparationMinutes != 0 || preferences.MarginMinutes != nil || preferences.TravelMinutes == nil || *preferences.TravelMinutes != 0 {
		t.Fatal("readback collapsed explicit zero and unset preferences")
	}
	for i := int32(1); i <= 10; i++ {
		minutes := domain.Minutes(i)
		preferences, err = service.SavePreferences(ctx, preferences.Revision, domain.PreferenceValues{PreparationMinutes: &minutes})
		if err != nil {
			t.Fatalf("advance preferences revision: %v", err)
		}
	}
	if err := assertHistoryWindow(ctx, repository, "preferences", uuid.Nil, uuid.Nil, "", "", 10, 3, 12); err != nil {
		t.Fatalf("preference history retention: %v", err)
	}
	staleMinutes := domain.Minutes(99)
	if _, err := service.SavePreferences(ctx, 1, domain.PreferenceValues{PreparationMinutes: &staleMinutes}); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("stale preferences revision was accepted")
	}

	routeValues := domain.RouteValues{OriginAlias: "Home A", DestinationAlias: "Office", Transport: domain.TransportWalk, TravelMinutes: 0}
	route, err := service.CreateRoute(ctx, routeValues)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	if _, err := service.CreateRoute(ctx, routeValues); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("duplicate origin/destination/transport route was accepted")
	}
	for i := int32(1); i <= 10; i++ {
		routeValues.TravelMinutes = domain.Minutes(i)
		route, err = service.UpdateRoute(ctx, route.ID, route.Revision, routeValues)
		if err != nil {
			t.Fatalf("advance route revision: %v", err)
		}
	}
	if err := assertHistoryWindow(ctx, repository, "route", route.ID, uuid.Nil, "", "", 10, 2, 11); err != nil {
		t.Fatalf("route history retention: %v", err)
	}
	if _, err := service.UpdateRoute(ctx, route.ID, 1, routeValues); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("stale route revision was accepted")
	}

	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	end := start.Add(time.Hour)
	location := "Synthetic location"
	for _, sourceID := range []uuid.UUID{sourceA, sourceB} {
		if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.calendar_occurrences
    (source_id, calendar_id, occurrence_id, location, start_at, end_at, provider_status, self_response)
VALUES ($1, $2, $3, $4, $5, $6, 'confirmed', 'accepted')`, sourceID, calendarID, occurrenceID, location, start, end); err != nil {
			t.Fatalf("create synthetic Calendar occurrence: %v", err)
		}
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_status (source_id, kind, calendar_id, generation, revision, auth_epoch)
VALUES ($1, 'events', $2, 7, 1, 0)`, sourceA, calendarID); err != nil {
		t.Fatalf("create synthetic source generation: %v", err)
	}
	keyA := domain.OccurrenceKey{SourceID: sourceA, CalendarID: calendarID, OccurrenceID: occurrenceID}
	keyB := domain.OccurrenceKey{SourceID: sourceB, CalendarID: calendarID, OccurrenceID: occurrenceID}
	snapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: &start, EndAt: &end, Location: &location}
	travelA := domain.Minutes(0)
	overrideA, err := service.SaveOverride(ctx, keyA, 0, snapshot, domain.OverrideValues{TravelMinutes: &travelA})
	if err != nil {
		t.Fatalf("create source A override: %v", err)
	}
	prep := domain.Minutes(15)
	overrideA, err = service.SaveOverride(ctx, keyA, overrideA.Revision, snapshot, domain.OverrideValues{PreparationMinutes: &prep, TravelMinutes: &travelA})
	if err != nil || overrideA.Revision != 2 {
		t.Fatal("source A override did not advance its revision")
	}
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.calendar_occurrences
SET lookup_state = 'unknown', last_attempt_at = now(), error_code = 'timeout'
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceA, calendarID, occurrenceID); err != nil {
		t.Fatalf("mark synthetic occurrence lookup unknown: %v", err)
	}
	type occurrenceFreshness struct {
		lookupState             string
		confirmedAt             sql.NullTime
		lastConfirmedAt         sql.NullTime
		lastConfirmedGeneration sql.NullInt64
		lastGeneration          int64
	}
	readFreshness := func() occurrenceFreshness {
		var freshness occurrenceFreshness
		if err := repository.pool.QueryRow(ctx, `
SELECT lookup_state, confirmed_at, last_confirmed_at, last_confirmed_generation, last_generation
FROM public.calendar_occurrences
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceA, calendarID, occurrenceID).Scan(
			&freshness.lookupState, &freshness.confirmedAt, &freshness.lastConfirmedAt,
			&freshness.lastConfirmedGeneration, &freshness.lastGeneration); err != nil {
			t.Fatalf("read occurrence freshness: %v", err)
		}
		return freshness
	}
	beforeUnknownEdit := readFreshness()
	if beforeUnknownEdit.lookupState != "unknown" {
		t.Fatal("synthetic occurrence did not remain marked lookup-unknown")
	}
	overrideA, err = service.SaveOverride(ctx, keyA, overrideA.Revision, snapshot, domain.OverrideValues{PreparationMinutes: &prep, TravelMinutes: &travelA})
	if err != nil || overrideA.Revision != 3 {
		t.Fatalf("edit found-content override after lookup became unknown: %v", err)
	}
	if afterUnknownEdit := readFreshness(); afterUnknownEdit != beforeUnknownEdit {
		t.Fatal("planning edit changed the occurrence lookup or confirmation state")
	}
	if _, err := service.SaveOverride(ctx, keyA, 1, snapshot, domain.OverrideValues{}); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("stale override revision was accepted")
	}
	for revision := int32(4); revision <= 12; revision++ {
		travel := domain.Minutes(revision)
		overrideA, err = service.SaveOverride(ctx, keyA, overrideA.Revision, snapshot, domain.OverrideValues{TravelMinutes: &travel})
		if err != nil || overrideA.Revision != int64(revision) {
			t.Fatalf("advance override revision %d: %v", revision, err)
		}
	}
	if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceA, calendarID, occurrenceID, 10, 3, 12); err != nil {
		t.Fatalf("override history retention: %v", err)
	}
	if err := service.DeleteOverride(ctx, keyA, overrideA.Revision); err != nil {
		t.Fatalf("reset source A override: %v", err)
	}
	resetOverride, err := service.GetOverride(ctx, keyA)
	if err != nil || resetOverride.Revision != 13 || resetOverride.Values != (domain.OverrideValues{}) {
		t.Fatalf("reset did not retain an empty override at a newer revision: %v", err)
	}
	if _, err := service.SaveOverride(ctx, keyA, overrideA.Revision, snapshot, domain.OverrideValues{}); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("pre-reset revision was accepted after reset")
	}
	if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceA, calendarID, occurrenceID, 10, 4, 13); err != nil {
		t.Fatalf("reset history retention: %v", err)
	}
	overrideA, err = service.SaveOverride(ctx, keyA, resetOverride.Revision, snapshot, domain.OverrideValues{TravelMinutes: &travelA})
	if err != nil || overrideA.Revision != 14 {
		t.Fatalf("save override after reset: %v", err)
	}
	if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceA, calendarID, occurrenceID, 10, 5, 14); err != nil {
		t.Fatalf("override history after reset and resave: %v", err)
	}
	travelB := domain.Minutes(25)
	if _, err := service.SaveOverride(ctx, keyB, 0, snapshot, domain.OverrideValues{TravelMinutes: &travelB}); err != nil {
		t.Fatalf("create same-ID override for source B: %v", err)
	}
	storedA, err := service.GetOverride(ctx, keyA)
	if err != nil || storedA.Values.TravelMinutes == nil || *storedA.Values.TravelMinutes != 0 {
		t.Fatal("source A override did not preserve its explicit zero")
	}
	storedB, err := service.GetOverride(ctx, keyB)
	if err != nil || storedB.Values.TravelMinutes == nil || *storedB.Values.TravelMinutes != travelB {
		t.Fatal("same event ID from source B overwrote or merged source A data")
	}

	movedStart := start.Add(time.Hour)
	movedEnd := end.Add(time.Hour)
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.calendar_occurrences SET start_at = $1, end_at = $2
WHERE source_id = $3 AND calendar_id = $4 AND occurrence_id = $5`, movedStart, movedEnd, sourceA, calendarID, occurrenceID); err != nil {
		t.Fatalf("change synthetic occurrence: %v", err)
	}
	changedSnapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: &movedStart, EndAt: &movedEnd, Location: &location}
	if _, err := service.SaveOverride(ctx, keyA, overrideA.Revision, snapshot, domain.OverrideValues{PreparationMinutes: &prep}); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("override was saved against occurrence content changed since confirmation")
	}
	if _, err := service.SaveOverride(ctx, keyA, overrideA.Revision, changedSnapshot, domain.OverrideValues{PreparationMinutes: &prep}); err != nil {
		t.Fatalf("confirm changed occurrence content: %v", err)
	}
	var calendarTimezoneAfter string
	var calendarRevisionAfter int64
	var calendarCursorAfter sql.NullString
	if err := repository.pool.QueryRow(ctx, `
SELECT display_timezone, revision, scheduler_source_cursor::text
FROM public.calendar_preferences WHERE singleton`).Scan(&calendarTimezoneAfter, &calendarRevisionAfter, &calendarCursorAfter); err != nil {
		t.Fatalf("read calendar preference state after planning writes: %v", err)
	}
	if calendarTimezoneAfter != calendarTimezoneBefore || calendarRevisionAfter != calendarRevisionBefore || calendarCursorAfter != calendarCursorBefore {
		t.Fatal("planning writes changed calendar preferences or scheduler cursor")
	}
	if err := assertSourceGeneration(ctx, repository, sourceA, calendarID, 7); err != nil {
		t.Fatalf("planning storage changed source generation: %v", err)
	}

	if err := service.DeleteRoute(ctx, route.ID, route.Revision); err != nil {
		t.Fatalf("delete route: %v", err)
	}
	if err := assertHistoryWindow(ctx, repository, "route", route.ID, uuid.Nil, "", "", 0, 0, 0); err != nil {
		t.Fatalf("route history did not cascade on route deletion: %v", err)
	}
	deleted, err := repository.pool.Exec(ctx, `DELETE FROM public.external_sources WHERE id = $1`, sourceA)
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("delete source A: %v", err)
	}
	if _, err := service.GetOverride(ctx, keyA); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("deleting source A did not cascade its override")
	}
	if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceA, calendarID, occurrenceID, 0, 0, 0); err != nil {
		t.Fatalf("source deletion did not cascade override history: %v", err)
	}
	if _, err := service.GetOverride(ctx, keyB); err != nil {
		t.Fatal("deleting source A removed source B's same-ID override")
	}
}

// Contract: Issue #53 / exact-route-alias-identity
// Why: Route identity must preserve exact alias bytes while remaining safe for large values and concurrent writes.
// Risk: Index limits or races can reject valid routes or leave duplicate planning choices.
func TestRouteIdentitySupportsLongAliasesAndConcurrentWrites(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	origin := incompressibleAlias(0x51a7)[:4060] + uuid.NewString()
	destination := incompressibleAlias(0x9c31)[:4060] + uuid.NewString()
	values := domain.RouteValues{OriginAlias: origin, DestinationAlias: destination, Transport: domain.TransportWalk, TravelMinutes: 17}
	route, err := service.CreateRoute(ctx, values)
	if err != nil {
		t.Fatalf("create route with maximum-size aliases: %v", err)
	}
	stored, err := service.GetRoute(ctx, route.ID)
	if err != nil || stored.Values != values {
		t.Fatalf("maximum-size alias bytes did not round-trip: %v", err)
	}
	if _, err := service.CreateRoute(ctx, values); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("duplicate long-alias route identity was accepted")
	}
	otherTransport := values
	otherTransport.Transport = domain.TransportCar
	if _, err := service.CreateRoute(ctx, otherTransport); err != nil {
		t.Fatalf("same aliases with a different transport were rejected: %v", err)
	}
	reverse := values
	reverse.OriginAlias, reverse.DestinationAlias = destination, origin
	if _, err := service.CreateRoute(ctx, reverse); err != nil {
		t.Fatalf("reverse route identity was rejected: %v", err)
	}

	candidateValues := domain.RouteValues{OriginAlias: "candidate-" + uuid.NewString(), DestinationAlias: "destination", Transport: domain.TransportWalk, TravelMinutes: 4}
	candidate, err := service.CreateRoute(ctx, candidateValues)
	if err != nil {
		t.Fatalf("create route update candidate: %v", err)
	}
	if _, err := service.UpdateRoute(ctx, candidate.ID, candidate.Revision, values); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("route update accepted an existing identity")
	}
	_, err = repository.pool.Exec(ctx, `
UPDATE public.planning_routes
SET origin_alias = $1, destination_alias = $2, transport = $3
WHERE route_id = $4`, origin, destination, values.Transport, candidate.ID)
	if postgresSQLState(err) != "23P01" {
		t.Fatalf("runtime direct UPDATE did not reject duplicate identity with exclusion violation: %v", err)
	}
	unchanged, err := service.GetRoute(ctx, candidate.ID)
	if err != nil || unchanged.Revision != candidate.Revision || unchanged.Values != candidateValues {
		t.Fatalf("rejected duplicate update changed the route: %v", err)
	}
	if err := assertHistoryWindow(ctx, repository, "route", candidate.ID, uuid.Nil, "", "", 1, 1, 1); err != nil {
		t.Fatalf("rejected route update changed history: %v", err)
	}

	parallelValues := domain.RouteValues{
		OriginAlias: "parallel-origin-" + uuid.NewString(), DestinationAlias: "parallel-destination-" + uuid.NewString(),
		Transport: domain.TransportTransit, TravelMinutes: 8,
	}
	start := make(chan struct{})
	results := make(chan struct {
		route domain.Route
		err   error
	}, 2)
	for range 2 {
		go func() {
			<-start
			created, err := service.CreateRoute(ctx, parallelValues)
			results <- struct {
				route domain.Route
				err   error
			}{route: created, err: err}
		}()
	}
	close(start)
	var winner domain.Route
	createdCount, conflictCount := 0, 0
	for range 2 {
		result := <-results
		if result.err == nil {
			winner = result.route
			createdCount++
		} else if errors.Is(result.err, domain.ErrConflict) {
			conflictCount++
		} else {
			t.Fatalf("concurrent route creation returned an unexpected error: %v", result.err)
		}
	}
	if createdCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent route creation produced %d successes and %d conflicts", createdCount, conflictCount)
	}
	var matchingRoutes int
	if err := repository.pool.QueryRow(ctx, `
SELECT count(*) FROM public.planning_routes
WHERE origin_alias = $1 AND destination_alias = $2 AND transport = $3`,
		parallelValues.OriginAlias, parallelValues.DestinationAlias, parallelValues.Transport).Scan(&matchingRoutes); err != nil {
		t.Fatalf("count concurrent route identities: %v", err)
	}
	if matchingRoutes != 1 {
		t.Fatal("concurrent route creation left a duplicate identity")
	}
	if err := assertHistoryWindow(ctx, repository, "route", winner.ID, uuid.Nil, "", "", 1, 1, 1); err != nil {
		t.Fatalf("concurrent route creation left incorrect history: %v", err)
	}

	assertConcurrentDirectRouteInsert(ctx, t, repository, domain.RouteValues{
		OriginAlias: "direct-commit-origin-" + uuid.NewString(), DestinationAlias: "direct-commit-destination-" + uuid.NewString(),
		Transport: domain.TransportBicycle, TravelMinutes: 9,
	}, true)
	assertConcurrentDirectRouteInsert(ctx, t, repository, domain.RouteValues{
		OriginAlias: "direct-rollback-origin-" + uuid.NewString(), DestinationAlias: "direct-rollback-destination-" + uuid.NewString(),
		Transport: domain.TransportBicycle, TravelMinutes: 11,
	}, false)
}

func incompressibleAlias(seed uint32) string {
	const length = 4096
	const printable = byte('~' - '!' + 1)
	value := make([]byte, length)
	for index := range value {
		seed = seed*1664525 + 1013904223
		value[index] = '!' + byte(seed>>16)%printable
	}
	return string(value)
}

func assertConcurrentDirectRouteInsert(ctx context.Context, t *testing.T, repository *Repository, values domain.RouteValues, commitFirst bool) {
	t.Helper()
	first, err := repository.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin first direct route transaction: %v", err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	second, err := repository.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin second direct route transaction: %v", err)
	}
	defer func() { _ = second.Rollback(ctx) }()
	insert := `INSERT INTO public.planning_routes (route_id, origin_alias, destination_alias, transport, travel_minutes) VALUES ($1, $2, $3, $4, $5)`
	firstID, secondID := uuid.New(), uuid.New()
	if _, err := first.Exec(ctx, insert, firstID, values.OriginAlias, values.DestinationAlias, values.Transport, int32(values.TravelMinutes)); err != nil {
		t.Fatalf("insert first direct route: %v", err)
	}
	if _, err := second.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatalf("initialize second direct route transaction: %v", err)
	}
	var secondPID int32
	if err := second.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&secondPID); err != nil {
		t.Fatalf("read second route transaction pid: %v", err)
	}
	started := make(chan struct{})
	insertResult := make(chan error, 1)
	go func() {
		close(started)
		_, err := second.Exec(ctx, insert, secondID, values.OriginAlias, values.DestinationAlias, values.Transport, int32(values.TravelMinutes))
		insertResult <- err
	}()
	<-started
	waitForTransactionLock(ctx, t, repository, secondPID)
	if commitFirst {
		if err := first.Commit(ctx); err != nil {
			t.Fatalf("commit first competing route insert: %v", err)
		}
	} else if err := first.Rollback(ctx); err != nil {
		t.Fatalf("rollback first competing route insert: %v", err)
	}
	secondErr := <-insertResult
	if commitFirst {
		if postgresSQLState(secondErr) != "23P01" {
			t.Fatalf("second direct insert after first commit was not rejected by the exclusion constraint: %v", secondErr)
		}
		if err := second.Rollback(ctx); err != nil {
			t.Fatalf("rollback rejected second route transaction: %v", err)
		}
	} else {
		if secondErr != nil {
			t.Fatalf("second direct insert after first rollback failed: %v", secondErr)
		}
		if err := second.Commit(ctx); err != nil {
			t.Fatalf("commit second route after first rollback: %v", err)
		}
	}
	var count int
	if err := repository.pool.QueryRow(ctx, `
SELECT count(*) FROM public.planning_routes
WHERE origin_alias = $1 AND destination_alias = $2 AND transport = $3`, values.OriginAlias, values.DestinationAlias, values.Transport).Scan(&count); err != nil {
		t.Fatalf("count direct route identities after contention: %v", err)
	}
	if count != 1 {
		t.Fatalf("direct route contention left %d matching identities", count)
	}
}

func waitForTransactionLock(ctx context.Context, t *testing.T, repository *Repository, pid int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waitType sql.NullString
		if err := repository.pool.QueryRow(ctx, `SELECT wait_event_type FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&waitType); err != nil {
			t.Fatalf("observe competing PostgreSQL transaction: %v", err)
		}
		if waitType.Valid && waitType.String == "Lock" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("competing PostgreSQL transaction did not enter a lock wait")
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wait for competing PostgreSQL transaction: %v", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func postgresSQLState(err error) string {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		return pgError.Code
	}
	return ""
}

func openTestRepository(t *testing.T) (*Repository, context.Context) {
	t.Helper()
	dsn := os.Getenv("PERSONAL_OS_TEST_DSN")
	if dsn == "" {
		t.Fatal("PERSONAL_OS_TEST_DSN is required for the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	repository, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open PostgreSQL runtime repository: %v", err)
	}
	t.Cleanup(repository.Close)
	return repository, ctx
}

func assertPlanningRuntimePrivileges(t *testing.T, ctx context.Context, repository *Repository) {
	t.Helper()
	var role string
	var schemaCreate, databaseCreate bool
	if err := repository.pool.QueryRow(ctx, `
SELECT current_user, has_schema_privilege(current_user, 'public', 'CREATE'),
       has_database_privilege(current_user, current_database(), 'CREATE')`).Scan(&role, &schemaCreate, &databaseCreate); err != nil {
		t.Fatalf("inspect runtime DDL privileges: %v", err)
	}
	if role != "personal_os_runtime" || schemaCreate || databaseCreate {
		t.Fatal("planning runtime role can perform DDL")
	}
	rows, err := repository.pool.Query(ctx, `
SELECT table_name,
       has_table_privilege(current_user, 'public.' || table_name, 'SELECT'),
       has_table_privilege(current_user, 'public.' || table_name, 'INSERT'),
       has_table_privilege(current_user, 'public.' || table_name, 'UPDATE'),
       has_table_privilege(current_user, 'public.' || table_name, 'DELETE'),
       has_table_privilege(current_user, 'public.' || table_name, 'TRUNCATE')
FROM unnest(ARRAY['planning_preferences', 'planning_routes', 'planning_overrides', 'planning_settings_history', 'planning_occurrence_changes']) AS tables(table_name)`)
	if err != nil {
		t.Fatalf("inspect planning table privileges: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var table string
		var selectAllowed, insertAllowed, updateAllowed, deleteAllowed, truncateAllowed bool
		if err := rows.Scan(&table, &selectAllowed, &insertAllowed, &updateAllowed, &deleteAllowed, &truncateAllowed); err != nil {
			t.Fatalf("read planning table privileges: %v", err)
		}
		if !selectAllowed || !insertAllowed || !updateAllowed || !deleteAllowed || truncateAllowed {
			t.Fatalf("planning table privileges exceed CRUD-only contract for %s", table)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate planning table privileges: %v", err)
	}
	if count != 5 {
		t.Fatal("runtime privilege check did not cover all planning tables")
	}
	var captureSelect, captureInsert, captureUpdate, captureDelete bool
	if err := repository.pool.QueryRow(ctx, `
SELECT has_table_privilege(current_user, 'public.captures', 'SELECT'),
       has_table_privilege(current_user, 'public.captures', 'INSERT'),
       has_table_privilege(current_user, 'public.captures', 'UPDATE'),
       has_table_privilege(current_user, 'public.captures', 'DELETE')`).Scan(&captureSelect, &captureInsert, &captureUpdate, &captureDelete); err != nil {
		t.Fatalf("inspect Capture privileges: %v", err)
	}
	if !captureSelect || !captureInsert || captureUpdate || captureDelete {
		t.Fatal("planning migration changed the existing Capture CRUD boundary")
	}
}

func assertHistoryWindow(ctx context.Context, repository *Repository, kind string, routeID, sourceID uuid.UUID, calendarID, occurrenceID string, expectedCount int, minRevision, maxRevision int64) error {
	var count int
	var minimum, maximum sql.NullInt64
	query := `SELECT count(*), min(revision), max(revision) FROM public.planning_settings_history WHERE target_kind = $1`
	args := []any{kind}
	switch kind {
	case "preferences":
		query += ` AND preferences_singleton IS TRUE`
	case "route":
		query += ` AND route_id = $2`
		args = append(args, routeID)
	case "override":
		query += ` AND source_id = $2 AND calendar_id = $3 AND occurrence_id = $4`
		args = append(args, sourceID, calendarID, occurrenceID)
	}
	if err := repository.pool.QueryRow(ctx, query, args...).Scan(&count, &minimum, &maximum); err != nil {
		return err
	}
	if count != expectedCount {
		return errors.New("unexpected retained planning history count")
	}
	if expectedCount == 0 {
		if minimum.Valid || maximum.Valid {
			return errors.New("empty planning history retained a revision")
		}
		return nil
	}
	if !minimum.Valid || !maximum.Valid || minimum.Int64 != minRevision || maximum.Int64 != maxRevision {
		return errors.New("planning history did not retain the latest revisions")
	}
	return nil
}

func assertSourceGeneration(ctx context.Context, repository *Repository, sourceID uuid.UUID, calendarID string, expected int64) error {
	var generation int64
	if err := repository.pool.QueryRow(ctx, `
SELECT generation FROM public.source_status
WHERE source_id = $1 AND kind = 'events' AND calendar_id = $2`, sourceID, calendarID).Scan(&generation); err != nil {
		return err
	}
	if generation != expected {
		return errors.New("planning storage changed the source generation")
	}
	return nil
}
