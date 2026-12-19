package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/planning/application"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type storedOccurrence struct {
	location                     sql.NullString
	providerStatus, lookupState  string
	confirmedAt, lastConfirmedAt sql.NullTime
	lastConfirmedGeneration      sql.NullInt64
	lastGeneration               int64
}

func readStoredOccurrence(t *testing.T, ctx context.Context, repository *Repository, key domain.OccurrenceKey) storedOccurrence {
	t.Helper()
	var stored storedOccurrence
	if err := repository.pool.QueryRow(ctx, `
SELECT location, provider_status, lookup_state, confirmed_at, last_confirmed_at, last_confirmed_generation, last_generation
FROM public.calendar_occurrences WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
		key.SourceID, key.CalendarID, key.OccurrenceID).Scan(&stored.location, &stored.providerStatus, &stored.lookupState,
		&stored.confirmedAt, &stored.lastConfirmedAt, &stored.lastConfirmedGeneration, &stored.lastGeneration); err != nil {
		t.Fatalf("read synthetic occurrence: %v", err)
	}
	return stored
}

type storedNotice struct {
	before, after                        string
	noticeRevision, acknowledgedRevision int64
	changedAt                            time.Time
}

func readStoredNotice(t *testing.T, ctx context.Context, repository *Repository, key domain.OccurrenceKey) storedNotice {
	t.Helper()
	var stored storedNotice
	if err := repository.pool.QueryRow(ctx, `
SELECT before_snapshot::text, after_snapshot::text, notice_revision, acknowledged_revision, changed_at
FROM public.planning_occurrence_changes WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
		key.SourceID, key.CalendarID, key.OccurrenceID).Scan(&stored.before, &stored.after, &stored.noticeRevision, &stored.acknowledgedRevision, &stored.changedAt); err != nil {
		t.Fatalf("read synthetic change notice: %v", err)
	}
	return stored
}

func minutesValue(value int32) *domain.Minutes {
	minutes := domain.Minutes(value)
	return &minutes
}

func requireOverrideError(t *testing.T, label string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: error = %v, want %v", label, err, want)
	}
}

// Contract: Stage 3 §7.3 / restore-as-new-revision
// Why: Restoring must copy the stored values of an earlier version into the next revision of the same override, keep the explicit zero, the unset values and the pinned unknown origin, and record the occurrence as it is now rather than as it was.
// Risk: A restore that rewrites history, takes values from anywhere else, or brings back the old confirmed content makes the person's earlier choice mean something different today.
func TestRestoreOverrideAddsARevisionFromStoredHistory(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	calendarID := "synthetic-calendar"
	sourceID := seedSnapshotSource(t, ctx, repository, map[string]bool{calendarID: true})
	key := domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: "restore-event"}
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	end := start.Add(time.Hour)
	office, moved, home := "Office", "Other building", "Home"
	seedTimedOccurrence(t, ctx, repository, key, start, end, &office)
	seedNotice(t, ctx, repository, key, 2, 0)
	officeSnapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: &start, EndAt: &end, Location: &office}
	movedSnapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: &start, EndAt: &end, Location: &moved}

	first, err := service.SaveOverride(ctx, key, 0, officeSnapshot, domain.OverrideValues{TravelMinutes: minutesValue(0), OriginUnknown: true})
	if err != nil {
		t.Fatalf("save version 1: %v", err)
	}
	second, err := service.SaveOverride(ctx, key, first.Revision, officeSnapshot, domain.OverrideValues{PreparationMinutes: minutesValue(20), TravelMinutes: minutesValue(15), OriginAlias: &home})
	if err != nil {
		t.Fatalf("save version 2: %v", err)
	}
	if err := service.DeleteOverride(ctx, key, second.Revision); err != nil {
		t.Fatalf("reset to version 3: %v", err)
	}
	reset, err := service.GetOverride(ctx, key)
	if err != nil || reset.Revision != 3 {
		t.Fatalf("reset did not keep the override at revision 3: %v", err)
	}
	current, err := service.SaveOverride(ctx, key, reset.Revision, officeSnapshot, domain.OverrideValues{PreparationMinutes: minutesValue(5)})
	if err != nil || current.Revision != 4 {
		t.Fatalf("re-save after reset did not reach revision 4: %v", err)
	}

	// The event moved after the person saved: only the occurrence changed.
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.calendar_occurrences SET location = $4
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, key.SourceID, key.CalendarID, key.OccurrenceID, moved); err != nil {
		t.Fatalf("move synthetic occurrence: %v", err)
	}
	occurrenceBefore, noticeBefore := readStoredOccurrence(t, ctx, repository, key), readStoredNotice(t, ctx, repository, key)

	_, err = service.RestoreOverride(ctx, key, current.Revision, 1, officeSnapshot)
	requireOverrideError(t, "restore against content shown before the move", err, domain.ErrConflict)
	restored, err := service.RestoreOverride(ctx, key, current.Revision, 1, movedSnapshot)
	if err != nil {
		t.Fatalf("restore version 1: %v", err)
	}
	if restored.Revision != 5 || restored.Values.TravelMinutes == nil || *restored.Values.TravelMinutes != 0 || !restored.Values.OriginUnknown ||
		restored.Values.PreparationMinutes != nil || restored.Values.OriginAlias != nil {
		t.Fatalf("restore did not keep the explicit zero, the unset values and the unknown origin: %+v", restored.Values)
	}
	if restored.ConfirmedSnapshot.Location == nil || *restored.ConfirmedSnapshot.Location != moved {
		t.Fatal("restore recorded the old confirmed content instead of the occurrence as it is now")
	}
	history, err := service.GetOverrideHistory(ctx, key)
	if err != nil || !history.Savable || history.Override == nil || history.Override.Revision != 5 || len(history.Versions) != 5 {
		t.Fatalf("history after restore: %v", err)
	}
	for index, want := range []int64{5, 4, 3, 2, 1} {
		if history.Versions[index].Revision != want {
			t.Fatalf("version %d has revision %d, want %d", index, history.Versions[index].Revision, want)
		}
	}
	oldest := history.Versions[4]
	if oldest.Values.TravelMinutes == nil || *oldest.Values.TravelMinutes != 0 || !oldest.Values.OriginUnknown ||
		oldest.Confirmed.Location == nil || *oldest.Confirmed.Location != office {
		t.Fatal("restoring rewrote the earlier version it copied from")
	}
	if occurrenceAfter, noticeAfter := readStoredOccurrence(t, ctx, repository, key), readStoredNotice(t, ctx, repository, key); occurrenceAfter != occurrenceBefore || noticeAfter != noticeBefore {
		t.Fatal("restoring changed the stored occurrence freshness or the unread change notice")
	}

	// Ten versions are kept, current one included; a version that fell out cannot return.
	for revision, travel := restored.Revision, int32(1); revision < 12; revision, travel = revision+1, travel+1 {
		saved, err := service.SaveOverride(ctx, key, revision, movedSnapshot, domain.OverrideValues{TravelMinutes: minutesValue(travel)})
		if err != nil || saved.Revision != revision+1 {
			t.Fatalf("advance to revision %d: %v", revision+1, err)
		}
	}
	if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceID, calendarID, key.OccurrenceID, 10, 3, 12); err != nil {
		t.Fatalf("history after the eleventh version: %v", err)
	}
	_, err = service.RestoreOverride(ctx, key, 12, 1, movedSnapshot)
	requireOverrideError(t, "restore of a version outside the kept history", err, domain.ErrNotFound)
	emptied, err := service.RestoreOverride(ctx, key, 12, 3, movedSnapshot)
	if err != nil || emptied.Revision != 13 || emptied.Values != (domain.OverrideValues{}) {
		t.Fatalf("restoring the reset version did not return every value to inherit as revision 13: %v", err)
	}
	if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceID, calendarID, key.OccurrenceID, 10, 4, 13); err != nil {
		t.Fatalf("history after restoring at the limit: %v", err)
	}
}

// Contract: Stage 3 §7.3 / restore-refusals
// Why: A refused restore must name its cause and change neither the override, its history, nor the notice: stale form, the current version, a missing or another occurrence's version, a damaged history row, and an occurrence that is no longer eligible (where only reset remains).
// Risk: Applying a restore from the wrong occurrence, a damaged row or a changed event silently replaces the person's settings, and a refused one that still writes breaks the history.
func TestRestoreOverrideRefusesWithoutChangingAnything(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	calendarID := "synthetic-calendar"
	sourceID := seedSnapshotSource(t, ctx, repository, map[string]bool{calendarID: true})
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	end := start.Add(time.Hour)
	snapshot := domain.OccurrenceSnapshot{Kind: domain.EventTimed, StartAt: &start, EndAt: &end}
	newKey := func(name string) domain.OccurrenceKey {
		key := domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: name}
		seedTimedOccurrence(t, ctx, repository, key, start, end, nil)
		return key
	}
	key, other, bare := newKey("refuse-event"), newKey("other-event"), newKey("bare-event")
	for revision := int64(0); revision < 4; revision++ {
		if _, err := service.SaveOverride(ctx, key, revision, snapshot, domain.OverrideValues{PreparationMinutes: minutesValue(int32(revision))}); err != nil {
			t.Fatalf("save revision %d: %v", revision+1, err)
		}
	}
	for revision := int64(0); revision < 2; revision++ {
		if _, err := service.SaveOverride(ctx, other, revision, snapshot, domain.OverrideValues{TravelMinutes: minutesValue(int32(revision))}); err != nil {
			t.Fatalf("save other revision %d: %v", revision+1, err)
		}
	}
	assertUnchanged := func(label string) {
		t.Helper()
		stored, err := service.GetOverride(ctx, key)
		if err != nil || stored.Revision != 4 || stored.Values.PreparationMinutes == nil || *stored.Values.PreparationMinutes != 3 {
			t.Fatalf("%s: the override changed", label)
		}
		if err := assertHistoryWindow(ctx, repository, "override", uuid.Nil, sourceID, calendarID, key.OccurrenceID, 4, 1, 4); err != nil {
			t.Fatalf("%s: the history changed: %v", label, err)
		}
	}

	_, err := service.RestoreOverride(ctx, key, 3, 1, snapshot)
	requireOverrideError(t, "stale expected revision", err, domain.ErrConflict)
	assertUnchanged("stale expected revision")
	_, err = service.RestoreOverride(ctx, key, 4, 4, snapshot)
	requireOverrideError(t, "the current version as the target", err, domain.ErrInvalid)
	assertUnchanged("the current version as the target")
	_, err = service.RestoreOverride(ctx, key, 4, 99, snapshot)
	requireOverrideError(t, "a version that does not exist", err, domain.ErrNotFound)
	assertUnchanged("a version that does not exist")
	_, err = service.RestoreOverride(ctx, other, 2, 3, snapshot)
	requireOverrideError(t, "a revision only another occurrence has", err, domain.ErrNotFound)
	if stored, err := service.GetOverride(ctx, other); err != nil || stored.Revision != 2 {
		t.Fatal("a refused restore changed the other occurrence")
	}
	_, err = service.RestoreOverride(ctx, bare, 1, 1, snapshot)
	requireOverrideError(t, "an occurrence without an override", err, domain.ErrNotFound)
	_, err = service.RestoreOverride(ctx, domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: "absent"}, 1, 1, snapshot)
	requireOverrideError(t, "an occurrence that does not exist", err, domain.ErrNotFound)

	damage := func(revision int64, settings string) {
		t.Helper()
		if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_settings_history SET settings = $5::jsonb
WHERE target_kind = 'override' AND source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND revision = $4`,
			key.SourceID, key.CalendarID, key.OccurrenceID, revision, settings); err != nil {
			t.Fatalf("damage stored history: %v", err)
		}
	}
	damage(2, `{"values": {"TravelMinutes": 99999}, "confirmed": {}}`)
	_, err = service.RestoreOverride(ctx, key, 4, 2, snapshot)
	requireOverrideError(t, "a damaged history row", err, domain.ErrCorrupt)
	assertUnchanged("a damaged history row")
	if _, err := service.GetOverrideHistory(ctx, key); !errors.Is(err, domain.ErrCorrupt) {
		t.Fatalf("a damaged history row was shown as a partial or empty history: %v", err)
	}

	if _, err := repository.pool.Exec(ctx, `
UPDATE public.calendar_occurrences SET provider_status = 'cancelled'
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, key.SourceID, key.CalendarID, key.OccurrenceID); err != nil {
		t.Fatalf("cancel synthetic occurrence: %v", err)
	}
	_, err = service.RestoreOverride(ctx, key, 4, 1, snapshot)
	requireOverrideError(t, "an occurrence that is no longer eligible", err, domain.ErrConflict)
	assertUnchanged("an occurrence that is no longer eligible")
	if target, err := service.GetOverrideTarget(ctx, key); err != nil || target.Savable || target.Override == nil || target.Override.Revision != 4 {
		t.Fatalf("a cancelled occurrence was offered for saving or lost its override: %v", err)
	}
	if err := service.DeleteOverride(ctx, key, 4); err != nil {
		t.Fatalf("reset of a cancelled occurrence: %v", err)
	}
	if reset, err := service.GetOverride(ctx, key); err != nil || reset.Revision != 5 || reset.Values != (domain.OverrideValues{}) {
		t.Fatalf("reset of a cancelled occurrence did not add a revision: %v", err)
	}
}

// Contract: Stage 3 §7.3 / route-restore
// Why: A route restore must add a revision with the stored values of that route, refuse an identity another route now holds, and leave the route, its history and other routes untouched when it is refused.
// Risk: A restore that overwrites a newer edit, lands on another route's origin, destination and transport, or damages the 10-version history changes every departure time that uses the route.
func TestRestoreRouteAddsARevisionAndRefusesCollisions(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	suffix := uuid.NewString()
	original := domain.RouteValues{OriginAlias: "Home " + suffix, DestinationAlias: "Office " + suffix, Transport: domain.TransportWalk, TravelMinutes: 0}
	route, err := service.CreateRoute(ctx, original)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	ten, twenty := original, original
	ten.TravelMinutes, twenty.TravelMinutes = 10, 20
	moved := domain.RouteValues{OriginAlias: "Moved " + suffix, DestinationAlias: original.DestinationAlias, Transport: domain.TransportWalk, TravelMinutes: 30}
	for _, values := range []domain.RouteValues{ten, twenty, moved} {
		if route, err = service.UpdateRoute(ctx, route.ID, route.Revision, values); err != nil {
			t.Fatalf("update route: %v", err)
		}
	}
	rival, err := service.CreateRoute(ctx, original)
	if err != nil {
		t.Fatalf("another route may take the identity the first one left: %v", err)
	}

	_, err = service.RestoreRoute(ctx, route.ID, route.Revision, 1)
	requireOverrideError(t, "an identity another route holds", err, domain.ErrConflict)
	if stored, err := service.GetRoute(ctx, route.ID); err != nil || stored.Revision != 4 || stored.Values != moved {
		t.Fatalf("a refused restore changed the route: %v", err)
	}
	if err := assertHistoryWindow(ctx, repository, "route", route.ID, uuid.Nil, "", "", 4, 1, 4); err != nil {
		t.Fatalf("a refused restore changed the history: %v", err)
	}
	if err := service.DeleteRoute(ctx, rival.ID, rival.Revision); err != nil {
		t.Fatalf("delete rival route: %v", err)
	}

	_, err = service.RestoreRoute(ctx, route.ID, 3, 1)
	requireOverrideError(t, "stale expected revision", err, domain.ErrConflict)
	_, err = service.RestoreRoute(ctx, route.ID, 4, 4)
	requireOverrideError(t, "the current version as the target", err, domain.ErrInvalid)
	_, err = service.RestoreRoute(ctx, route.ID, 4, 99)
	requireOverrideError(t, "a version that does not exist", err, domain.ErrNotFound)
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_settings_history SET settings = '{"OriginAlias": ""}'::jsonb
WHERE target_kind = 'route' AND route_id = $1 AND revision = 2`, route.ID); err != nil {
		t.Fatalf("damage stored route history: %v", err)
	}
	_, err = service.RestoreRoute(ctx, route.ID, 4, 2)
	requireOverrideError(t, "a damaged history row", err, domain.ErrCorrupt)
	if _, err := service.GetRouteHistory(ctx, route.ID); !errors.Is(err, domain.ErrCorrupt) {
		t.Fatalf("a damaged route history was shown as a partial or empty history: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_settings_history SET settings = $2::jsonb
WHERE target_kind = 'route' AND route_id = $1 AND revision = 2`, route.ID,
		`{"OriginAlias":"`+ten.OriginAlias+`","DestinationAlias":"`+ten.DestinationAlias+`","Transport":"walk","TravelMinutes":10}`); err != nil {
		t.Fatalf("repair stored route history: %v", err)
	}

	restored, err := service.RestoreRoute(ctx, route.ID, 4, 1)
	if err != nil || restored.Revision != 5 || restored.Values != original || restored.Values.TravelMinutes != 0 {
		t.Fatalf("restore did not add revision 5 with the original values and the explicit zero: %v", err)
	}
	history, err := service.GetRouteHistory(ctx, route.ID)
	if err != nil || history.Route.Revision != 5 || len(history.Versions) != 5 {
		t.Fatalf("route history after restore: %v", err)
	}
	for index, want := range []int64{5, 4, 3, 2, 1} {
		if history.Versions[index].Revision != want {
			t.Fatalf("route version %d has revision %d, want %d", index, history.Versions[index].Revision, want)
		}
	}
	if history.Versions[4].Values != original || history.Versions[1].Values != moved {
		t.Fatal("restoring rewrote earlier route versions")
	}

	if err := service.DeleteRoute(ctx, route.ID, restored.Revision); err != nil {
		t.Fatalf("delete route: %v", err)
	}
	_, err = service.RestoreRoute(ctx, route.ID, 5, 1)
	requireOverrideError(t, "a deleted route", err, domain.ErrNotFound)
	_, err = service.GetRouteHistory(ctx, route.ID)
	requireOverrideError(t, "the history of a deleted route", err, domain.ErrNotFound)
}

// Contract: Stage 3 §6.3 / acknowledge-notice
// Why: Closing a notice must be a compare-and-set on the revision that was shown: the same revision may be closed again, a newer change must stay unread, and only the acknowledged revision may change.
// Risk: Closing the wrong revision hides a schedule change the person has not seen, and touching anything else damages the change summary or the occurrence's freshness.
func TestAcknowledgeChangeClosesOnlyTheShownRevision(t *testing.T) {
	repository, ctx := openTestRepository(t)
	service := application.NewPlanning(repository)
	calendarID := "synthetic-calendar"
	sourceID := seedSnapshotSource(t, ctx, repository, map[string]bool{calendarID: true})
	key := domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: "notice-event"}
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	seedTimedOccurrence(t, ctx, repository, key, start, start.Add(time.Hour), nil)
	seedNotice(t, ctx, repository, key, 2, 0)
	occurrenceBefore, noticeBefore := readStoredOccurrence(t, ctx, repository, key), readStoredNotice(t, ctx, repository, key)

	target, err := service.GetOverrideTarget(ctx, key)
	if err != nil || target.Change == nil || target.Change.NoticeRevision != 2 || target.Change.AcknowledgedRevision != 0 || target.Change.After.StartAt == nil {
		t.Fatalf("an unread notice was not returned with the occurrence: %v", err)
	}
	if reading := readStoredNotice(t, ctx, repository, key); reading != noticeBefore {
		t.Fatal("reading the occurrence acknowledged the notice")
	}

	requireOverrideError(t, "an older revision", service.AcknowledgeChange(ctx, key, 1), domain.ErrConflict)
	if unchanged := readStoredNotice(t, ctx, repository, key); unchanged != noticeBefore {
		t.Fatal("a refused acknowledgement changed the notice")
	}
	if err := service.AcknowledgeChange(ctx, key, 2); err != nil {
		t.Fatalf("acknowledge the shown revision: %v", err)
	}
	closed := readStoredNotice(t, ctx, repository, key)
	want := noticeBefore
	want.acknowledgedRevision = 2
	if closed != want {
		t.Fatalf("acknowledging changed more than the acknowledged revision: %+v", closed)
	}
	if err := service.AcknowledgeChange(ctx, key, 2); err != nil {
		t.Fatalf("repeat the same acknowledgement: %v", err)
	}
	if target, err := service.GetOverrideTarget(ctx, key); err != nil || target.Change != nil {
		t.Fatalf("a closed notice was still returned as unread: %v", err)
	}

	if _, err := repository.pool.Exec(ctx, `
UPDATE public.planning_occurrence_changes SET notice_revision = 3
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`, key.SourceID, key.CalendarID, key.OccurrenceID); err != nil {
		t.Fatalf("record a newer change: %v", err)
	}
	requireOverrideError(t, "a superseded revision", service.AcknowledgeChange(ctx, key, 2), domain.ErrConflict)
	if target, err := service.GetOverrideTarget(ctx, key); err != nil || target.Change == nil || target.Change.NoticeRevision-target.Change.AcknowledgedRevision != 1 {
		t.Fatalf("the newer change did not stay unread: %v", err)
	}
	requireOverrideError(t, "an occurrence without a notice", service.AcknowledgeChange(ctx, domain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: "absent"}, 1), domain.ErrNotFound)
	if occurrenceAfter := readStoredOccurrence(t, ctx, repository, key); occurrenceAfter != occurrenceBefore {
		t.Fatal("acknowledging changed the occurrence's stored freshness or content")
	}
}

// Contract: Stage 3 §7.3 / stored-history-restoration
// Why: Versions are read back from stored JSON, so an old row must restore with the fields it predates unset and any damaged row must be corruption, never a default.
// Risk: Defaulting a damaged row restores values nobody saved, and refusing an old row blocks restoring from the history that already exists.
func TestStoredVersionsRestoreOldRowsAndRejectDamagedOnes(t *testing.T) {
	changedAt := time.Date(2027, 1, 15, 1, 0, 0, 0, time.UTC)
	confirmed := `{"Kind":"timed","StartAt":"2027-01-15T01:00:00Z","EndAt":"2027-01-15T02:00:00Z","StartDate":null,"EndDate":null,"Location":null}`
	old := `{"values":{"PreparationMinutes":null,"MarginMinutes":0,"TravelMinutes":null,"Transport":null,"OriginAlias":null,"DestinationAlias":null,"TravelRequired":null,"ArrivalAdvanceMinutes":null},"confirmed":` + confirmed + `}`
	version, err := decodeOverrideVersion(3, old, changedAt)
	if err != nil || version.Revision != 3 || version.Values.OriginUnknown || version.Values.MarginMinutes == nil || *version.Values.MarginMinutes != 0 ||
		version.Values.PreparationMinutes != nil || version.Confirmed.Location != nil {
		t.Fatalf("a row written before the unknown-origin field did not restore with zero kept and null kept: %v", err)
	}

	damaged := map[string]string{
		"not JSON":             `not json`,
		"empty object":         `{}`,
		"unknown field":        `{"values":{},"confirmed":` + confirmed + `,"extra":1}`,
		"minutes out of range": `{"values":{"TravelMinutes":99999},"confirmed":` + confirmed + `}`,
		"fractional minutes":   `{"values":{"TravelMinutes":1.5},"confirmed":` + confirmed + `}`,
		"exclusive values":     `{"values":{"OriginUnknown":true,"OriginAlias":"Home"},"confirmed":` + confirmed + `}`,
		"all-day confirmation": `{"values":{},"confirmed":{"Kind":"all_day","StartDate":"2027-01-15","EndDate":"2027-01-16"}}`,
		"missing confirmation": `{"values":{}}`,
		"unknown transport":    `{"values":{"Transport":"rocket"},"confirmed":` + confirmed + `}`,
	}
	for name, settings := range damaged {
		if _, err := decodeOverrideVersion(3, settings, changedAt); !errors.Is(err, domain.ErrCorrupt) {
			t.Errorf("%s: error = %v, want corruption", name, err)
		}
	}
	route, err := decodeRouteVersion(2, `{"OriginAlias":"Home","DestinationAlias":"Office","Transport":"walk","TravelMinutes":0}`, changedAt)
	if err != nil || route.Values.TravelMinutes != 0 || route.Values.Transport != domain.TransportWalk {
		t.Fatalf("a stored route did not restore with its explicit zero: %v", err)
	}
	for name, settings := range map[string]string{
		"empty alias":      `{"OriginAlias":"","DestinationAlias":"Office","Transport":"walk","TravelMinutes":1}`,
		"unknown field":    `{"OriginAlias":"Home","DestinationAlias":"Office","Transport":"walk","TravelMinutes":1,"extra":true}`,
		"unknown mode":     `{"OriginAlias":"Home","DestinationAlias":"Office","Transport":"rocket","TravelMinutes":1}`,
		"negative minutes": `{"OriginAlias":"Home","DestinationAlias":"Office","Transport":"walk","TravelMinutes":-1}`,
	} {
		if _, err := decodeRouteVersion(2, settings, changedAt); !errors.Is(err, domain.ErrCorrupt) {
			t.Errorf("route %s: error = %v, want corruption", name, err)
		}
	}
}
