package application

import (
	"context"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
)

// SnapshotRepository reads every input of the Calendar screen from one
// consistent database view, so the candidates, their fetch quality, the
// planning inputs and the unread change notices cannot disagree.
type SnapshotRepository interface {
	ReadCalendarSnapshot(ctx context.Context, now time.Time, noticeAfter *domain.OccurrenceKey) (CalendarSnapshot, error)
}

// CalendarSnapshot is the raw result of that read. Upcoming and Notices hold at
// most 20 rows each; the More flags report a 21st row.
type CalendarSnapshot struct {
	Calendar     calendardomain.Preferences
	Statuses     []sourceapplication.CalendarFetchState
	Upcoming     []sourceapplication.CalendarOccurrence
	MoreUpcoming bool
	Planning     domain.Preferences
	Routes       []domain.Route
	Overrides    []domain.Override
	Notices      []StoredNotice
	MoreNotices  bool
}

// StoredNotice is an unread change notice joined with the occurrence as it is now.
type StoredNotice struct {
	Occurrence           sourceapplication.CalendarOccurrence
	Before, After        calendardomain.ChangeSnapshot
	NoticeRevision       int64
	AcknowledgedRevision int64
	ChangedAt            time.Time
}

// PlannedOccurrence is an occurrence with the override saved for it, if any,
// and the calculation made from the occurrence as it is now.
type PlannedOccurrence struct {
	Occurrence  sourceapplication.CalendarOccurrence
	Override    *domain.Override
	Calculation domain.CalculationResult
}

// ChangeNotice is an unread change shown beside the up-to-date calculation.
type ChangeNotice struct {
	PlannedOccurrence
	Before, After        calendardomain.ChangeSnapshot
	NoticeRevision       int64
	AcknowledgedRevision int64
	ChangedAt            time.Time
}

// CalendarView is everything the Calendar screen needs, read once. Calendar and
// Statuses keep the existing screen's inputs so its warnings stay unchanged.
type CalendarView struct {
	Calendar        calendardomain.Preferences
	Statuses        []sourceapplication.CalendarFetchState
	LatestAttemptAt *time.Time
	LastSuccessAt   *time.Time
	More            bool
	Planning        domain.Preferences
	Occurrences     []PlannedOccurrence
	Notices         []ChangeNotice
	MoreNotices     bool
}

type CalendarPlanner struct {
	repository SnapshotRepository
}

func NewCalendarPlanner(repository SnapshotRepository) *CalendarPlanner {
	return &CalendarPlanner{repository: repository}
}

// View reads one snapshot and calculates each occurrence from its current
// content and saved override. An unread change notice never holds a
// calculation back. Any read or restoration failure is returned, never replaced
// by an empty list or default values.
func (p *CalendarPlanner) View(ctx context.Context, now time.Time, noticeAfter *domain.OccurrenceKey) (CalendarView, error) {
	if now.IsZero() {
		return CalendarView{}, domain.ErrInvalid
	}
	if noticeAfter != nil {
		if _, err := domain.NewOccurrenceKey(*noticeAfter); err != nil {
			return CalendarView{}, domain.ErrInvalid
		}
	}
	snapshot, err := p.repository.ReadCalendarSnapshot(ctx, now.UTC(), noticeAfter)
	if err != nil {
		return CalendarView{}, err
	}
	location, err := time.LoadLocation(snapshot.Calendar.DisplayTimezone)
	if err != nil {
		return CalendarView{}, domain.ErrCorrupt
	}
	overrides := make(map[domain.OccurrenceKey]domain.Override, len(snapshot.Overrides))
	for _, override := range snapshot.Overrides {
		overrides[override.Key] = override
	}
	plan := func(item sourceapplication.CalendarOccurrence) PlannedOccurrence {
		occurrence := item.Occurrence
		planned := PlannedOccurrence{Occurrence: item}
		input := domain.CalculateInput{
			Occurrence: occurrence,
			// A stored event that carries its own recurrence rules and no series ID is a series master, not one occurrence.
			Expanded:        occurrence.RecurringEventID != nil || len(occurrence.Recurrence) == 0,
			Now:             now.UTC(),
			DisplayLocation: location,
			Preferences:     snapshot.Planning.PreferenceValues,
			Routes:          snapshot.Routes,
		}
		if override, ok := overrides[domain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}]; ok {
			planned.Override = &override
			input.Override = &override.Values
		}
		planned.Calculation = domain.Calculate(input)
		return planned
	}

	view := CalendarView{
		Calendar: snapshot.Calendar, Statuses: snapshot.Statuses, More: snapshot.MoreUpcoming, Planning: snapshot.Planning,
		Occurrences: make([]PlannedOccurrence, 0, len(snapshot.Upcoming)), Notices: make([]ChangeNotice, 0, len(snapshot.Notices)),
		MoreNotices: snapshot.MoreNotices,
	}
	summary := sourceapplication.CalendarOverview{Statuses: snapshot.Statuses}
	summary.SummarizeStatuses()
	view.LatestAttemptAt, view.LastSuccessAt = summary.LatestAttemptAt, summary.LastSuccessAt
	for _, item := range snapshot.Upcoming {
		view.Occurrences = append(view.Occurrences, plan(item))
	}
	for _, stored := range snapshot.Notices {
		view.Notices = append(view.Notices, ChangeNotice{
			PlannedOccurrence: plan(stored.Occurrence), Before: stored.Before, After: stored.After,
			NoticeRevision: stored.NoticeRevision, AcknowledgedRevision: stored.AcknowledgedRevision, ChangedAt: stored.ChangedAt,
		})
	}
	return view, nil
}
