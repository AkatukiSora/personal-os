package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Contract: Stage 3 §6.3 / save-occurrence-change-notice
// Why: Saving an occurrence is the only place a real change in start, end, location or date kind can be seen, and the notice must commit or roll back with the update.
// Risk: Missing a change hides a moved commitment; a false notice spams; a notice written outside the transaction leaves an update without its notice.
func TestSaveOccurrenceRecordsOnlyRealChangesAndKeepsNoticeRevisionsAtomic(t *testing.T) {
	repository, ctx := openTestRepository(t)
	sourceUUID, calendarID := uuid.New(), "synthetic-change-calendar"
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.external_sources (id, kind, label, connection_state, enabled)
VALUES ($1, 'google_calendar', 'Synthetic change source', 'connected', true)`, sourceUUID); err != nil {
		t.Fatalf("create synthetic source: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := repository.pool.Exec(cleanup, `DELETE FROM public.external_sources WHERE id = $1`, sourceUUID); err != nil {
			t.Errorf("remove synthetic source: %v", err)
		}
	})
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_calendars (source_id, calendar_id, access_role, selected) VALUES ($1, $2, 'reader', true)`, sourceUUID, calendarID); err != nil {
		t.Fatalf("create synthetic calendar: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_status (source_id, kind, calendar_id, generation, revision, auth_epoch)
VALUES ($1, 'events', $2, 1, 1, 0)`, sourceUUID, calendarID); err != nil {
		t.Fatalf("create synthetic event generation: %v", err)
	}
	sourceID, occurrenceID := sourcedomain.ID(sourceUUID), "change-event"
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Microsecond)
	end := start.Add(time.Hour)

	build := func(location string, start, end time.Time) calendardomain.Occurrence {
		occurrence := timedOccurrence(sourceID, calendarID, occurrenceID, start, end, 1)
		occurrence.Location = &location
		return occurrence
	}
	save := func(occurrence calendardomain.Occurrence) {
		t.Helper()
		if err := repository.SaveOccurrence(ctx, occurrence, 1, 0, 1); err != nil {
			t.Fatalf("save occurrence: %v", err)
		}
	}
	type notice struct {
		found                          bool
		beforeKind, afterKind          string
		beforeLocation, afterLocation  string
		revision, acknowledgedRevision int64
	}
	read := func() notice {
		t.Helper()
		var row notice
		var beforeLocation, afterLocation *string
		err := repository.pool.QueryRow(ctx, `
SELECT before_snapshot->>'kind', after_snapshot->>'kind', before_snapshot->>'location', after_snapshot->>'location',
       notice_revision, acknowledged_revision
FROM public.planning_occurrence_changes
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, occurrenceID).Scan(
			&row.beforeKind, &row.afterKind, &beforeLocation, &afterLocation, &row.revision, &row.acknowledgedRevision)
		if errors.Is(err, pgx.ErrNoRows) {
			return notice{}
		}
		if err != nil {
			t.Fatalf("read change notice: %v", err)
		}
		row.found = true
		if beforeLocation != nil {
			row.beforeLocation = *beforeLocation
		}
		if afterLocation != nil {
			row.afterLocation = *afterLocation
		}
		return row
	}
	// Acknowledging belongs to the notice-closing route; this stands in for that person action.
	acknowledge := func() {
		t.Helper()
		if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_occurrence_changes SET acknowledged_revision = notice_revision
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, occurrenceID); err != nil {
			t.Fatalf("acknowledge change notice: %v", err)
		}
	}

	save(build("Room A", start, end))
	if read().found {
		t.Fatal("the first save of an occurrence created a notice")
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.planning_overrides
    (source_id, calendar_id, occurrence_id, preparation_minutes, confirmed_kind, confirmed_start_at, confirmed_end_at)
VALUES ($1, $2, $3, 10, 'timed', $4, $5)`, sourceUUID, calendarID, occurrenceID, start, end); err != nil {
		t.Fatalf("create synthetic override: %v", err)
	}

	title, updatedAt := "A new title", time.Now().UTC().Truncate(time.Microsecond)
	retitled := build("Room A", start.In(time.FixedZone("JST", 9*60*60)), end.In(time.FixedZone("JST", 9*60*60)))
	retitled.Summary, retitled.ProviderUpdatedAt = &title, &updatedAt
	save(retitled)
	if read().found {
		t.Fatal("a title, provider-time or offset-notation change created a notice")
	}

	save(build("Room B", start, end))
	if got := read(); !got.found || got.revision != 1 || got.acknowledgedRevision != 0 || got.beforeLocation != "Room A" || got.afterLocation != "Room B" ||
		got.beforeKind != "timed" || got.afterKind != "timed" {
		t.Fatalf("first change was not recorded as unread revision 1: %+v", got)
	}
	save(build("Room C", start.Add(30*time.Minute), end.Add(30*time.Minute)))
	if got := read(); got.revision != 2 || got.beforeLocation != "Room A" || got.afterLocation != "Room C" {
		t.Fatalf("a second unread change must keep the first before and the latest after: %+v", got)
	}
	save(build("Room A", start, end))
	if got := read(); got.revision != 3 || got.acknowledgedRevision != 0 || got.beforeLocation != "Room A" || got.afterLocation != "Room A" {
		t.Fatalf("a change that returned to the original content must stay unread: %+v", got)
	}

	acknowledge()
	save(build("Room D", start, end))
	acknowledge()
	save(build("Room E", start, end))
	if got := read(); got.revision != 5 || got.acknowledgedRevision != 4 || got.beforeLocation != "Room D" || got.afterLocation != "Room E" {
		t.Fatalf("a change after an acknowledgement must replace the comparison and stay unread: %+v", got)
	}

	save(allDayOccurrence(sourceID, calendarID, occurrenceID, "2027-02-01", "2027-02-02", 1))
	if got := read(); got.revision != 6 || got.beforeKind != "timed" || got.afterKind != "all_day" {
		t.Fatalf("a timed to all-day change was not recorded: %+v", got)
	}
	save(build("Room E", start, end))
	if got := read(); got.revision != 7 || got.afterKind != "timed" {
		t.Fatalf("an all-day to timed change was not recorded: %+v", got)
	}
	var preparation int32
	var overrideRevision int64
	if err := repository.pool.QueryRow(ctx, `
SELECT preparation_minutes, revision FROM public.planning_overrides
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, occurrenceID).Scan(&preparation, &overrideRevision); err != nil || preparation != 10 || overrideRevision != 1 {
		t.Fatalf("the saved override did not survive the occurrence changes unchanged: %v", err)
	}

	providerTime := time.Now().UTC().Truncate(time.Microsecond)
	current := build("Room E", start, end)
	current.ProviderUpdatedAt = &providerTime
	save(current)
	if got := read(); got.revision != 7 {
		t.Fatalf("an unchanged re-fetch changed the notice: %+v", got)
	}
	stale := build("Stale room", start.Add(time.Hour), end.Add(time.Hour))
	olderThanStored := providerTime.Add(-time.Hour)
	stale.ProviderUpdatedAt = &olderThanStored
	save(stale)
	timeout := calendardomain.ErrorTimeout
	unknown := calendardomain.Occurrence{
		SourceID: sourceUUID, CalendarID: calendarID, OccurrenceID: occurrenceID,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupUnknown, Error: &timeout, LastGeneration: 1,
	}
	save(unknown)
	if got := read(); got.revision != 7 || got.afterLocation != "Room E" {
		t.Fatalf("an older provider response or an unknown lookup changed the notice: %+v", got)
	}

	for name, call := range map[string]func() error{
		"old generation": func() error {
			occurrence := build("Never stored", start, end)
			occurrence.LastGeneration = 2
			return repository.SaveOccurrence(ctx, occurrence, 1, 0, 2)
		},
		"old auth epoch": func() error { return repository.SaveOccurrence(ctx, build("Never stored", start, end), 1, 1, 1) },
	} {
		if err := call(); !errors.Is(err, sourcedomain.ErrConflict) {
			t.Fatalf("%s was not rejected: %v", name, err)
		}
	}
	if got := read(); got.revision != 7 {
		t.Fatalf("a rejected save changed the notice: %+v", got)
	}

	if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_occurrence_changes SET notice_revision = 9223372036854775807, acknowledged_revision = 9223372036854775807
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, occurrenceID); err != nil {
		t.Fatalf("prepare a notice that cannot advance: %v", err)
	}
	if err := repository.SaveOccurrence(ctx, build("Rolled back", start, end), 1, 0, 1); err == nil {
		t.Fatal("a failed notice write did not fail the save")
	}
	stored, err := repository.GetOccurrence(ctx, sourceUUID, calendarID, occurrenceID)
	if err != nil || stored.Location == nil || *stored.Location != "Room E" {
		t.Fatalf("the occurrence update was not rolled back with the failed notice: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_occurrence_changes SET notice_revision = 7, acknowledged_revision = 0
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, occurrenceID); err != nil {
		t.Fatalf("restore the notice revision: %v", err)
	}

	cancelled := build("Cancelled room", start.Add(2*time.Hour), end.Add(2*time.Hour))
	cancelled.ProviderStatus = calendardomain.ProviderCancelled
	save(cancelled)
	if got := read(); got.revision != 7 {
		t.Fatalf("an update to a cancelled row created a notice: %+v", got)
	}

	if _, err := repository.pool.Exec(ctx, `
DELETE FROM public.calendar_occurrences WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, occurrenceID); err != nil {
		t.Fatalf("delete occurrence: %v", err)
	}
	if read().found {
		t.Fatal("deleting the occurrence did not delete its notice")
	}

	// An occurrence first seen as an unknown placeholder (a failed re-check) has no
	// earlier content, so its first real value must not look like a move.
	placeholderID := "placeholder-event"
	noticeCount := func() int {
		t.Helper()
		var count int
		if err := repository.pool.QueryRow(ctx, `
SELECT count(*) FROM public.planning_occurrence_changes
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, sourceUUID, calendarID, placeholderID).Scan(&count); err != nil {
			t.Fatalf("count placeholder notices: %v", err)
		}
		return count
	}
	save(calendardomain.Occurrence{
		SourceID: sourceUUID, CalendarID: calendarID, OccurrenceID: placeholderID,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupUnknown, Error: &timeout, LastGeneration: 1,
	})
	first, firstLocation := timedOccurrence(sourceID, calendarID, placeholderID, start, end, 1), "Room A"
	first.Location = &firstLocation
	save(first)
	if noticeCount() != 0 {
		t.Fatal("the first real value after an unknown placeholder created a notice")
	}
	moved, movedLocation := timedOccurrence(sourceID, calendarID, placeholderID, start, end, 1), "Room B"
	moved.Location = &movedLocation
	save(moved)
	if noticeCount() != 1 {
		t.Fatal("a real change after the placeholder was filled did not create a notice")
	}
}
