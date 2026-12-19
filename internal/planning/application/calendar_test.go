package application

import (
	"context"
	"errors"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	"github.com/google/uuid"
)

type fakeSnapshotRepository struct {
	snapshot CalendarSnapshot
	err      error
	after    *domain.OccurrenceKey
}

func (r *fakeSnapshotRepository) ReadCalendarSnapshot(_ context.Context, _ time.Time, after *domain.OccurrenceKey) (CalendarSnapshot, error) {
	r.after = after
	return r.snapshot, r.err
}

func plannedCandidate(sourceID uuid.UUID, occurrenceID, location string, start time.Time) sourceapplication.CalendarOccurrence {
	end := start.Add(time.Hour)
	return sourceapplication.CalendarOccurrence{Occurrence: calendardomain.Occurrence{
		SourceID: sourceID, CalendarID: "calendar", OccurrenceID: occurrenceID, Location: &location,
		StartAt: &start, EndAt: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
	}}
}

// Contract: ADR-0097 / calculate-from-current-content
// Why: The view must calculate each occurrence from its current content and the override saved for that exact occurrence, with or without an unread notice.
// Risk: Joining overrides by event ID alone mixes two Calendars, and gating on a notice withholds a departure time the person still needs.
func TestCalendarPlannerCalculatesWithTheOverrideSavedForEachOccurrence(t *testing.T) {
	now := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	start := now.Add(6 * time.Hour)
	home, travel := "Home", domain.Minutes(20)
	sourceA, sourceB := uuid.New(), uuid.New()
	itemA := plannedCandidate(sourceA, "same-event", "Office", start)
	itemB := plannedCandidate(sourceB, "same-event", "Office", start)
	walk := domain.TransportWalk
	unknownOrigin := domain.Override{
		Key:    domain.OccurrenceKey{SourceID: sourceA, CalendarID: "calendar", OccurrenceID: "same-event"},
		Values: domain.OverrideValues{OriginUnknown: true}, Revision: 3,
	}
	repository := &fakeSnapshotRepository{snapshot: CalendarSnapshot{
		Calendar: calendardomain.Preferences{DisplayTimezone: "Asia/Tokyo", Revision: 2},
		Planning: domain.Preferences{PreferenceValues: domain.PreferenceValues{OriginAlias: &home, TravelMinutes: &travel, Transport: &walk}, Revision: 5},
		Upcoming: []sourceapplication.CalendarOccurrence{itemA, itemB}, MoreUpcoming: true,
		Overrides: []domain.Override{unknownOrigin},
		Notices: []StoredNotice{{
			Occurrence: itemA, NoticeRevision: 2, AcknowledgedRevision: 0,
			Before: calendardomain.ChangeSnapshot{Kind: calendardomain.ChangeMissing}, After: calendardomain.ChangeSnapshot{Kind: calendardomain.ChangeMissing},
		}},
		Routes: []domain.Route{{
			ID: uuid.New(), Revision: 1,
			Values: domain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: domain.TransportWalk, TravelMinutes: 45},
		}},
	}}
	cursor := domain.OccurrenceKey{SourceID: sourceB, CalendarID: "calendar", OccurrenceID: "after"}

	view, err := NewCalendarPlanner(repository).View(context.Background(), now, &cursor)
	if err != nil {
		t.Fatal(err)
	}
	if repository.after == nil || *repository.after != cursor || !view.More || view.Calendar.Revision != 2 || view.Planning.Revision != 5 {
		t.Fatal("the notice cursor, paging flag or revisions did not reach the view")
	}
	if len(view.Occurrences) != 2 || view.Occurrences[0].Override == nil || view.Occurrences[1].Override != nil {
		t.Fatal("an override was joined by event ID instead of by source, calendar and occurrence")
	}
	withOverride, withoutOverride := view.Occurrences[0].Calculation, view.Occurrences[1].Calculation
	if withOverride.Status != domain.CalculationNeedsInput || len(withOverride.Reasons) != 1 || withOverride.Reasons[0] != domain.ReasonOriginUnknown ||
		withOverride.PreparationStart != nil || withOverride.ArrivalTarget == nil {
		t.Fatalf("an explicit unknown origin must withhold times: %+v", withOverride)
	}
	if withoutOverride.Status != domain.CalculationReady || withoutOverride.TravelMinutes == nil || withoutOverride.TravelMinutes.Source != domain.ValueSourceRoute ||
		withoutOverride.TravelMinutes.Value != 45 || withoutOverride.Origin.Source != domain.ValueSourcePreference ||
		withoutOverride.DisplayTimezone != "Asia/Tokyo" || withoutOverride.Departure == nil || withoutOverride.Departure.Location().String() != "Asia/Tokyo" {
		t.Fatalf("the usual origin, matching route or display zone was lost: %+v", withoutOverride)
	}
	if len(view.Notices) != 1 || view.Notices[0].NoticeRevision != 2 || view.Notices[0].Override == nil ||
		view.Notices[0].Calculation.Status != withOverride.Status {
		t.Fatal("an unread notice must be shown beside the same calculation, not instead of it")
	}
}

// Contract: Stage 3 §7.4 / read-failure-is-not-empty
// Why: A snapshot that cannot be read or restored must surface as an error the caller reports.
// Risk: Returning an empty or default view would tell the person there is nothing to prepare for.
func TestCalendarPlannerReportsReadFailuresInsteadOfEmptyViews(t *testing.T) {
	now := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	failure := errors.New("database unavailable")
	if _, err := NewCalendarPlanner(&fakeSnapshotRepository{err: failure}).View(context.Background(), now, nil); !errors.Is(err, failure) {
		t.Fatalf("read failure = %v, want the repository error", err)
	}
	badZone := &fakeSnapshotRepository{snapshot: CalendarSnapshot{Calendar: calendardomain.Preferences{DisplayTimezone: "Not/AZone"}}}
	if _, err := NewCalendarPlanner(badZone).View(context.Background(), now, nil); !errors.Is(err, domain.ErrCorrupt) {
		t.Fatalf("invalid stored timezone = %v, want corruption", err)
	}
	if _, err := NewCalendarPlanner(&fakeSnapshotRepository{}).View(context.Background(), time.Time{}, nil); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("zero clock = %v, want invalid", err)
	}
	if _, err := NewCalendarPlanner(&fakeSnapshotRepository{}).View(context.Background(), now, &domain.OccurrenceKey{}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("empty notice cursor = %v, want invalid", err)
	}
}
