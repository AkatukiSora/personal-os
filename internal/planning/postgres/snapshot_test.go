package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/planning/application"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcepostgres "github.com/AkatukiSora/personal-os/internal/source/postgres"
	"github.com/google/uuid"
)

func seedSnapshotSource(t *testing.T, ctx context.Context, repository *Repository, calendars map[string]bool) uuid.UUID {
	t.Helper()
	sourceID := uuid.New()
	if _, err := repository.pool.Exec(ctx, `INSERT INTO public.external_sources (id, kind, label) VALUES ($1, 'google_calendar', 'Synthetic snapshot source')`, sourceID); err != nil {
		t.Fatalf("create synthetic source: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := repository.pool.Exec(cleanup, `DELETE FROM public.external_sources WHERE id = $1`, sourceID); err != nil {
			t.Errorf("remove synthetic source: %v", err)
		}
	})
	for calendarID, selected := range calendars {
		if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_calendars (source_id, calendar_id, name, access_role, selected)
VALUES ($1, $2, 'Synthetic calendar', 'reader', $3)`, sourceID, calendarID, selected); err != nil {
			t.Fatalf("create synthetic calendar: %v", err)
		}
	}
	return sourceID
}

func seedTimedOccurrence(t *testing.T, ctx context.Context, repository *Repository, key domain.OccurrenceKey, start, end time.Time, location *string) {
	t.Helper()
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.calendar_occurrences
    (source_id, calendar_id, occurrence_id, location, start_at, end_at, provider_status, self_response)
VALUES ($1, $2, $3, $4, $5, $6, 'confirmed', 'accepted')`, key.SourceID, key.CalendarID, key.OccurrenceID, location, start, end); err != nil {
		t.Fatalf("create synthetic occurrence: %v", err)
	}
}

func seedNotice(t *testing.T, ctx context.Context, repository *Repository, key domain.OccurrenceKey, noticeRevision, acknowledgedRevision int64) {
	t.Helper()
	before, err := json.Marshal(calendardomain.NewChangeSnapshot(nil, nil, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2027, 1, 15, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	after, err := json.Marshal(calendardomain.NewChangeSnapshot(&start, &end, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.planning_occurrence_changes
    (source_id, calendar_id, occurrence_id, before_snapshot, after_snapshot, notice_revision, acknowledged_revision)
VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6, $7)`, key.SourceID, key.CalendarID, key.OccurrenceID, string(before), string(after), noticeRevision, acknowledgedRevision); err != nil {
		t.Fatalf("create synthetic change notice: %v", err)
	}
}

// Contract: ADR-0097 / usual-origin-and-explicit-unknown
// Why: The usual origin and the per-event "unknown" must persist as distinct values and be exclusive in the database itself.
// Risk: Losing the explicit unknown, or letting it coexist with an alias or no-travel, makes a retained setting mean two things.
func TestRepositoryStoresUsualOriginAndExplicitUnknownOrigin(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)

	current, err := service.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("read preferences: %v", err)
	}
	usual := "Usual place " + uuid.NewString()
	saved, err := service.SavePreferences(ctx, current.Revision, domain.PreferenceValues{OriginAlias: &usual})
	if err != nil || saved.OriginAlias == nil || *saved.OriginAlias != usual {
		t.Fatalf("usual origin did not persist: %v", err)
	}
	t.Cleanup(func() {
		reset, err := service.GetPreferences(context.Background())
		if err == nil {
			_, err = service.SavePreferences(context.Background(), reset.Revision, domain.PreferenceValues{})
		}
		if err != nil {
			t.Errorf("restore preferences: %v", err)
		}
	})
	unsetOrigin, err := service.SavePreferences(ctx, saved.Revision, domain.PreferenceValues{})
	if err != nil || unsetOrigin.OriginAlias != nil {
		t.Fatalf("an unset usual origin did not read back as unset: %v", err)
	}

	calendarID := "synthetic-calendar"
	sourceID := seedSnapshotSource(t, ctx, repository, map[string]bool{calendarID: true})
	key := domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: "origin-event"}
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	end := start.Add(time.Hour)
	seedTimedOccurrence(t, ctx, repository, key, start, end, nil)
	snapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: &start, EndAt: &end}

	unknown, err := service.SaveOverride(ctx, key, 0, snapshot, domain.OverrideValues{OriginUnknown: true})
	if err != nil || !unknown.Values.OriginUnknown || unknown.Values.OriginAlias != nil {
		t.Fatalf("explicit unknown origin did not persist: %v", err)
	}
	stored, err := service.GetOverride(ctx, key)
	if err != nil || !stored.Values.OriginUnknown {
		t.Fatalf("explicit unknown origin did not read back: %v", err)
	}

	update := func(set string) string {
		_, err := repository.pool.Exec(ctx, `UPDATE public.planning_overrides SET `+set+` WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
			key.SourceID, key.CalendarID, key.OccurrenceID)
		return postgresSQLState(err)
	}
	if code := update(`origin_alias = 'Direct alias'`); code != "23514" {
		t.Fatalf("the database accepted an alias beside explicit unknown (state %q)", code)
	}
	if code := update(`travel_required = false`); code != "23514" {
		t.Fatalf("the database accepted no-travel beside explicit unknown (state %q)", code)
	}

	if err := service.DeleteOverride(ctx, key, unknown.Revision); err != nil {
		t.Fatalf("reset override: %v", err)
	}
	reset, err := service.GetOverride(ctx, key)
	if err != nil || reset.Values.OriginUnknown || reset.Revision != unknown.Revision+1 {
		t.Fatalf("reset must clear the explicit unknown in a new revision: %v", err)
	}
	alias := "Event origin"
	resaved, err := service.SaveOverride(ctx, key, reset.Revision, snapshot, domain.OverrideValues{OriginAlias: &alias})
	if err != nil || resaved.Values.OriginUnknown || resaved.Values.OriginAlias == nil || *resaved.Values.OriginAlias != alias {
		t.Fatalf("saving an alias after reset failed or kept the unknown flag: %v", err)
	}
}

// Contract: Stage 3 §6.1 / one-snapshot-read
// Why: The Calendar candidates, their per-row quality, the planning inputs and one page of unread notices must come from the same selection the existing overview makes.
// Risk: A different selection or a join by event ID alone shows the wrong event times, hides a change, or applies another Calendar's override.
func TestReadCalendarSnapshotReturnsCandidatesInputsAndUnreadNoticePages(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	sourceRepository, err := sourcepostgres.Open(ctx, os.Getenv("PERSONAL_OS_TEST_DSN"))
	if err != nil {
		t.Fatalf("open source repository for the selection comparison: %v", err)
	}
	t.Cleanup(sourceRepository.Close)

	suffix := uuid.NewString()
	usual, event, office := "Usual-"+suffix, "Cafe-"+suffix, "Office-"+suffix
	current, err := service.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("read preferences: %v", err)
	}
	prefs, err := service.SavePreferences(ctx, current.Revision, domain.PreferenceValues{OriginAlias: &usual})
	if err != nil {
		t.Fatalf("save usual origin: %v", err)
	}
	t.Cleanup(func() {
		reset, err := service.GetPreferences(context.Background())
		if err == nil {
			_, err = service.SavePreferences(context.Background(), reset.Revision, domain.PreferenceValues{})
		}
		if err != nil {
			t.Errorf("restore preferences: %v", err)
		}
	})
	routes := map[string]domain.Route{}
	for name, values := range map[string]domain.RouteValues{
		"event walk":      {OriginAlias: event, DestinationAlias: office, Transport: domain.TransportWalk, TravelMinutes: 11},
		"event car":       {OriginAlias: event, DestinationAlias: office, Transport: domain.TransportCar, TravelMinutes: 5},
		"usual walk":      {OriginAlias: usual, DestinationAlias: office, Transport: domain.TransportWalk, TravelMinutes: 9},
		"unrelated route": {OriginAlias: "Other-" + suffix, DestinationAlias: "Place-" + suffix, Transport: domain.TransportWalk, TravelMinutes: 3},
	} {
		route, err := service.CreateRoute(ctx, values)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		routes[name] = route
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, route := range routes {
			if _, err := repository.pool.Exec(cleanup, `DELETE FROM public.planning_routes WHERE route_id = $1`, route.ID); err != nil {
				t.Errorf("remove synthetic route: %v", err)
			}
		}
	})
	shown, hidden := "shown-calendar", "unselected-calendar"
	sourceA := seedSnapshotSource(t, ctx, repository, map[string]bool{shown: true, hidden: false})
	sourceB := seedSnapshotSource(t, ctx, repository, map[string]bool{shown: true})
	now := time.Now().UTC().Truncate(time.Microsecond)
	keyOf := func(sourceID uuid.UUID, calendarID, occurrenceID string) domain.OccurrenceKey {
		return domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID}
	}
	expectedNotices := map[domain.OccurrenceKey]bool{}
	for index := 0; index < 22; index++ {
		key := keyOf(sourceA, shown, "e"+string(rune('a'+index)))
		start := now.Add(time.Duration(index+1) * time.Hour)
		var location *string
		if index == 0 {
			location = &office
		}
		seedTimedOccurrence(t, ctx, repository, key, start, start.Add(time.Hour), location)
		if index == 5 {
			seedNotice(t, ctx, repository, key, 1, 1)
			continue
		}
		seedNotice(t, ctx, repository, key, 2, 0)
		expectedNotices[key] = true
	}
	sameID := keyOf(sourceB, shown, "ea")
	seedTimedOccurrence(t, ctx, repository, sameID, now.Add(30*time.Minute), now.Add(90*time.Minute), &office)

	ended := keyOf(sourceA, shown, "ended-event")
	seedTimedOccurrence(t, ctx, repository, ended, now.Add(-3*time.Hour), now.Add(-2*time.Hour), nil)
	seedNotice(t, ctx, repository, ended, 1, 0)
	expectedNotices[ended] = true
	cancelled := keyOf(sourceA, shown, "cancelled-event")
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.calendar_occurrences (source_id, calendar_id, occurrence_id, provider_status, self_response)
VALUES ($1, $2, $3, 'cancelled', 'unknown')`, cancelled.SourceID, cancelled.CalendarID, cancelled.OccurrenceID); err != nil {
		t.Fatalf("create synthetic cancelled occurrence: %v", err)
	}
	seedNotice(t, ctx, repository, cancelled, 1, 0)
	expectedNotices[cancelled] = true
	allDay := keyOf(sourceA, shown, "all-day-event")
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.calendar_occurrences (source_id, calendar_id, occurrence_id, start_date, end_date, provider_status, self_response)
VALUES ($1, $2, $3, $4, $5, 'confirmed', 'accepted')`, allDay.SourceID, allDay.CalendarID, allDay.OccurrenceID,
		now.AddDate(0, 0, 40).Format("2006-01-02"), now.AddDate(0, 0, 41).Format("2006-01-02")); err != nil {
		t.Fatalf("create synthetic all-day occurrence: %v", err)
	}
	seedNotice(t, ctx, repository, allDay, 3, 1)
	expectedNotices[allDay] = true
	unselected := keyOf(sourceA, hidden, "hidden-event")
	seedTimedOccurrence(t, ctx, repository, unselected, now.Add(2*time.Hour), now.Add(3*time.Hour), nil)
	seedNotice(t, ctx, repository, unselected, 1, 0)

	first := keyOf(sourceA, shown, "ea")
	prep := domain.Minutes(7)
	firstSnapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: timePointer(now.Add(time.Hour)), EndAt: timePointer(now.Add(2 * time.Hour)), Location: &office}
	if _, err := service.SaveOverride(ctx, first, 0, firstSnapshot, domain.OverrideValues{PreparationMinutes: &prep, OriginAlias: &event}); err != nil {
		t.Fatalf("save override for the first occurrence: %v", err)
	}

	snapshot, err := repository.ReadCalendarSnapshot(ctx, now, nil)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	overview, err := sourceRepository.GetCalendarOverview(ctx, now)
	if err != nil {
		t.Fatalf("read existing overview: %v", err)
	}
	upcomingKeys := func(items []sourceapplication.CalendarOccurrence) []domain.OccurrenceKey {
		keys := make([]domain.OccurrenceKey, 0, len(items))
		for _, item := range items {
			keys = append(keys, keyOf(item.Occurrence.SourceID, item.Occurrence.CalendarID, item.Occurrence.OccurrenceID))
		}
		return keys
	}
	got, want := upcomingKeys(snapshot.Upcoming), upcomingKeys(overview.Occurrences)
	if len(got) != 20 || !snapshot.MoreUpcoming || len(got) != len(want) || overview.More != snapshot.MoreUpcoming || len(snapshot.Statuses) != len(overview.Statuses) {
		t.Fatalf("candidate count, more flag or status list differ from the existing overview: %d/%d", len(got), len(want))
	}
	for index := range got {
		if got[index] != want[index] {
			t.Fatalf("candidate %d differs from the existing overview selection or order", index)
		}
	}
	if snapshot.Planning.OriginAlias == nil || *snapshot.Planning.OriginAlias != usual || snapshot.Planning.Revision != prefs.Revision ||
		snapshot.Calendar.DisplayTimezone == "" {
		t.Fatal("planning or Calendar preferences were not read")
	}
	if len(snapshot.Overrides) != 1 || snapshot.Overrides[0].Key != first {
		t.Fatalf("overrides must be limited to the displayed occurrences and keyed by source (got %d)", len(snapshot.Overrides))
	}
	routeIDs := map[uuid.UUID]bool{}
	for _, route := range snapshot.Routes {
		routeIDs[route.ID] = true
	}
	if !routeIDs[routes["event walk"].ID] || !routeIDs[routes["event car"].ID] || !routeIDs[routes["usual walk"].ID] || routeIDs[routes["unrelated route"].ID] {
		t.Fatalf("routes must be the ones matching displayed origin and destination pairs, for every transport: %d returned", len(snapshot.Routes))
	}

	if len(snapshot.Notices) != 20 || !snapshot.MoreNotices {
		t.Fatalf("first notice page has %d rows (more=%t), want 20 and more", len(snapshot.Notices), snapshot.MoreNotices)
	}
	last := snapshot.Notices[19].Occurrence.Occurrence
	secondPage, err := repository.ReadCalendarSnapshot(ctx, now, &domain.OccurrenceKey{SourceID: last.SourceID, CalendarID: last.CalendarID, OccurrenceID: last.OccurrenceID})
	if err != nil {
		t.Fatalf("read second notice page: %v", err)
	}
	seen := map[domain.OccurrenceKey]application.StoredNotice{}
	for _, notice := range append(append([]application.StoredNotice{}, snapshot.Notices...), secondPage.Notices...) {
		occurrence := notice.Occurrence.Occurrence
		key := keyOf(occurrence.SourceID, occurrence.CalendarID, occurrence.OccurrenceID)
		if _, duplicate := seen[key]; duplicate {
			t.Fatal("a notice appeared on two pages")
		}
		if notice.NoticeRevision <= notice.AcknowledgedRevision {
			t.Fatal("an acknowledged notice was returned as unread")
		}
		seen[key] = notice
	}
	if secondPage.MoreNotices || len(seen) != len(expectedNotices) {
		t.Fatalf("notice pages returned %d unread rows, want %d with no further page", len(seen), len(expectedNotices))
	}
	for key := range expectedNotices {
		if _, ok := seen[key]; !ok {
			t.Fatal("an unread notice was missing from the pages")
		}
	}
	if seen[cancelled].Occurrence.Occurrence.ProviderStatus != calendardomain.ProviderCancelled || seen[allDay].NoticeRevision != 3 || seen[allDay].AcknowledgedRevision != 1 ||
		seen[ended].Occurrence.Occurrence.EndAt == nil || seen[ended].After.Kind != calendardomain.ChangeTimed || seen[ended].Before.Kind != calendardomain.ChangeMissing {
		t.Fatal("cancelled, ended or all-day notices lost their state, revisions or before/after snapshots")
	}
	if _, hiddenShown := seen[unselected]; hiddenShown {
		t.Fatal("a notice for an unselected Calendar was shown")
	}

	if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_occurrence_changes SET before_snapshot = '{}'::jsonb
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, first.SourceID, first.CalendarID, first.OccurrenceID); err != nil {
		t.Fatalf("corrupt a synthetic notice: %v", err)
	}
	if corrupt, err := repository.ReadCalendarSnapshot(ctx, now, nil); !errors.Is(err, domain.ErrCorrupt) || len(corrupt.Upcoming) != 0 {
		t.Fatalf("a corrupt stored notice must fail the whole read, got %v", err)
	}
}

func timePointer(value time.Time) *time.Time { return &value }
