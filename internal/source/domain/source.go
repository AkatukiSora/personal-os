package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalidSource = errors.New("invalid calendar source")
	ErrCorruptSource = errors.New("corrupt calendar source")
	ErrNotFound      = errors.New("calendar source not found")
	ErrConflict      = errors.New("calendar source state conflict")
)

type SourceKind string

type ConnectionState string

const (
	GoogleCalendar         SourceKind      = "google_calendar"
	ConnectionDisconnected ConnectionState = "disconnected"
	ConnectionConnected    ConnectionState = "connected"
	ConnectionReauth       ConnectionState = "reauth_required"
)

type Source struct {
	ID                    ID
	Kind                  SourceKind
	Label                 string
	AccountKey            *string
	Connection            ConnectionState
	Enabled               bool
	Revision              int64
	AuthEpoch             int64
	CatalogPageToken      *string
	CatalogSweepStartedAt *time.Time
	CatalogSweepEndedAt   *time.Time
	CalendarCursor        *string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type FetchKind string

type FetchOutcome string

type FetchError string

const (
	FetchCatalog FetchKind = "catalog"
	FetchEvents  FetchKind = "events"

	FetchNever   FetchOutcome = "never"
	FetchRunning FetchOutcome = "running"
	FetchSuccess FetchOutcome = "success"
	FetchPartial FetchOutcome = "partial"
	FetchFailed  FetchOutcome = "failed"

	ErrorUnauthorized FetchError = "unauthorized"
	ErrorForbidden    FetchError = "forbidden"
	ErrorNotFound     FetchError = "not_found"
	ErrorRateLimited  FetchError = "rate_limited"
	ErrorTimeout      FetchError = "timeout"
	ErrorUpstream     FetchError = "upstream"
	ErrorInvalid      FetchError = "invalid"
	ErrorBudget       FetchError = "budget"
	ErrorInterrupted  FetchError = "interrupted"
	ErrorCredential   FetchError = "credential_error"
)

type FetchStatus struct {
	SourceID            ID
	Kind                FetchKind
	CalendarID          string
	Generation          int64
	StartedAt           *time.Time
	CompletedAt         *time.Time
	LastSuccessAt       *time.Time
	Outcome             FetchOutcome
	Error               *FetchError
	CandidatesTruncated bool
	RecheckTruncated    bool
	RecheckCursor       *string
	Revision            int64
	AuthEpoch           int64
}

type SettingsSnapshot struct {
	SourceID          ID
	Revision          int64
	Label             string
	Enabled           bool
	TargetCalendarIDs []string
	DisplayTimezone   string
	ChangedAt         time.Time
}

func NewGoogleCalendarSource(id ID, label string) (Source, error) {
	if id == (ID{}) || !validText(label, 0) || utf8.RuneCountInString(label) > 100 || strings.TrimSpace(label) == "" {
		return Source{}, ErrInvalidSource
	}
	return Source{
		ID:         id,
		Kind:       GoogleCalendar,
		Label:      label,
		Connection: ConnectionDisconnected,
		Revision:   1,
	}, nil
}

func RestoreSource(source Source) (Source, error) {
	if source.ID == (ID{}) || source.Kind != GoogleCalendar || !validText(source.Label, 0) || utf8.RuneCountInString(source.Label) > 100 || strings.TrimSpace(source.Label) == "" ||
		!validConnectionState(source.Connection) || source.Revision < 1 || source.AuthEpoch < 0 || source.CreatedAt.IsZero() || source.UpdatedAt.IsZero() {
		return Source{}, ErrCorruptSource
	}
	if source.AccountKey != nil && (!validText(*source.AccountKey, 2048) || *source.AccountKey == "") {
		return Source{}, ErrCorruptSource
	}
	if source.Connection != ConnectionDisconnected && (source.AccountKey == nil || source.AuthEpoch == 0) {
		return Source{}, ErrCorruptSource
	}
	if source.CatalogPageToken != nil && !validText(*source.CatalogPageToken, 8192) {
		return Source{}, ErrCorruptSource
	}
	if source.CalendarCursor != nil && !validText(*source.CalendarCursor, 2048) {
		return Source{}, ErrCorruptSource
	}
	if source.CatalogSweepStartedAt != nil && source.CatalogSweepEndedAt != nil && source.CatalogSweepEndedAt.Before(*source.CatalogSweepStartedAt) {
		return Source{}, ErrCorruptSource
	}
	return source, nil
}

func RestoreFetchStatus(status FetchStatus) (FetchStatus, error) {
	if status.SourceID == (ID{}) || !validFetchKind(status.Kind, status.CalendarID) || status.Generation < 0 ||
		!validFetchOutcome(status.Outcome) || status.Revision < 1 || status.AuthEpoch < 0 ||
		status.Error != nil && !validFetchError(*status.Error) ||
		status.CompletedAt != nil && (status.StartedAt == nil || status.CompletedAt.Before(*status.StartedAt)) {
		return FetchStatus{}, ErrCorruptSource
	}
	return status, nil
}

func RestoreSettingsSnapshot(snapshot SettingsSnapshot) (SettingsSnapshot, error) {
	if snapshot.SourceID == (ID{}) || snapshot.Revision < 1 || !validText(snapshot.Label, 0) || utf8.RuneCountInString(snapshot.Label) > 100 || strings.TrimSpace(snapshot.Label) == "" ||
		!validTimezone(snapshot.DisplayTimezone) || snapshot.ChangedAt.IsZero() {
		return SettingsSnapshot{}, ErrCorruptSource
	}
	seen := make(map[string]struct{}, len(snapshot.TargetCalendarIDs))
	for _, id := range snapshot.TargetCalendarIDs {
		if !validText(id, 2048) || id == "" {
			return SettingsSnapshot{}, ErrCorruptSource
		}
		if _, exists := seen[id]; exists {
			return SettingsSnapshot{}, ErrCorruptSource
		}
		seen[id] = struct{}{}
	}
	return snapshot, nil
}

func validConnectionState(state ConnectionState) bool {
	return state == ConnectionDisconnected || state == ConnectionConnected || state == ConnectionReauth
}

func validFetchKind(kind FetchKind, calendarID string) bool {
	return kind == FetchCatalog && calendarID == "" || kind == FetchEvents && calendarID != ""
}

func validFetchOutcome(outcome FetchOutcome) bool {
	return outcome == FetchNever || outcome == FetchRunning || outcome == FetchSuccess || outcome == FetchPartial || outcome == FetchFailed
}

func validFetchError(err FetchError) bool {
	return err == ErrorUnauthorized || err == ErrorForbidden || err == ErrorNotFound || err == ErrorRateLimited || err == ErrorTimeout ||
		err == ErrorUpstream || err == ErrorInvalid || err == ErrorBudget || err == ErrorInterrupted || err == ErrorCredential
}

func validText(value string, maxBytes int) bool {
	return utf8.ValidString(value) && !strings.ContainsRune(value, 0) && (maxBytes == 0 || len(value) <= maxBytes)
}

func validTimezone(value string) bool {
	if !validText(value, 128) || value == "" {
		return false
	}
	_, err := time.LoadLocation(value)
	return err == nil
}
