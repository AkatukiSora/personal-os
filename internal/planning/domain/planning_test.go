package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Contract: Issue #53 / explicit-zero-and-unset
// Why: An explicit zero must not become indistinguishable from an inherited value after persistence.
// Risk: Treating zero as absent silently applies a different travel or preparation duration.
func TestNewMinutesAndPreferenceValuesPreserveZeroAndUnset(t *testing.T) {
	zero, err := NewMinutes(0)
	if err != nil {
		t.Fatal("zero minutes were rejected")
	}
	maximum, err := NewMinutes(int64(MaxMinutes))
	if err != nil || maximum != MaxMinutes {
		t.Fatal("maximum allowed minutes were not retained")
	}
	for _, invalid := range []int64{-1, int64(MaxMinutes) + 1} {
		if _, err := NewMinutes(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid minute value %d was accepted", invalid)
		}
	}
	zeroValues, err := NewPreferenceValues(PreferenceValues{PreparationMinutes: &zero})
	if err != nil {
		t.Fatal("explicit zero preference was rejected")
	}
	unsetValues, err := NewPreferenceValues(PreferenceValues{})
	if err != nil {
		t.Fatal("unset preference values were rejected")
	}
	if zeroValues.PreparationMinutes == nil || *zeroValues.PreparationMinutes != 0 || unsetValues.PreparationMinutes != nil {
		t.Fatal("zero and unset preferences collapsed to the same value")
	}
}

// Contract: ADR-0096 / exact-route-alias
// Why: Alias matching must preserve the user's exact string and reject invalid control data.
// Risk: Normalization can select a route the user did not register, while controls can corrupt display and matching.
func TestRouteValuesPreserveAliasBytesAndRejectInvalidAliases(t *testing.T) {
	values := RouteValues{OriginAlias: "家  A", DestinationAlias: "Office", Transport: TransportWalk, TravelMinutes: 0}
	created, err := NewRouteValues(values)
	if err != nil || created.OriginAlias != values.OriginAlias || created.TravelMinutes != 0 {
		t.Fatal("valid alias or explicit zero was changed")
	}
	for _, alias := range []string{"", "home\nother", strings.Repeat("a", 4097)} {
		invalid := values
		invalid.OriginAlias = alias
		if _, err := NewRouteValues(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatal("empty, control-containing, or oversized alias was accepted")
		}
	}
	invalidUTF8 := values
	invalidUTF8.DestinationAlias = string([]byte{0xff})
	if _, err := NewRouteValues(invalidUTF8); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid UTF-8 alias was accepted")
	}
}

// Contract: ADR-0096 / travel-required-override
// Why: An explicit no-travel choice must not coexist with travel-specific overrides.
// Risk: Contradictory inputs can produce a departure time despite the owner's no-travel choice.
func TestOverrideValuesRejectContradictoryTravelFields(t *testing.T) {
	noTravel := false
	prep := Minutes(20)
	values, err := NewOverrideValues(OverrideValues{TravelRequired: &noTravel, PreparationMinutes: &prep})
	if err != nil || values.TravelRequired == nil || *values.TravelRequired {
		t.Fatal("no-travel and preparation override should be valid")
	}
	travel := Minutes(0)
	contradictory := OverrideValues{TravelRequired: &noTravel, TravelMinutes: &travel}
	if _, err := NewOverrideValues(contradictory); !errors.Is(err, ErrInvalid) {
		t.Fatal("no-travel and explicit travel duration were both accepted")
	}
}

// Contract: ADR-0097 / explicit-origin-unknown
// Why: "Unknown origin" is its own choice; it cannot also name an origin or declare that no travel is needed.
// Risk: A contradictory pair would store a value whose meaning depends on which field a later reader checks first.
func TestOriginValuesRejectContradictoryAndInvalidInput(t *testing.T) {
	noTravel, travel := false, true
	for name, values := range map[string]OverrideValues{
		"unknown with an alias":     {OriginUnknown: true, OriginAlias: stringPointer("Home")},
		"unknown without any trip":  {OriginUnknown: true, TravelRequired: &noTravel},
		"control character in name": {OriginAlias: stringPointer("Ho\nme")},
	} {
		if _, err := NewOverrideValues(values); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s was accepted", name)
		}
	}
	if _, err := NewOverrideValues(OverrideValues{OriginUnknown: true, TravelRequired: &travel}); err != nil {
		t.Fatal("unknown origin for an event that needs travel was rejected")
	}
	for _, alias := range []string{"", strings.Repeat("a", 4097)} {
		if _, err := NewPreferenceValues(PreferenceValues{OriginAlias: &alias}); !errors.Is(err, ErrInvalid) {
			t.Fatal("an empty or oversized usual origin was accepted")
		}
	}
}

// Contract: ADR-0096 / override-confirmed-content
// Why: Saving against changed occurrence content must not reuse an old confirmation.
// Risk: A moved or retyped Calendar event can leave its saved override attached to content the owner did not review.
func TestOccurrenceSnapshotComparisonIncludesKindAndExactLocation(t *testing.T) {
	start := time.Date(2027, 1, 15, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	location := "Room A"
	timed, err := RestoreOccurrenceSnapshot(OccurrenceSnapshot{Kind: EventTimed, StartAt: &start, EndAt: &end, Location: &location})
	if err != nil {
		t.Fatal("valid timed snapshot was rejected")
	}
	changedLocation := "room A"
	changed := timed
	changed.Location = &changedLocation
	if SameOccurrenceSnapshot(timed, changed) {
		t.Fatal("case-changed location was treated as the same confirmed content")
	}
	allDayStart, allDayEnd := "2027-01-15", "2027-01-16"
	allDay, err := RestoreOccurrenceSnapshot(OccurrenceSnapshot{Kind: EventAllDay, StartDate: &allDayStart, EndDate: &allDayEnd})
	if err != nil || SameOccurrenceSnapshot(timed, allDay) {
		t.Fatal("date-only and timed snapshots were treated as identical")
	}
	if SameOccurrenceSnapshot(timed, OccurrenceSnapshot{Kind: EventTimed, StartAt: &start, EndAt: &end}) {
		t.Fatal("missing location was treated as the same value as a populated location")
	}
}
