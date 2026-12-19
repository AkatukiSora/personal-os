package application

import (
	"context"
	"errors"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

type CalendarFetchState struct {
	SourceID            uuid.UUID
	SourceRevision      int64
	Generation          int64
	SourceLabel         string
	Connection          sourcedomain.ConnectionState
	Enabled             bool
	Kind                sourcedomain.FetchKind
	CalendarID          string
	CalendarName        *string
	Outcome             sourcedomain.FetchOutcome
	Error               *sourcedomain.FetchError
	StartedAt           *time.Time
	CompletedAt         *time.Time
	LastSuccessAt       *time.Time
	CatalogComplete     bool
	CandidatesTruncated bool
	RecheckTruncated    bool
}

type CalendarOccurrence struct {
	Occurrence      calendardomain.Occurrence
	SourceLabel     string
	CalendarName    *string
	Connection      sourcedomain.ConnectionState
	Enabled         bool
	FetchGeneration int64
	FetchOutcome    sourcedomain.FetchOutcome
	FetchError      *sourcedomain.FetchError
	LastSuccessAt   *time.Time
}

type CalendarOverview struct {
	Preferences     calendardomain.Preferences
	Statuses        []CalendarFetchState
	Occurrences     []CalendarOccurrence
	LatestAttemptAt *time.Time
	LastSuccessAt   *time.Time
	More            bool
}

type CalendarScreensRepository interface {
	ListCalendars(context.Context, uuid.UUID, *string, int, bool) ([]calendardomain.Calendar, bool, error)
	SaveCalendarPage(context.Context, sourcedomain.ID, *string, []string, []string, int64) error
	GetCalendarOverview(context.Context, time.Time) (CalendarOverview, error)
	GetPreferences(context.Context) (calendardomain.Preferences, error)
	UpdatePreferences(context.Context, sourcedomain.ID, int64, int64, string) (calendardomain.Preferences, error)
	UpdateDisplayTimezone(context.Context, int64, string) (calendardomain.Preferences, error)
}

type CalendarScreens struct {
	repository CalendarScreensRepository
}

func NewCalendarScreens(repository CalendarScreensRepository) (*CalendarScreens, error) {
	if repository == nil {
		return nil, errors.New("calendar screen repository unavailable")
	}
	return &CalendarScreens{repository: repository}, nil
}

func (s *CalendarScreens) ListCalendars(ctx context.Context, sourceID uuid.UUID, after *string) ([]calendardomain.Calendar, bool, error) {
	return s.repository.ListCalendars(ctx, sourceID, after, 20, false)
}

func (s *CalendarScreens) CanResume(ctx context.Context, sourceID uuid.UUID) (bool, error) {
	calendars, _, err := s.repository.ListCalendars(ctx, sourceID, nil, 1, true)
	if err != nil {
		return false, err
	}
	if len(calendars) == 0 {
		return false, nil
	}
	preferences, err := s.repository.GetPreferences(ctx)
	if err != nil {
		return false, err
	}
	return preferences.Revision > 1, nil
}

func (s *CalendarScreens) SaveCalendarPage(ctx context.Context, sourceID sourcedomain.ID, after *string, expectedPageIDs, selected []string, revision int64) error {
	return s.repository.SaveCalendarPage(ctx, sourceID, after, expectedPageIDs, selected, revision)
}

func (s *CalendarScreens) Overview(ctx context.Context, now time.Time) (CalendarOverview, error) {
	if now.IsZero() {
		return CalendarOverview{}, calendardomain.ErrCorruptCalendar
	}
	overview, err := s.repository.GetCalendarOverview(ctx, now.UTC())
	if err != nil {
		return CalendarOverview{}, err
	}
	overview.SummarizeStatuses()
	return overview, nil
}

// SummarizeStatuses sets the latest attempt and success times from the fetch statuses.
func (o *CalendarOverview) SummarizeStatuses() {
	for _, status := range o.Statuses {
		if status.StartedAt != nil && (o.LatestAttemptAt == nil || status.StartedAt.After(*o.LatestAttemptAt)) {
			value := *status.StartedAt
			o.LatestAttemptAt = &value
		}
		if status.LastSuccessAt != nil && (o.LastSuccessAt == nil || status.LastSuccessAt.After(*o.LastSuccessAt)) {
			value := *status.LastSuccessAt
			o.LastSuccessAt = &value
		}
	}
}

func (s *CalendarScreens) Preferences(ctx context.Context) (calendardomain.Preferences, error) {
	return s.repository.GetPreferences(ctx)
}

func (s *CalendarScreens) UpdateTimezone(ctx context.Context, sourceID sourcedomain.ID, sourceRevision, preferencesRevision int64, timezone string) error {
	_, err := s.repository.UpdatePreferences(ctx, sourceID, sourceRevision, preferencesRevision, timezone)
	return err
}

func (s *CalendarScreens) UpdateDisplayTimezone(ctx context.Context, expectedRevision int64, timezone string) error {
	_, err := s.repository.UpdateDisplayTimezone(ctx, expectedRevision, timezone)
	return err
}
