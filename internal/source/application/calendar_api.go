package application

import (
	"context"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
)

type CalendarInfo struct {
	ID         string
	Name       *string
	TimeZone   *string
	AccessRole calendardomain.AccessRole
}

type CatalogPage struct {
	Calendars     []CalendarInfo
	NextPageToken *string
}

type OccurrencePage struct {
	Occurrences   []calendardomain.Occurrence
	NextPageToken *string
}

type CalendarAPI interface {
	ListCalendars(context.Context, string, string) (CatalogPage, error)
	Events(context.Context, string, string, string, time.Time, *string) (OccurrencePage, error)
	Event(context.Context, string, string, string, *string) (calendardomain.Occurrence, error)
}

type ProviderError struct {
	Code             sourcedomain.FetchError
	InvalidPageToken bool
	// Status is the HTTP status of the response that caused the error, or 0
	// when no response was received. It is kept only for diagnostics.
	Status int
}

func (ProviderError) Error() string { return "calendar provider request failed" }
