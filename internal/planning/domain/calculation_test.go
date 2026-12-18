package domain

import (
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/google/uuid"
)

// Why: Field-level priority must preserve a person's explicit zero instead of silently falling back.
// Risk: A different duration or route can move a notification time without an obvious input error.
// Contract: Stage 3 §5.1 resolves event override, preference, exact route, then application default by field.
func TestCalculateResolvesValuesAndSourcesIndependently(t *testing.T) {
	start := time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)
	input := calculationInput(start, start.Add(time.Hour), start.Add(-time.Hour), time.UTC)
	preparation, margin, travel := Minutes(40), Minutes(10), Minutes(35)
	walk, transit := TransportWalk, TransportTransit
	zero := Minutes(0)
	input.Preferences = PreferenceValues{
		PreparationMinutes: &preparation,
		MarginMinutes:      &margin,
		TravelMinutes:      &travel,
		Transport:          &walk,
	}
	input.Override = &OverrideValues{
		PreparationMinutes:    &zero,
		TravelMinutes:         &zero,
		Transport:             &transit,
		DestinationAlias:      stringPointer("Office"),
		ArrivalAdvanceMinutes: &zero,
	}
	input.Routes = []Route{{
		ID:       uuid.MustParse("11111111-1111-4111-8111-111111111111"),
		Values:   RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: TransportWalk, TravelMinutes: 20},
		Revision: 4,
	}}

	result := Calculate(input)
	if result.Status != CalculationReady || result.PreparationMinutes != (ResolvedMinutes{Value: 0, Source: ValueSourceOverride}) ||
		result.MarginMinutes != (ResolvedMinutes{Value: 10, Source: ValueSourcePreference}) ||
		result.TravelMinutes == nil || *result.TravelMinutes != (ResolvedMinutes{Value: 0, Source: ValueSourceOverride}) {
		t.Fatalf("field priority or explicit zero was lost: %+v", result)
	}
	if result.Transport.Value == nil || *result.Transport.Value != transit || result.Transport.Source != ValueSourceOverride || result.Route != nil {
		t.Fatalf("transport override did not independently bypass the route: %+v", result)
	}
	if result.ArrivalTarget == nil || !result.ArrivalTarget.Equal(start) || result.Departure == nil || !result.Departure.Equal(start.Add(-10*time.Minute)) ||
		result.PreparationStart == nil || !result.PreparationStart.Equal(start.Add(-10*time.Minute)) {
		t.Fatalf("explicit zero changed the expected instant arithmetic: %+v", result)
	}
}

// Why: A route is applicable only to the exact user-selected origin, destination, and transport.
// Risk: Loose matching can apply another route's duration; missed matches must still use the person's fallback.
// Contract: Stage 3 §5.1 requires exact route matching before the whole-person travel fallback.
func TestCalculateUsesExactRouteThenPreferenceFallback(t *testing.T) {
	start := time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)
	input := calculationInput(start, start.Add(time.Hour), start.Add(-time.Hour), time.UTC)
	travel, preparation, margin := Minutes(40), Minutes(30), Minutes(15)
	walk, transit := TransportWalk, TransportTransit
	input.Preferences = PreferenceValues{TravelMinutes: &travel, PreparationMinutes: &preparation, MarginMinutes: &margin, Transport: &walk}
	input.Routes = []Route{{
		ID:       uuid.MustParse("22222222-2222-4222-8222-222222222222"),
		Values:   RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: TransportWalk, TravelMinutes: 20},
		Revision: 3,
	}}
	input.Occurrence.Location = stringPointer("Office")

	matched := Calculate(input)
	if matched.TravelMinutes == nil || *matched.TravelMinutes != (ResolvedMinutes{Value: 20, Source: ValueSourceRoute}) ||
		matched.Route == nil || matched.Route.ID != input.Routes[0].ID || matched.Route.Revision != 3 {
		t.Fatalf("exact route and its revision were not retained: %+v", matched)
	}
	if matched.Origin.Value == nil || *matched.Origin.Value != "Home" || matched.Destination.Value == nil ||
		*matched.Destination.Value != "Office" || matched.Destination.Source != ValueSourceEventLocation {
		t.Fatalf("resolved place sources were not retained: %+v", matched)
	}

	input.Preferences.Transport = &transit
	zeroTravel := Minutes(0)
	input.Preferences.TravelMinutes = &zeroTravel
	fallback := Calculate(input)
	if fallback.TravelMinutes == nil || *fallback.TravelMinutes != (ResolvedMinutes{Value: 0, Source: ValueSourcePreference}) || fallback.Route != nil ||
		fallback.Status != CalculationReady || fallback.Departure == nil || fallback.PreparationStart == nil {
		t.Fatalf("nonmatching transport route was used instead of the known preference fallback: %+v", fallback)
	}
}

// Why: Missing travel time is not equivalent to a zero-minute trip, while no-travel is an explicit person choice.
// Risk: Inventing zero travel produces false departure and preparation times.
// Contract: Stage 3 §5.1-5.2 keeps unknown travel unresolved and omits departure for travel_required=false.
func TestCalculateSeparatesUnknownTravelFromNoTravel(t *testing.T) {
	start := time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)
	input := calculationInput(start, start.Add(time.Hour), start.Add(-time.Hour), time.UTC)
	result := Calculate(input)
	if result.Status != CalculationNeedsInput || result.TravelMinutes != nil || result.Departure != nil || result.PreparationStart != nil ||
		result.ArrivalTarget == nil || !result.ArrivalTarget.Equal(start) || !hasReason(result.Reasons, ReasonTravelUnknown) ||
		result.PreparationMinutes != (ResolvedMinutes{Value: 30, Source: ValueSourceApplicationDefault}) ||
		result.MarginMinutes != (ResolvedMinutes{Value: 15, Source: ValueSourceApplicationDefault}) {
		t.Fatalf("unknown travel was treated as zero, defaults were lost, or arrival was missing: %+v", result)
	}

	input.OverrideReviewRequired = true
	bothMissing := Calculate(input)
	if !hasReason(bothMissing.Reasons, ReasonTravelUnknown) || !hasReason(bothMissing.Reasons, ReasonOverrideReview) {
		t.Fatalf("independent needs-input reasons were collapsed: %+v", bothMissing.Reasons)
	}

	input.OverrideReviewRequired = false
	noTravel := false
	preparation, margin, travel := Minutes(30), Minutes(15), Minutes(45)
	input.Override = &OverrideValues{TravelRequired: &noTravel}
	input.Preferences = PreferenceValues{PreparationMinutes: &preparation, MarginMinutes: &margin, TravelMinutes: &travel}
	withoutTrip := Calculate(input)
	if withoutTrip.Status != CalculationReady || withoutTrip.TravelRequired || withoutTrip.TravelRequiredSource != ValueSourceOverride ||
		withoutTrip.TravelMinutes != nil || withoutTrip.Departure != nil || withoutTrip.PreparationStart == nil ||
		!withoutTrip.PreparationStart.Equal(start.Add(-45*time.Minute)) {
		t.Fatalf("explicit no-travel did not calculate preparation without departure: %+v", withoutTrip)
	}
}

// Why: Eligibility and source freshness are not the same as whether saved inputs can be calculated.
// Risk: Cancelled or ineligible events may produce actionable times, or stale candidates may be silently discarded.
// Contract: Stage 3 §5.2 keeps candidate cancelled/unknown separate from ready/needs_input/ineligible calculation status.
func TestCalculateSeparatesCandidateStateFromEligibility(t *testing.T) {
	start := time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC)
	now := start.Add(40 * time.Minute)
	cases := []struct {
		name            string
		change          func(*CalculateInput)
		candidate       CandidateState
		status          CalculationStatus
		reason          CalculationReason
		pastPreparation bool
	}{
		{name: "cancelled", change: func(input *CalculateInput) { input.Occurrence.ProviderStatus = calendardomain.ProviderCancelled }, candidate: CandidateCancelled, status: CalculationIneligible, reason: ReasonCancelled},
		{name: "lookup unknown still uses stored snapshot", change: func(input *CalculateInput) {
			input.Occurrence.LookupState = calendardomain.LookupUnknown
			input.Occurrence.LastConfirmedAt = timePointer(now.Add(time.Hour))
		}, candidate: CandidateUnknown, status: CalculationReady},
		{name: "tentative provider state", change: func(input *CalculateInput) {
			input.Occurrence.ProviderStatus = calendardomain.ProviderTentative
		}, candidate: CandidateAvailable, status: CalculationIneligible, reason: ReasonProviderUnconfirmed},
		{name: "unknown attendance", change: func(input *CalculateInput) {
			input.Occurrence.SelfResponse = calendardomain.ResponseUnknown
		}, candidate: CandidateAvailable, status: CalculationIneligible, reason: ReasonAttendanceUnconfirmed},
		{name: "declined attendance", change: func(input *CalculateInput) {
			input.Occurrence.SelfResponse = calendardomain.ResponseDeclined
		}, candidate: CandidateAvailable, status: CalculationIneligible, reason: ReasonAttendanceDeclined},
		{name: "all day", change: func(input *CalculateInput) {
			input.Occurrence.StartAt, input.Occurrence.EndAt = nil, nil
			input.Occurrence.StartDate, input.Occurrence.EndDate = stringPointer("2027-01-15"), stringPointer("2027-01-16")
		}, candidate: CandidateAvailable, status: CalculationIneligible, reason: ReasonAllDay},
		{name: "unexpanded", change: func(input *CalculateInput) { input.Expanded = false }, candidate: CandidateAvailable, status: CalculationIneligible, reason: ReasonNotExpanded},
		{name: "end boundary", change: func(input *CalculateInput) { input.Occurrence.EndAt = timePointer(now) }, candidate: CandidateAvailable, status: CalculationIneligible, reason: ReasonEnded},
		{name: "ongoing event keeps past calculation times", change: func(*CalculateInput) {}, candidate: CandidateAvailable, status: CalculationReady, pastPreparation: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := calculationInput(start, start.Add(time.Hour), now, time.UTC)
			travel, preparation, margin := Minutes(20), Minutes(30), Minutes(15)
			input.Preferences = PreferenceValues{TravelMinutes: &travel, PreparationMinutes: &preparation, MarginMinutes: &margin}
			tc.change(&input)
			result := Calculate(input)
			if result.Candidate != tc.candidate || result.Status != tc.status {
				t.Fatalf("candidate and calculation states were conflated: candidate=%q status=%q reasons=%v", result.Candidate, result.Status, result.Reasons)
			}
			if tc.reason != "" && !hasReason(result.Reasons, tc.reason) {
				t.Fatalf("ineligibility reason %q was not returned: %v", tc.reason, result.Reasons)
			}
			if tc.status == CalculationIneligible && (result.ArrivalTarget != nil || result.Departure != nil || result.PreparationStart != nil) {
				t.Fatalf("ineligible event returned calculated times: %+v", result)
			}
			if tc.pastPreparation && (result.PreparationStart == nil || !result.PreparationStart.Before(now)) {
				t.Fatalf("past preparation time was clamped or lost: %+v", result.PreparationStart)
			}
			if tc.name == "lookup unknown still uses stored snapshot" &&
				(result.ArrivalTarget == nil || result.PreparationStart == nil || len(result.Reasons) != 0) {
				t.Fatalf("unknown candidate quality incorrectly prevented input-based calculation: %+v", result)
			}
		})
	}
}

// Why: Subtracting wall-clock fields across DST or midnight changes the elapsed duration.
// Risk: Incorrect instants can make arrival targets and travel buffers wrong despite plausible local times.
// Contract: Stage 3 §5.3 subtracts real minutes from instants and converts only the displayed result.
func TestCalculateUsesInstantArithmeticAndPreservesTimezoneEvidence(t *testing.T) {
	newYork := mustLoadLocation(t, "America/New_York")
	tokyo := mustLoadLocation(t, "Asia/Tokyo")
	cases := []struct {
		name        string
		start       string
		zone        *time.Location
		advance     Minutes
		arrival     string
		departure   string
		preparation string
	}{
		{name: "spring DST jump", start: "2027-03-14T03:30:00-04:00", zone: newYork,
			arrival: "2027-03-14T03:30:00-04:00", departure: "2027-03-14T01:55:00-05:00", preparation: "2027-03-14T01:25:00-05:00"},
		{name: "autumn repeated hour", start: "2027-11-07T01:30:00-05:00", zone: newYork,
			arrival: "2027-11-07T01:30:00-05:00", departure: "2027-11-07T01:55:00-04:00", preparation: "2027-11-07T01:25:00-04:00"},
		{name: "year boundary with advance", start: "2027-01-01T00:10:00+09:00", zone: tokyo, advance: 15,
			arrival: "2026-12-31T23:55:00+09:00", departure: "2026-12-31T23:20:00+09:00", preparation: "2026-12-31T22:50:00+09:00"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := mustParseTime(t, tc.start)
			input := calculationInput(start, start.Add(time.Hour), start.Add(-2*time.Hour), tc.zone)
			input.Occurrence.TimeZone = stringPointer("source-zone")
			travel, preparation, margin := Minutes(20), Minutes(30), Minutes(15)
			input.Preferences = PreferenceValues{TravelMinutes: &travel, PreparationMinutes: &preparation, MarginMinutes: &margin}
			if tc.advance != 0 {
				input.Override = &OverrideValues{ArrivalAdvanceMinutes: &tc.advance}
			}

			result := Calculate(input)
			if result.ArrivalTarget == nil || result.Departure == nil || result.PreparationStart == nil ||
				result.ArrivalTarget.Format(time.RFC3339) != tc.arrival || result.Departure.Format(time.RFC3339) != tc.departure ||
				result.PreparationStart.Format(time.RFC3339) != tc.preparation {
				t.Fatalf("displayed offsets or instant arithmetic differ: arrival=%v departure=%v preparation=%v", result.ArrivalTarget, result.Departure, result.PreparationStart)
			}
			if result.DisplayTimezone != tc.zone.String() || result.EventTimezone == nil || *result.EventTimezone != "source-zone" ||
				!result.ArrivalTarget.Equal(mustParseTime(t, tc.arrival)) || result.CalculatedAt.Location() != tc.zone {
				t.Fatalf("timezone display/source evidence was not retained: %+v", result)
			}
		})
	}
}

func calculationInput(start, end, now time.Time, displayLocation *time.Location) CalculateInput {
	return CalculateInput{
		Occurrence: calendardomain.Occurrence{
			ProviderStatus: calendardomain.ProviderConfirmed,
			SelfResponse:   calendardomain.ResponseAccepted,
			LookupState:    calendardomain.LookupFound,
			StartAt:        timePointer(start),
			EndAt:          timePointer(end),
		},
		Expanded:        true,
		Now:             now,
		DisplayLocation: displayLocation,
		OriginAlias:     stringPointer("Home"),
		OriginSource:    ValueSourceOverride,
	}
}

func mustLoadLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return location
}

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func stringPointer(value string) *string { return &value }

func hasReason(reasons []CalculationReason, want CalculationReason) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}
