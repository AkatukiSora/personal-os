package domain

import (
	"encoding/json"
	"testing"
	"time"
)

// Contract: Stage 3 §6.3 / change-snapshot-comparison
// Why: Change detection must ignore offset notation and treat a missing location differently from an empty one.
// Risk: A false positive spams notices; a false negative hides a moved or relocated commitment.
func TestChangeSnapshotComparesInstantsKindsAndLocations(t *testing.T) {
	start := time.Date(2027, 1, 15, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	tokyo := time.FixedZone("JST", 9*60*60)
	startJST, endJST := start.In(tokyo), end.In(tokyo)
	empty, room := "", "Room"
	dayStart, dayEnd := "2027-01-15", "2027-01-16"

	timed := NewChangeSnapshot(&start, &end, nil, nil, &room)
	if timed.Kind != ChangeTimed || !SameChangeSnapshot(timed, NewChangeSnapshot(&startJST, &endJST, nil, nil, &room)) {
		t.Fatal("the same instants in another offset must be one snapshot")
	}
	if SameChangeSnapshot(NewChangeSnapshot(&start, &end, nil, nil, nil), NewChangeSnapshot(&start, &end, nil, nil, &empty)) {
		t.Fatal("NULL and empty location must differ")
	}
	allDay := NewChangeSnapshot(nil, nil, &dayStart, &dayEnd, &room)
	if allDay.Kind != ChangeAllDay || SameChangeSnapshot(timed, allDay) {
		t.Fatal("a timed to all-day change was not detected")
	}
	tombstone := NewChangeSnapshot(nil, nil, nil, nil, nil)
	partial := NewChangeSnapshot(&start, nil, nil, nil, nil)
	if tombstone.Kind != ChangeMissing || partial.Kind != ChangeMissing || partial.StartAt == nil || SameChangeSnapshot(tombstone, partial) {
		t.Fatal("missing snapshots must keep the values that exist")
	}
}

// Contract: Stage 3 §6.3 / change-snapshot-json
// Why: The stored JSON is restored once at the repository boundary and must be exactly the six documented keys.
// Risk: Accepting a partial or inconsistent object would show a person a false before/after comparison.
func TestParseChangeSnapshotRoundTripsAndRejectsCorruptObjects(t *testing.T) {
	start := time.Date(2027, 1, 15, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	stored, err := json.Marshal(NewChangeSnapshot(&start, &end, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	restored, err := ParseChangeSnapshot(stored)
	if err != nil || restored.Kind != ChangeTimed || !restored.StartAt.Equal(start) || restored.Location != nil {
		t.Fatalf("a stored snapshot did not round-trip: %v", err)
	}
	for name, corrupt := range map[string]string{
		"missing key":      `{"kind":"timed","start_at":"2027-01-15T01:00:00Z","end_at":"2027-01-15T02:00:00Z","start_date":null,"end_date":null}`,
		"unknown key":      `{"kind":"missing","start_at":null,"end_at":null,"start_date":null,"end_date":null,"location":null,"title":"x"}`,
		"kind mismatch":    `{"kind":"all_day","start_at":"2027-01-15T01:00:00Z","end_at":"2027-01-15T02:00:00Z","start_date":null,"end_date":null,"location":null}`,
		"reversed instant": `{"kind":"timed","start_at":"2027-01-15T02:00:00Z","end_at":"2027-01-15T01:00:00Z","start_date":null,"end_date":null,"location":null}`,
		"bad date":         `{"kind":"all_day","start_at":null,"end_at":null,"start_date":"2027-02-30","end_date":"2027-03-01","location":null}`,
		"not an object":    `[]`,
	} {
		if _, err := ParseChangeSnapshot([]byte(corrupt)); err == nil {
			t.Fatalf("corrupt snapshot %q was accepted", name)
		}
	}
}
