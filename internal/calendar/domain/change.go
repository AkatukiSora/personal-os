package domain

import (
	"encoding/json"
	"time"
)

type ChangeKind string

const (
	ChangeTimed   ChangeKind = "timed"
	ChangeAllDay  ChangeKind = "all_day"
	ChangeMissing ChangeKind = "missing"
)

// ChangeSnapshot is the comparable part of a stored occurrence: its date kind,
// start, end and location. It deliberately has no title, body or provider
// metadata, so a change notice cannot store more than the person needs to see.
type ChangeSnapshot struct {
	Kind      ChangeKind `json:"kind"`
	StartAt   *time.Time `json:"start_at"`
	EndAt     *time.Time `json:"end_at"`
	StartDate *string    `json:"start_date"`
	EndDate   *string    `json:"end_date"`
	Location  *string    `json:"location"`
}

// NewChangeSnapshot classifies stored columns. A complete instant pair is
// timed, a complete date pair is all-day, and everything else (for example a
// cancellation tombstone without a time) is missing; missing keeps whatever
// partial values exist.
func NewChangeSnapshot(startAt, endAt *time.Time, startDate, endDate, location *string) ChangeSnapshot {
	snapshot := ChangeSnapshot{StartAt: utcCopy(startAt), EndAt: utcCopy(endAt), StartDate: copyText(startDate), EndDate: copyText(endDate), Location: copyText(location)}
	switch {
	case snapshot.StartAt != nil && snapshot.EndAt != nil && snapshot.StartDate == nil && snapshot.EndDate == nil:
		snapshot.Kind = ChangeTimed
	case snapshot.StartDate != nil && snapshot.EndDate != nil && snapshot.StartAt == nil && snapshot.EndAt == nil:
		snapshot.Kind = ChangeAllDay
	default:
		snapshot.Kind = ChangeMissing
	}
	return snapshot
}

// SameChangeSnapshot compares instants rather than their offset notation, and
// compares the location byte for byte, so NULL and an empty string differ.
func SameChangeSnapshot(a, b ChangeSnapshot) bool {
	return a.Kind == b.Kind && sameInstant(a.StartAt, b.StartAt) && sameInstant(a.EndAt, b.EndAt) &&
		sameText(a.StartDate, b.StartDate) && sameText(a.EndDate, b.EndDate) && sameText(a.Location, b.Location)
}

// ParseChangeSnapshot restores a stored JSON object. Exactly the six keys must
// be present, each with the right type, and the values must agree with kind.
func ParseChangeSnapshot(data []byte) (ChangeSnapshot, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil || len(keys) != 6 {
		return ChangeSnapshot{}, ErrCorruptCalendar
	}
	for _, key := range []string{"kind", "start_at", "end_at", "start_date", "end_date", "location"} {
		if _, ok := keys[key]; !ok {
			return ChangeSnapshot{}, ErrCorruptCalendar
		}
	}
	var snapshot ChangeSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return ChangeSnapshot{}, ErrCorruptCalendar
	}
	if !validOptionalText(snapshot.Location, 4096) || snapshot.StartDate != nil && !validDate(*snapshot.StartDate) ||
		snapshot.EndDate != nil && !validDate(*snapshot.EndDate) {
		return ChangeSnapshot{}, ErrCorruptCalendar
	}
	snapshot.StartAt, snapshot.EndAt = utcCopy(snapshot.StartAt), utcCopy(snapshot.EndAt)
	if NewChangeSnapshot(snapshot.StartAt, snapshot.EndAt, snapshot.StartDate, snapshot.EndDate, snapshot.Location).Kind != snapshot.Kind {
		return ChangeSnapshot{}, ErrCorruptCalendar
	}
	if snapshot.Kind == ChangeTimed && !snapshot.StartAt.Before(*snapshot.EndAt) ||
		snapshot.Kind == ChangeAllDay && *snapshot.StartDate >= *snapshot.EndDate {
		return ChangeSnapshot{}, ErrCorruptCalendar
	}
	return snapshot, nil
}

func utcCopy(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

func copyText(value *string) *string {
	if value == nil {
		return nil
	}
	text := *value
	return &text
}

func sameInstant(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func sameText(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
