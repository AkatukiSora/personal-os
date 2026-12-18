package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Contract: ADR-0095 / calendar-display-timezone.
// Why: A stable IANA timezone must not depend on the host's local timezone.
// Risk: Host-dependent display times can move a personal appointment to the wrong date or hour.
func TestRestorePreferencesRejectsHostLocalTimezone(t *testing.T) {
	_, err := RestorePreferences(Preferences{
		DisplayTimezone: "Local", Revision: 1,
		UpdatedAt: time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC),
	})
	if !errors.Is(err, ErrCorruptCalendar) {
		t.Fatal("host-local timezone was accepted as a stable display timezone")
	}
}

// Contract: ADR-0095 / calendar-occurrence-storage.
// Why: Invalid dates must not become confirmed appointments, while sparse provider cancellations must remain representable.
// Risk: A corrupt cache could create false reminders or erase the previously confirmed event details.
func TestRestoreOccurrencePreservesValidVariantsAndSparseCancellations(t *testing.T) {
	sourceID := uuid.MustParse("de305d54-75b4-431b-adb2-eb6b9e546014")
	start := time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	for _, occurrence := range []Occurrence{
		{
			SourceID: sourceID, CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-event",
			ProviderStatus: ProviderConfirmed, SelfResponse: ResponseAccepted, LookupState: LookupFound,
			StartAt: &start, EndAt: &end,
		},
		{
			SourceID: sourceID, CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-tombstone",
			ProviderStatus: ProviderCancelled, SelfResponse: ResponseUnknown, LookupState: LookupFound,
		},
	} {
		if _, err := RestoreOccurrence(occurrence); err != nil {
			t.Fatalf("restore valid occurrence: %v", err)
		}
	}

	invalid := Occurrence{
		SourceID: sourceID, CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-event",
		ProviderStatus: ProviderConfirmed, SelfResponse: ResponseAccepted, LookupState: LookupFound,
		StartAt: &end, EndAt: &start,
	}
	if _, err := RestoreOccurrence(invalid); !errors.Is(err, ErrCorruptCalendar) {
		t.Fatal("reversed event interval was accepted")
	}
	startDate, endDate := "2026-12-18", "2026-12-19"
	invalid.StartDate = &startDate
	invalid.EndDate = &endDate
	if _, err := RestoreOccurrence(invalid); !errors.Is(err, ErrCorruptCalendar) {
		t.Fatal("occurrence with both timed and all-day intervals was accepted")
	}
}
