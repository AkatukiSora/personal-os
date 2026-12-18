package application

import (
	"context"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

type Repository interface {
	CreateSource(context.Context, domain.Source) (domain.Source, error)
	ListSources(context.Context, *domain.ID, int) ([]domain.Source, bool, error)
	GetSource(context.Context, domain.ID) (domain.Source, error)
	CompleteConnection(context.Context, domain.ID, int64, int64, string, domain.Credential) (domain.Source, error)
	PauseSource(context.Context, domain.ID, int64) (domain.Source, error)
	ResumeSource(context.Context, domain.ID, int64) (domain.Source, error)
	DisconnectSource(context.Context, domain.ID, int64) (domain.Source, error)
	SaveCredential(context.Context, domain.Credential) error
	GetCredential(context.Context, domain.ID) (domain.Credential, error)
	SaveCalendar(context.Context, calendardomain.Calendar, int64, int64, int64) error
	ListCalendars(context.Context, uuid.UUID, *string, int, bool) ([]calendardomain.Calendar, bool, error)
	SetCalendarCursor(context.Context, domain.ID, int64, int64, *string) error
	BeginFetch(context.Context, domain.ID, domain.FetchKind, string, int64, int64, time.Time) (domain.FetchStatus, error)
	CheckFetch(context.Context, domain.ID, domain.FetchKind, string, int64, int64, int64) error
	SaveCatalogProgress(context.Context, domain.ID, int64, int64, int64, *string, *time.Time, *time.Time) error
	ListOccurrenceIDs(context.Context, uuid.UUID, string, *string, int, time.Time) ([]string, bool, error)
	SaveFetchStatus(context.Context, domain.FetchStatus) error
	SaveOccurrence(context.Context, calendardomain.Occurrence, int64, int64, int64) error
	GetOccurrence(context.Context, uuid.UUID, string, string) (calendardomain.Occurrence, error)
	GetPreferences(context.Context) (calendardomain.Preferences, error)
	UpdatePreferences(context.Context, domain.ID, int64, int64, string) (calendardomain.Preferences, error)
	UpdateDisplayTimezone(context.Context, int64, string) (calendardomain.Preferences, error)
	AdvanceSchedulerCursor(context.Context, *uuid.UUID) error
	SaveSettingsSnapshot(context.Context, domain.SettingsSnapshot) error
	DeleteSource(context.Context, domain.ID) error
	DeleteSourceAtRevision(context.Context, domain.ID, int64) error
	CleanupExpiredOccurrences(context.Context, time.Time) (int64, error)
}
