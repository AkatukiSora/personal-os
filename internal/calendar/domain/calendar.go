package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

var ErrCorruptCalendar = errors.New("corrupt calendar data")

type AccessRole string

type ProviderStatus string

type SelfResponse string

type LookupState string

type ErrorCode string

const (
	RoleOwner          AccessRole = "owner"
	RoleWriter         AccessRole = "writer"
	RoleReader         AccessRole = "reader"
	RoleFreeBusyReader AccessRole = "freeBusyReader"

	ProviderConfirmed ProviderStatus = "confirmed"
	ProviderTentative ProviderStatus = "tentative"
	ProviderCancelled ProviderStatus = "cancelled"

	ResponseAccepted    SelfResponse = "accepted"
	ResponseDeclined    SelfResponse = "declined"
	ResponseTentative   SelfResponse = "tentative"
	ResponseNeedsAction SelfResponse = "needsAction"
	ResponseOrganizer   SelfResponse = "organizer"
	ResponseUnknown     SelfResponse = "unknown"

	LookupFound   LookupState = "found"
	LookupUnknown LookupState = "unknown"

	ErrorUnauthorized ErrorCode = "unauthorized"
	ErrorForbidden    ErrorCode = "forbidden"
	ErrorNotFound     ErrorCode = "not_found"
	ErrorRateLimited  ErrorCode = "rate_limited"
	ErrorTimeout      ErrorCode = "timeout"
	ErrorUpstream     ErrorCode = "upstream"
	ErrorInvalid      ErrorCode = "invalid"
	ErrorBudget       ErrorCode = "budget"
	ErrorInterrupted  ErrorCode = "interrupted"
	ErrorCredential   ErrorCode = "credential_error"
)

type Calendar struct {
	SourceID           uuid.UUID
	ID                 string
	Name               *string
	TimeZone           *string
	AccessRole         AccessRole
	Selected           bool
	CatalogSeenAt      *time.Time
	LastFullSweepAt    *time.Time
	LastSeenGeneration *int64
}

func ConfirmedInCatalog(calendar Calendar, sweepStartedAt, sweepEndedAt *time.Time) bool {
	if calendar.LastFullSweepAt == nil || calendar.CatalogSeenAt == nil || calendar.LastFullSweepAt.Before(*calendar.CatalogSeenAt) {
		return false
	}
	latestSweep := sweepEndedAt
	if latestSweep == nil {
		latestSweep = sweepStartedAt
	}
	return latestSweep == nil || !calendar.LastFullSweepAt.Before(*latestSweep)
}

type Preferences struct {
	DisplayTimezone       string
	Revision              int64
	SchedulerSourceCursor *uuid.UUID
	UpdatedAt             time.Time
}

type Occurrence struct {
	SourceID                uuid.UUID
	CalendarID              string
	OccurrenceID            string
	RecurringEventID        *string
	Summary                 *string
	Location                *string
	TimeZone                *string
	StartAt                 *time.Time
	EndAt                   *time.Time
	StartDate               *string
	EndDate                 *string
	OriginalStartAt         *time.Time
	OriginalStartDate       *string
	ProviderStatus          ProviderStatus
	ProviderUpdatedAt       *time.Time
	EndTimeUnspecified      bool
	Recurrence              []string
	AttendeesOmitted        bool
	SelfResponse            SelfResponse
	ConfirmedAt             *time.Time
	LastConfirmedAt         *time.Time
	LastAttemptAt           *time.Time
	LastConfirmedGeneration *int64
	LastGeneration          int64
	LookupState             LookupState
	Error                   *ErrorCode
}

func RestoreCalendar(calendar Calendar) (Calendar, error) {
	if calendar.SourceID == uuid.Nil || !validText(calendar.ID, 2048) || calendar.ID == "" || !validRole(calendar.AccessRole) ||
		!validOptionalText(calendar.Name, 1024) || !validOptionalTimezone(calendar.TimeZone) ||
		calendar.LastSeenGeneration != nil && *calendar.LastSeenGeneration < 0 {
		return Calendar{}, ErrCorruptCalendar
	}
	return calendar, nil
}

func RestorePreferences(preferences Preferences) (Preferences, error) {
	if !validText(preferences.DisplayTimezone, 128) || preferences.DisplayTimezone == "" || preferences.Revision < 1 || preferences.UpdatedAt.IsZero() ||
		!validTimezone(preferences.DisplayTimezone) ||
		preferences.SchedulerSourceCursor != nil && *preferences.SchedulerSourceCursor == uuid.Nil {
		return Preferences{}, ErrCorruptCalendar
	}
	return preferences, nil
}

func RestoreOccurrence(occurrence Occurrence) (Occurrence, error) {
	if occurrence.SourceID == uuid.Nil || !validText(occurrence.CalendarID, 2048) || occurrence.CalendarID == "" ||
		!validText(occurrence.OccurrenceID, 1024) || occurrence.OccurrenceID == "" ||
		!validOptionalText(occurrence.RecurringEventID, 1024) || !validOptionalText(occurrence.Summary, 2048) ||
		!validOptionalText(occurrence.Location, 4096) || !validOptionalTimezone(occurrence.TimeZone) ||
		!validProviderStatus(occurrence.ProviderStatus) || !validSelfResponse(occurrence.SelfResponse) ||
		!validLookupState(occurrence.LookupState) || occurrence.LastGeneration < 0 ||
		occurrence.LastConfirmedGeneration != nil && *occurrence.LastConfirmedGeneration < 0 ||
		occurrence.Error != nil && !validErrorCode(*occurrence.Error) ||
		!validDatePair(occurrence.StartDate, occurrence.EndDate) ||
		occurrence.OriginalStartDate != nil && !validDate(*occurrence.OriginalStartDate) {
		return Occurrence{}, ErrCorruptCalendar
	}

	timed := occurrence.StartAt != nil || occurrence.EndAt != nil
	allDay := occurrence.StartDate != nil || occurrence.EndDate != nil
	if timed && (occurrence.StartAt == nil || occurrence.EndAt == nil || occurrence.StartDate != nil || occurrence.EndDate != nil || !occurrence.StartAt.Before(*occurrence.EndAt)) {
		return Occurrence{}, ErrCorruptCalendar
	}
	if allDay && (occurrence.StartDate == nil || occurrence.EndDate == nil || occurrence.StartAt != nil || occurrence.EndAt != nil || *occurrence.StartDate >= *occurrence.EndDate) {
		return Occurrence{}, ErrCorruptCalendar
	}
	if occurrence.OriginalStartAt != nil && occurrence.OriginalStartDate != nil ||
		occurrence.StartAt != nil && occurrence.OriginalStartDate != nil ||
		occurrence.StartDate != nil && occurrence.OriginalStartAt != nil {
		return Occurrence{}, ErrCorruptCalendar
	}
	if !timed && !allDay && occurrence.ProviderStatus != ProviderCancelled && occurrence.LookupState != LookupUnknown {
		return Occurrence{}, ErrCorruptCalendar
	}
	if occurrence.EndTimeUnspecified && occurrence.LookupState != LookupUnknown {
		return Occurrence{}, ErrCorruptCalendar
	}
	return occurrence, nil
}

func validDatePair(start, end *string) bool {
	if start == nil && end == nil {
		return true
	}
	return start != nil && end != nil && validDate(*start) && validDate(*end) && *start < *end
}

func validDate(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Format("2006-01-02") == value
}

func validOptionalText(value *string, maxBytes int) bool {
	return value == nil || validText(*value, maxBytes)
}

func validOptionalTimezone(value *string) bool {
	return value == nil || validTimezone(*value)
}

func validTimezone(value string) bool {
	if !validText(value, 128) || value == "" || value == "Local" {
		return false
	}
	_, err := time.LoadLocation(value)
	return err == nil
}

func validText(value string, maxBytes int) bool {
	return utf8.ValidString(value) && !strings.ContainsRune(value, 0) && (maxBytes == 0 || len(value) <= maxBytes)
}

func validRole(role AccessRole) bool {
	return role == RoleOwner || role == RoleWriter || role == RoleReader || role == RoleFreeBusyReader
}

func validProviderStatus(status ProviderStatus) bool {
	return status == ProviderConfirmed || status == ProviderTentative || status == ProviderCancelled
}

func validSelfResponse(response SelfResponse) bool {
	return response == ResponseAccepted || response == ResponseDeclined || response == ResponseTentative || response == ResponseNeedsAction || response == ResponseOrganizer || response == ResponseUnknown
}

func validLookupState(state LookupState) bool {
	return state == LookupFound || state == LookupUnknown
}

func validErrorCode(code ErrorCode) bool {
	return code == ErrorUnauthorized || code == ErrorForbidden || code == ErrorNotFound || code == ErrorRateLimited || code == ErrorTimeout ||
		code == ErrorUpstream || code == ErrorInvalid || code == ErrorBudget || code == ErrorInterrupted || code == ErrorCredential
}
