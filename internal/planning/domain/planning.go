package domain

import (
	"errors"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

var (
	ErrInvalid  = errors.New("invalid planning data")
	ErrCorrupt  = errors.New("corrupt planning data")
	ErrNotFound = errors.New("planning data not found")
	ErrConflict = errors.New("planning revision conflict")
)

type Minutes int32

const MaxMinutes Minutes = 10080

func NewMinutes(value int64) (Minutes, error) {
	if value < 0 || value > int64(MaxMinutes) {
		return 0, ErrInvalid
	}
	return Minutes(value), nil
}

type Transport string

const (
	TransportWalk    Transport = "walk"
	TransportBicycle Transport = "bicycle"
	TransportTransit Transport = "transit"
	TransportCar     Transport = "car"
	TransportOther   Transport = "other"
)

type PreferenceValues struct {
	PreparationMinutes *Minutes
	MarginMinutes      *Minutes
	TravelMinutes      *Minutes
	Transport          *Transport
	// OriginAlias is the place the person usually leaves from. It is an
	// assumption shown as such, never a claim about where they actually are.
	OriginAlias *string
}

func NewPreferenceValues(values PreferenceValues) (PreferenceValues, error) {
	if !validOptionalMinutes(values.PreparationMinutes) || !validOptionalMinutes(values.MarginMinutes) ||
		!validOptionalMinutes(values.TravelMinutes) || values.Transport != nil && !validTransport(*values.Transport) ||
		!validOptionalAlias(values.OriginAlias) {
		return PreferenceValues{}, ErrInvalid
	}
	return values, nil
}

type Preferences struct {
	PreferenceValues
	Revision  int64
	UpdatedAt time.Time
}

func RestorePreferences(preferences Preferences) (Preferences, error) {
	if _, err := NewPreferenceValues(preferences.PreferenceValues); err != nil || preferences.Revision < 1 || preferences.UpdatedAt.IsZero() {
		return Preferences{}, ErrCorrupt
	}
	preferences.UpdatedAt = preferences.UpdatedAt.UTC()
	return preferences, nil
}

type RouteValues struct {
	OriginAlias      string
	DestinationAlias string
	Transport        Transport
	TravelMinutes    Minutes
}

func NewRouteValues(values RouteValues) (RouteValues, error) {
	if !validAlias(values.OriginAlias) || !validAlias(values.DestinationAlias) || !validTransport(values.Transport) || !validMinutes(values.TravelMinutes) {
		return RouteValues{}, ErrInvalid
	}
	return values, nil
}

type Route struct {
	ID        uuid.UUID
	Values    RouteValues
	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

func RestoreRoute(route Route) (Route, error) {
	if _, err := NewRouteValues(route.Values); err != nil || route.ID == uuid.Nil || route.Revision < 1 || route.CreatedAt.IsZero() || route.UpdatedAt.IsZero() {
		return Route{}, ErrCorrupt
	}
	route.CreatedAt = route.CreatedAt.UTC()
	route.UpdatedAt = route.UpdatedAt.UTC()
	return route, nil
}

type OccurrenceKey struct {
	SourceID     uuid.UUID
	CalendarID   string
	OccurrenceID string
}

func NewOccurrenceKey(key OccurrenceKey) (OccurrenceKey, error) {
	if key.SourceID == uuid.Nil || !validText(key.CalendarID, 2048) || key.CalendarID == "" ||
		!validText(key.OccurrenceID, 1024) || key.OccurrenceID == "" {
		return OccurrenceKey{}, ErrInvalid
	}
	return key, nil
}

type EventKind string

const (
	EventTimed  EventKind = "timed"
	EventAllDay EventKind = "all_day"
)

type OccurrenceSnapshot struct {
	Kind      EventKind
	StartAt   *time.Time
	EndAt     *time.Time
	StartDate *string
	EndDate   *string
	Location  *string
}

func RestoreOccurrenceSnapshot(snapshot OccurrenceSnapshot) (OccurrenceSnapshot, error) {
	if snapshot.Location != nil && !validText(*snapshot.Location, 4096) {
		return OccurrenceSnapshot{}, ErrCorrupt
	}
	switch snapshot.Kind {
	case EventTimed:
		if snapshot.StartAt == nil || snapshot.EndAt == nil || !snapshot.StartAt.Before(*snapshot.EndAt) || snapshot.StartDate != nil || snapshot.EndDate != nil {
			return OccurrenceSnapshot{}, ErrCorrupt
		}
		snapshot.StartAt = timePointer(snapshot.StartAt.UTC())
		snapshot.EndAt = timePointer(snapshot.EndAt.UTC())
	case EventAllDay:
		if snapshot.StartDate == nil || snapshot.EndDate == nil || !validDate(*snapshot.StartDate) || !validDate(*snapshot.EndDate) ||
			*snapshot.StartDate >= *snapshot.EndDate || snapshot.StartAt != nil || snapshot.EndAt != nil {
			return OccurrenceSnapshot{}, ErrCorrupt
		}
	default:
		return OccurrenceSnapshot{}, ErrCorrupt
	}
	return snapshot, nil
}

func SameOccurrenceSnapshot(a, b OccurrenceSnapshot) bool {
	if a.Kind != b.Kind || !sameOptionalText(a.Location, b.Location) {
		return false
	}
	if a.Kind == EventTimed {
		return sameOptionalTime(a.StartAt, b.StartAt) && sameOptionalTime(a.EndAt, b.EndAt)
	}
	return sameOptionalText(a.StartDate, b.StartDate) && sameOptionalText(a.EndDate, b.EndDate)
}

type OverrideValues struct {
	PreparationMinutes *Minutes
	MarginMinutes      *Minutes
	TravelMinutes      *Minutes
	Transport          *Transport
	OriginAlias        *string
	// OriginUnknown pins the departure place to "unknown" for this occurrence,
	// so the usual origin is not inherited. It excludes OriginAlias and
	// TravelRequired=false.
	OriginUnknown         bool
	DestinationAlias      *string
	TravelRequired        *bool
	ArrivalAdvanceMinutes *Minutes
}

func NewOverrideValues(values OverrideValues) (OverrideValues, error) {
	if !validOptionalMinutes(values.PreparationMinutes) || !validOptionalMinutes(values.MarginMinutes) ||
		!validOptionalMinutes(values.TravelMinutes) || !validOptionalMinutes(values.ArrivalAdvanceMinutes) ||
		values.Transport != nil && !validTransport(*values.Transport) ||
		!validOptionalAlias(values.OriginAlias) || !validOptionalAlias(values.DestinationAlias) ||
		values.OriginUnknown && (values.OriginAlias != nil || values.TravelRequired != nil && !*values.TravelRequired) ||
		values.TravelRequired != nil && !*values.TravelRequired &&
			(values.TravelMinutes != nil || values.Transport != nil || values.OriginAlias != nil || values.DestinationAlias != nil) {
		return OverrideValues{}, ErrInvalid
	}
	return values, nil
}

type Override struct {
	Key               OccurrenceKey
	Values            OverrideValues
	ConfirmedSnapshot OccurrenceSnapshot
	Revision          int64
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func RestoreOverride(override Override) (Override, error) {
	if _, err := NewOccurrenceKey(override.Key); err != nil || override.Revision < 1 || override.CreatedAt.IsZero() || override.UpdatedAt.IsZero() {
		return Override{}, ErrCorrupt
	}
	if _, err := NewOverrideValues(override.Values); err != nil {
		return Override{}, ErrCorrupt
	}
	snapshot, err := RestoreOccurrenceSnapshot(override.ConfirmedSnapshot)
	if err != nil || snapshot.Kind != EventTimed {
		return Override{}, ErrCorrupt
	}
	override.ConfirmedSnapshot = snapshot
	override.CreatedAt = override.CreatedAt.UTC()
	override.UpdatedAt = override.UpdatedAt.UTC()
	return override, nil
}

// OverrideVersion is one revision of an override as the settings history kept
// it. Confirmed is what the person saw when they saved that revision; it
// explains the version and is never copied onto a restored override.
type OverrideVersion struct {
	Revision  int64
	Values    OverrideValues
	Confirmed OccurrenceSnapshot
	ChangedAt time.Time
}

func RestoreOverrideVersion(version OverrideVersion) (OverrideVersion, error) {
	if version.Revision < 1 || version.ChangedAt.IsZero() {
		return OverrideVersion{}, ErrCorrupt
	}
	if _, err := NewOverrideValues(version.Values); err != nil {
		return OverrideVersion{}, ErrCorrupt
	}
	confirmed, err := RestoreOccurrenceSnapshot(version.Confirmed)
	if err != nil || confirmed.Kind != EventTimed {
		return OverrideVersion{}, ErrCorrupt
	}
	version.Confirmed = confirmed
	version.ChangedAt = version.ChangedAt.UTC()
	return version, nil
}

// RouteVersion is one revision of a route as the settings history kept it.
type RouteVersion struct {
	Revision  int64
	Values    RouteValues
	ChangedAt time.Time
}

func RestoreRouteVersion(version RouteVersion) (RouteVersion, error) {
	if _, err := NewRouteValues(version.Values); err != nil || version.Revision < 1 || version.ChangedAt.IsZero() {
		return RouteVersion{}, ErrCorrupt
	}
	version.ChangedAt = version.ChangedAt.UTC()
	return version, nil
}

func validOptionalMinutes(value *Minutes) bool {
	return value == nil || validMinutes(*value)
}

func validMinutes(value Minutes) bool {
	return value >= 0 && value <= MaxMinutes
}

func validTransport(value Transport) bool {
	return value == TransportWalk || value == TransportBicycle || value == TransportTransit || value == TransportCar || value == TransportOther
}

func validOptionalAlias(value *string) bool {
	return value == nil || validAlias(*value)
}

func validAlias(value string) bool {
	if value == "" || !validText(value, 4096) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validText(value string, maxBytes int) bool {
	return utf8.ValidString(value) && !containsNUL(value) && len(value) <= maxBytes
}

func containsNUL(value string) bool {
	for _, r := range value {
		if r == 0 {
			return true
		}
	}
	return false
}

func validDate(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Format("2006-01-02") == value
}

func timePointer(value time.Time) *time.Time {
	return &value
}

func sameOptionalText(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func sameOptionalTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}
