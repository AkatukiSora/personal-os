package application

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

// newTestFetcher builds a fetcher whose log is discarded, for tests that do not read it.
func newTestFetcher(repository FetchRepository, tokens AccessTokenProvider, api CalendarAPI) (*Fetcher, error) {
	return NewFetcher(repository, tokens, api, diagnostics.New(io.Discard, diagnostics.LevelError))
}

type fetchRepositoryStub struct {
	source              sourcedomain.Source
	preferences         calendardomain.Preferences
	preferencesFailures int
	calendars           map[string]calendardomain.Calendar
	statuses            map[string]sourcedomain.FetchStatus
	occurrences         map[string]calendardomain.Occurrence
}

func newFetchRepositoryStub(enabled bool) *fetchRepositoryStub {
	id := sourcedomain.ID(uuid.New())
	now := time.Now().UTC()
	account := "synthetic-account"
	return &fetchRepositoryStub{
		source: sourcedomain.Source{
			ID: id, Kind: sourcedomain.GoogleCalendar, Label: "Synthetic source", AccountKey: &account,
			Connection: sourcedomain.ConnectionConnected, Enabled: enabled, Revision: 3, AuthEpoch: 1,
			CreatedAt: now, UpdatedAt: now,
		},
		preferences: calendardomain.Preferences{DisplayTimezone: "Etc/UTC", Revision: 1, UpdatedAt: now},
		calendars:   make(map[string]calendardomain.Calendar), statuses: make(map[string]sourcedomain.FetchStatus),
		occurrences: make(map[string]calendardomain.Occurrence),
	}
}

func (r *fetchRepositoryStub) ListSources(_ context.Context, after *sourcedomain.ID, _ int) ([]sourcedomain.Source, bool, error) {
	if after != nil && string(r.source.ID[:]) <= string((*after)[:]) {
		return nil, false, nil
	}
	return []sourcedomain.Source{r.source}, false, nil
}

func (r *fetchRepositoryStub) GetPreferences(context.Context) (calendardomain.Preferences, error) {
	if r.preferencesFailures > 0 {
		r.preferencesFailures--
		return calendardomain.Preferences{}, errors.New("synthetic temporary database failure")
	}
	return r.preferences, nil
}

func (r *fetchRepositoryStub) AdvanceSchedulerCursor(_ context.Context, sourceID *uuid.UUID) error {
	if sourceID == nil {
		r.preferences.SchedulerSourceCursor = nil
	} else {
		r.preferences.SchedulerSourceCursor = sourceID
	}
	return nil
}

func (r *fetchRepositoryStub) CleanupExpiredOccurrences(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func (r *fetchRepositoryStub) BeginFetch(_ context.Context, sourceID sourcedomain.ID, kind sourcedomain.FetchKind, calendarID string, revision, epoch int64, started time.Time) (sourcedomain.FetchStatus, error) {
	if sourceID != r.source.ID || revision != r.source.Revision || epoch != r.source.AuthEpoch || r.source.Connection != sourcedomain.ConnectionConnected {
		return sourcedomain.FetchStatus{}, sourcedomain.ErrConflict
	}
	if kind == sourcedomain.FetchEvents {
		calendar, ok := r.calendars[calendarID]
		if !ok || !r.source.Enabled || !calendar.Selected || calendar.AccessRole == calendardomain.RoleFreeBusyReader {
			return sourcedomain.FetchStatus{}, sourcedomain.ErrConflict
		}
	}
	key := fetchStatusKey(kind, calendarID)
	previous := r.statuses[key]
	status := sourcedomain.FetchStatus{
		SourceID: sourceID, Kind: kind, CalendarID: calendarID, Generation: previous.Generation + 1,
		StartedAt: &started, Outcome: sourcedomain.FetchRunning, LastSuccessAt: previous.LastSuccessAt, RecheckCursor: previous.RecheckCursor,
		Revision: revision, AuthEpoch: epoch,
	}
	r.statuses[key] = status
	return status, nil
}

func (r *fetchRepositoryStub) CheckFetch(_ context.Context, sourceID sourcedomain.ID, kind sourcedomain.FetchKind, calendarID string, revision, epoch, generation int64) error {
	status, ok := r.statuses[fetchStatusKey(kind, calendarID)]
	if !ok || r.source.ID != sourceID || r.source.Revision != revision || r.source.AuthEpoch != epoch || status.Generation != generation || r.source.Connection != sourcedomain.ConnectionConnected {
		return sourcedomain.ErrConflict
	}
	if kind == sourcedomain.FetchEvents {
		calendar := r.calendars[calendarID]
		if !r.source.Enabled || !calendar.Selected || calendar.AccessRole == calendardomain.RoleFreeBusyReader {
			return sourcedomain.ErrConflict
		}
	}
	return nil
}

func (r *fetchRepositoryStub) SaveFetchStatus(_ context.Context, status sourcedomain.FetchStatus) error {
	key := fetchStatusKey(status.Kind, status.CalendarID)
	current := r.statuses[key]
	if current.Generation != status.Generation || r.source.Revision != status.Revision || r.source.AuthEpoch != status.AuthEpoch {
		return sourcedomain.ErrConflict
	}
	r.statuses[key] = status
	return nil
}

func (r *fetchRepositoryStub) SaveCalendar(_ context.Context, calendar calendardomain.Calendar, revision, epoch, generation int64) error {
	if revision != r.source.Revision || epoch != r.source.AuthEpoch || r.statuses[fetchStatusKey(sourcedomain.FetchCatalog, "")].Generation != generation {
		return sourcedomain.ErrConflict
	}
	if previous, ok := r.calendars[calendar.ID]; ok {
		calendar.Selected = previous.Selected
		calendar.LastFullSweepAt = previous.LastFullSweepAt
	}
	r.calendars[calendar.ID] = calendar
	return nil
}

func (r *fetchRepositoryStub) SaveCatalogProgress(_ context.Context, sourceID sourcedomain.ID, revision, epoch, generation int64, token *string, started, ended *time.Time) error {
	if sourceID != r.source.ID || revision != r.source.Revision || epoch != r.source.AuthEpoch || r.statuses[fetchStatusKey(sourcedomain.FetchCatalog, "")].Generation != generation {
		return sourcedomain.ErrConflict
	}
	r.source.CatalogPageToken, r.source.CatalogSweepStartedAt, r.source.CatalogSweepEndedAt = token, started, ended
	if ended != nil {
		for id, calendar := range r.calendars {
			if calendar.CatalogSeenAt != nil && started != nil && !calendar.CatalogSeenAt.Before(*started) {
				calendar.LastFullSweepAt = ended
				r.calendars[id] = calendar
			}
		}
	}
	return nil
}

func (r *fetchRepositoryStub) ListCalendars(_ context.Context, sourceID uuid.UUID, after *string, limit int, selectedOnly bool) ([]calendardomain.Calendar, bool, error) {
	if sourceID != uuid.UUID(r.source.ID) {
		return nil, false, nil
	}
	items := make([]calendardomain.Calendar, 0, len(r.calendars))
	for _, calendar := range r.calendars {
		if selectedOnly && !calendar.Selected || after != nil && calendar.ID <= *after {
			continue
		}
		items = append(items, calendar)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	return items, more, nil
}

func (r *fetchRepositoryStub) SetCalendarCursor(_ context.Context, sourceID sourcedomain.ID, revision, epoch int64, cursor *string) error {
	if sourceID != r.source.ID || revision != r.source.Revision || epoch != r.source.AuthEpoch || r.source.Connection != sourcedomain.ConnectionConnected {
		return sourcedomain.ErrConflict
	}
	r.source.CalendarCursor = cursor
	return nil
}

func (r *fetchRepositoryStub) ListOccurrenceIDs(_ context.Context, sourceID uuid.UUID, calendarID string, after *string, limit int, _ time.Time) ([]string, bool, error) {
	if sourceID != uuid.UUID(r.source.ID) {
		return nil, false, nil
	}
	ids := make([]string, 0)
	for _, occurrence := range r.occurrences {
		if occurrence.CalendarID == calendarID && occurrence.ProviderStatus != calendardomain.ProviderCancelled && (occurrence.EndAt != nil || occurrence.EndDate != nil) {
			ids = append(ids, occurrence.OccurrenceID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if after != nil && len(ids) > 0 {
		index := sort.SearchStrings(ids, *after)
		if index < len(ids) && ids[index] == *after {
			ids = append(ids[index+1:], ids[:index+1]...)
		} else if index < len(ids) {
			ids = append(ids[index:], ids[:index]...)
		}
	}
	more := len(ids) > limit
	if more {
		ids = ids[:limit]
	}
	return ids, more, nil
}

func (r *fetchRepositoryStub) SaveOccurrence(_ context.Context, occurrence calendardomain.Occurrence, revision, epoch, generation int64) error {
	if revision != r.source.Revision || epoch != r.source.AuthEpoch || r.statuses[fetchStatusKey(sourcedomain.FetchEvents, occurrence.CalendarID)].Generation != generation {
		return sourcedomain.ErrConflict
	}
	key := occurrence.CalendarID + "\x00" + occurrence.OccurrenceID
	if occurrence.LookupState == calendardomain.LookupUnknown {
		if previous, ok := r.occurrences[key]; ok {
			previous.LookupState, previous.Error, previous.LastGeneration = occurrence.LookupState, occurrence.Error, generation
			r.occurrences[key] = previous
			return nil
		}
	}
	r.occurrences[key] = occurrence
	return nil
}

type fetchCycleRepositoryStub struct {
	*fetchRepositoryStub
	sources []sourcedomain.Source
	visits  map[sourcedomain.ID]int
}

func (r *fetchCycleRepositoryStub) ListSources(_ context.Context, after *sourcedomain.ID, limit int) ([]sourcedomain.Source, bool, error) {
	items := append([]sourcedomain.Source(nil), r.sources...)
	sort.Slice(items, func(i, j int) bool { return string(items[i].ID[:]) < string(items[j].ID[:]) })
	page := make([]sourcedomain.Source, 0, len(items))
	for _, source := range items {
		if after == nil || string(source.ID[:]) > string((*after)[:]) {
			page = append(page, source)
		}
	}
	more := len(page) > limit
	if more {
		page = page[:limit]
	}
	return page, more, nil
}

func (r *fetchCycleRepositoryStub) AdvanceSchedulerCursor(ctx context.Context, sourceID *uuid.UUID) error {
	if sourceID != nil {
		r.visits[sourcedomain.ID(*sourceID)]++
	}
	return r.fetchRepositoryStub.AdvanceSchedulerCursor(ctx, sourceID)
}

func fetchStatusKey(kind sourcedomain.FetchKind, calendarID string) string {
	return fmt.Sprintf("%s\x00%s", kind, calendarID)
}

type fetchTokenStub struct{}

func (fetchTokenStub) RefreshAccessToken(context.Context, sourcedomain.ID) (string, error) {
	return "synthetic-access-token", nil
}
func (fetchTokenStub) RefreshAccessTokenForCatalog(context.Context, sourcedomain.ID) (string, error) {
	return "synthetic-access-token", nil
}
func (fetchTokenStub) InvalidateAccessToken(context.Context, sourcedomain.ID, sourcedomain.FetchKind, string) error {
	return nil
}
func (fetchTokenStub) AccessTokenSucceeded(sourcedomain.ID, sourcedomain.FetchKind, string) {}

type fetchAPIStub struct {
	catalog     CatalogPage
	catalogFunc func(context.Context) (CatalogPage, error)
	events      func(context.Context, string, string) (OccurrencePage, error)
}

func (a fetchAPIStub) ListCalendars(ctx context.Context, _, _ string) (CatalogPage, error) {
	if a.catalogFunc != nil {
		return a.catalogFunc(ctx)
	}
	return a.catalog, nil
}
func (a fetchAPIStub) Events(ctx context.Context, _, calendarID, pageToken string, _ time.Time, _ *string) (OccurrencePage, error) {
	if a.events == nil {
		return OccurrencePage{}, nil
	}
	return a.events(ctx, calendarID, pageToken)
}
func (fetchAPIStub) Event(context.Context, string, string, string, *string) (calendardomain.Occurrence, error) {
	return calendardomain.Occurrence{}, errors.New("synthetic lookup failure")
}

type resumeCycleRepository struct {
	*fetchRepositoryStub
	*connectionRepositoryStub
}

func (r *resumeCycleRepository) ListSources(ctx context.Context, after *sourcedomain.ID, limit int) ([]sourcedomain.Source, bool, error) {
	return r.fetchRepositoryStub.ListSources(ctx, after, limit)
}

func (r *resumeCycleRepository) ResumeSource(ctx context.Context, id sourcedomain.ID, revision int64) (sourcedomain.Source, error) {
	source, err := r.connectionRepositoryStub.ResumeSource(ctx, id, revision)
	if err == nil {
		r.fetchRepositoryStub.source = source
	}
	return source, err
}

// Contract: stage2-spec §6.2 and §8.2 / unknown-occurrence-freshness.
// Why: A first-seen malformed row is not evidence that the source scan completed successfully.
// Risk: Advancing last_success_at for unknown data would present stale or incomplete schedules as fresh.
func TestFetcherUnknownCandidateKeepsPartialOutcomeAndPreviousSuccess(t *testing.T) {
	repository := newFetchRepositoryStub(true)
	calendar := calendardomain.Calendar{SourceID: uuid.UUID(repository.source.ID), ID: "calendar-a", AccessRole: calendardomain.RoleReader, Selected: true}
	repository.calendars[calendar.ID] = calendar
	previousSuccess := time.Now().UTC().Add(-time.Hour)
	repository.statuses[fetchStatusKey(sourcedomain.FetchEvents, calendar.ID)] = sourcedomain.FetchStatus{
		SourceID: repository.source.ID, Kind: sourcedomain.FetchEvents, CalendarID: calendar.ID,
		Generation: 1, LastSuccessAt: &previousSuccess, Outcome: sourcedomain.FetchSuccess,
		Revision: repository.source.Revision, AuthEpoch: repository.source.AuthEpoch,
	}
	invalid := calendardomain.ErrorInvalid
	unknown := calendardomain.Occurrence{
		CalendarID: calendar.ID, OccurrenceID: "unknown-without-time", ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseUnknown, LookupState: calendardomain.LookupUnknown, Error: &invalid,
	}
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, fetchAPIStub{
		catalog: CatalogPage{Calendars: []CalendarInfo{{ID: calendar.ID, AccessRole: calendardomain.RoleReader}}},
		events: func(context.Context, string, string) (OccurrencePage, error) {
			return OccurrencePage{Occurrences: []calendardomain.Occurrence{unknown}}, nil
		},
	})
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	if err := fetcher.fetchSource(context.Background(), &cycleRun{}, repository.source); err != nil {
		t.Fatalf("fetch source containing an unknown candidate: %v", err)
	}
	status := repository.statuses[fetchStatusKey(sourcedomain.FetchEvents, calendar.ID)]
	if status.Outcome != sourcedomain.FetchPartial || status.LastSuccessAt == nil || !status.LastSuccessAt.Equal(previousSuccess) {
		t.Fatal("unknown candidate was reported as a complete success or advanced freshness")
	}
	if stored := repository.occurrences[calendar.ID+"\x00"+unknown.OccurrenceID]; stored.LookupState != calendardomain.LookupUnknown || stored.ProviderStatus == calendardomain.ProviderCancelled {
		t.Fatal("unknown candidate was not retained as unknown")
	}
}

// Contract: a scheduler cycle starts after the saved source cursor and wraps without skipping its cursor source.
// Why: Each source must continue receiving one fair attempt per periodic cycle, including a one-source installation.
// Risk: A skipped cursor source can stop Calendar updates forever despite a healthy worker.
func TestFetcherCyclesSourcesAcrossCursorWrap(t *testing.T) {
	base := newFetchRepositoryStub(true)
	other := base.source
	other.ID = sourcedomain.ID(uuid.New())
	other.Connection = sourcedomain.ConnectionDisconnected
	repository := &fetchCycleRepositoryStub{
		fetchRepositoryStub: base,
		sources:             []sourcedomain.Source{base.source, other},
		visits:              map[sourcedomain.ID]int{},
	}
	var catalogCalls int
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, fetchAPIStub{catalogFunc: func(context.Context) (CatalogPage, error) {
		catalogCalls++
		return CatalogPage{}, nil
	}})
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	for range 3 {
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatalf("run synthetic source cycle: %v", err)
		}
	}
	for _, source := range repository.sources {
		if repository.visits[source.ID] != 3 {
			t.Fatalf("source cursor advanced source %v %d times across three cycles, want 3", source.ID, repository.visits[source.ID])
		}
	}
	if catalogCalls != 3 {
		t.Fatalf("single connected source catalog ran %d times across three cycles, want 3", catalogCalls)
	}
}

// Contract: Explicitly resuming a connected paused source makes its selected Calendar run in the next fetch cycle.
// Why: Connection and reauthorization intentionally leave acquisition paused until the owner starts it.
// Risk: A resume action that does not reach the scheduler leaves the user's schedule stale indefinitely.
func TestResumingConnectedSourceFetchesEventsOnNextCycle(t *testing.T) {
	base := newFetchRepositoryStub(false)
	calendar := calendardomain.Calendar{SourceID: uuid.UUID(base.source.ID), ID: "calendar-a", AccessRole: calendardomain.RoleReader, Selected: true}
	base.calendars[calendar.ID] = calendar
	repository := &resumeCycleRepository{
		fetchRepositoryStub:      base,
		connectionRepositoryStub: &connectionRepositoryStub{source: base.source},
	}
	keyring, err := sourcedomain.NewKeyring("synthetic-resume-key", map[string][32]byte{"synthetic-resume-key": {1, 2, 3}})
	if err != nil {
		t.Fatal("configure synthetic resume keyring")
	}
	connections, err := NewConnections(repository, &googleOAuthStub{}, keyring)
	if err != nil {
		t.Fatal("construct source connections")
	}
	revision := base.source.Revision
	resumed, err := connections.Resume(context.Background(), base.source.ID, revision)
	if err != nil || !resumed.Enabled || resumed.Revision != revision+1 {
		t.Fatalf("resume connected source = (%v, %v), want enabled source with advanced revision", resumed.Enabled, err)
	}
	var eventsCalls int
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, fetchAPIStub{
		catalog: CatalogPage{Calendars: []CalendarInfo{{ID: calendar.ID, AccessRole: calendardomain.RoleReader}}},
		events: func(context.Context, string, string) (OccurrencePage, error) {
			eventsCalls++
			return OccurrencePage{}, nil
		},
	})
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	if err := fetcher.Cycle(context.Background()); err != nil {
		t.Fatalf("run fetch cycle after resume: %v", err)
	}
	if eventsCalls != 1 {
		t.Fatalf("events API calls after explicit resume = %d, want 1", eventsCalls)
	}
}

// Contract: a provider list failure retains previously confirmed data and rotates the selected calendar cursor.
// Why: Missing list rows or a failed request do not prove that saved events were cancelled.
// Risk: Losing cached schedule details or pinning work to one slow calendar would hide useful information.
func TestFetcherPreservesEventsOnProviderFailureAndRotatesCalendar(t *testing.T) {
	repository := newFetchRepositoryStub(true)
	now := time.Now().UTC()
	for _, id := range []string{"calendar-a", "calendar-b"} {
		calendar := calendardomain.Calendar{SourceID: uuid.UUID(repository.source.ID), ID: id, AccessRole: calendardomain.RoleReader, Selected: true}
		repository.calendars[id] = calendar
	}
	start, end := now.Add(time.Hour), now.Add(2*time.Hour)
	summary := "Synthetic retained meeting"
	calendar := repository.calendars["calendar-a"]
	repository.occurrences["calendar-a\x00event-existing"] = calendardomain.Occurrence{
		SourceID: uuid.UUID(repository.source.ID), CalendarID: calendar.ID, OccurrenceID: "event-existing",
		Summary: &summary, StartAt: &start, EndAt: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
	}
	api := fetchAPIStub{catalog: CatalogPage{Calendars: []CalendarInfo{{ID: "calendar-a", AccessRole: calendardomain.RoleReader}, {ID: "calendar-b", AccessRole: calendardomain.RoleReader}}}, events: func(context.Context, string, string) (OccurrencePage, error) {
		return OccurrencePage{}, ProviderError{Code: sourcedomain.ErrorTimeout}
	}}
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, api)
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	if err := fetcher.fetchSource(context.Background(), &cycleRun{}, repository.source); err != nil {
		t.Fatalf("run first synthetic source cycle: %v", err)
	}
	retained := repository.occurrences["calendar-a\x00event-existing"]
	if retained.ProviderStatus != calendardomain.ProviderConfirmed || retained.Summary == nil || *retained.Summary != summary || retained.LookupState != calendardomain.LookupFound {
		t.Fatal("failed provider list changed the previously confirmed event")
	}
	if repository.statuses[fetchStatusKey(sourcedomain.FetchEvents, "calendar-a")].Outcome != sourcedomain.FetchFailed || repository.source.CalendarCursor == nil || *repository.source.CalendarCursor != "calendar-a" {
		t.Fatal("failed calendar attempt was not recorded or its cursor was not advanced")
	}
	if err := fetcher.fetchSource(context.Background(), &cycleRun{}, repository.source); err != nil {
		t.Fatalf("run next synthetic source cycle: %v", err)
	}
	if repository.source.CalendarCursor == nil || *repository.source.CalendarCursor != "calendar-b" {
		t.Fatal("calendar scheduler did not advance to the next selected calendar")
	}
}

// Contract: more than twenty displayable candidates are reported as partial, not complete.
// Why: A bounded candidate scan must expose truncation while leaving later work for another cycle.
// Risk: Marking a capped scan complete would overstate calendar freshness.
func TestFetcherMarksMoreThanTwentyCandidatesPartial(t *testing.T) {
	repository := newFetchRepositoryStub(true)
	now := time.Now().UTC()
	calendar := calendardomain.Calendar{SourceID: uuid.UUID(repository.source.ID), ID: "calendar-a", AccessRole: calendardomain.RoleReader, Selected: true}
	repository.calendars[calendar.ID] = calendar
	firstPage := make([]calendardomain.Occurrence, 19)
	for i := range firstPage {
		start := now.Add(time.Duration(i+1) * time.Hour)
		end := start.Add(time.Hour)
		firstPage[i] = calendardomain.Occurrence{
			CalendarID: calendar.ID, OccurrenceID: fmt.Sprintf("event-%02d", i), StartAt: &start, EndAt: &end,
			ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown, LookupState: calendardomain.LookupFound,
		}
	}
	secondPage := make([]calendardomain.Occurrence, 2)
	for i := range secondPage {
		start := now.Add(time.Duration(i+20) * time.Hour)
		end := start.Add(time.Hour)
		secondPage[i] = calendardomain.Occurrence{
			CalendarID: calendar.ID, OccurrenceID: fmt.Sprintf("event-%02d", i+19), StartAt: &start, EndAt: &end,
			ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown, LookupState: calendardomain.LookupFound,
		}
	}
	api := fetchAPIStub{catalog: CatalogPage{Calendars: []CalendarInfo{{ID: calendar.ID, AccessRole: calendardomain.RoleReader}}}, events: func(_ context.Context, _, pageToken string) (OccurrencePage, error) {
		if pageToken == "" {
			return OccurrencePage{Occurrences: firstPage, NextPageToken: stringPointer("synthetic-next-page")}, nil
		}
		return OccurrencePage{Occurrences: secondPage}, nil
	}}
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, api)
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	if err := fetcher.fetchSource(context.Background(), &cycleRun{}, repository.source); err != nil {
		t.Fatalf("run synthetic source cycle: %v", err)
	}
	status := repository.statuses[fetchStatusKey(sourcedomain.FetchEvents, calendar.ID)]
	if status.Outcome != sourcedomain.FetchPartial || !status.CandidatesTruncated || status.LastSuccessAt != nil {
		t.Fatal("candidate cap was reported as a complete successful scan")
	}
	if len(repository.occurrences) != fetchPageSize {
		t.Fatalf("saved %d synthetic candidate rows, want %d", len(repository.occurrences), fetchPageSize)
	}
	if _, exists := repository.occurrences[calendar.ID+"\x00event-20"]; exists {
		t.Fatal("candidate scan saved an event beyond the twenty-candidate cap")
	}
}

// Contract: cancelling the scheduler context ends its immediate cycle without waiting for the next tick.
// Why: Process shutdown must close the fetch loop and all provider requests promptly.
// Risk: A scheduler goroutine that survives shutdown can race the next process over persisted generations.
func TestFetcherRunStopsWhenContextIsCancelled(t *testing.T) {
	repository := newFetchRepositoryStub(false)
	started := make(chan struct{})
	api := fetchAPIStub{catalogFunc: func(ctx context.Context) (CatalogPage, error) {
		close(started)
		<-ctx.Done()
		return CatalogPage{}, ctx.Err()
	}}
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, api)
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- fetcher.Run(ctx) }()
	select {
	case <-started:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("initial scheduler cycle did not start its provider request")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("scheduler returned on cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop after its context was cancelled")
	}
}

// Contract: a transient repository error does not stop the worker and the next cycle resumes fetching.
// Why: A short database outage must not permanently disable Calendar acquisition while Web remains available.
// Risk: Exiting on one persistence error leaves cached schedules stale until the process restarts.
func TestFetcherRunRetriesOnNextCycleAfterRepositoryFailure(t *testing.T) {
	repository := newFetchRepositoryStub(false)
	repository.preferencesFailures = 1
	ticks := make(chan time.Time, 1)
	ticks <- time.Now()
	catalogCalls := make(chan struct{}, 1)
	fetcher, err := newTestFetcher(repository, fetchTokenStub{}, fetchAPIStub{catalogFunc: func(context.Context) (CatalogPage, error) {
		catalogCalls <- struct{}{}
		return CatalogPage{}, nil
	}})
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fetcher.run(ctx, ticks, nil) }()
	select {
	case <-catalogCalls:
		cancel()
	case err := <-done:
		t.Fatalf("periodic worker stopped after temporary repository failure: %v", err)
	case <-time.After(time.Second):
		cancel()
		t.Fatal("next cycle did not retry after temporary repository failure")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("scheduler returned on cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop after its context was cancelled")
	}
}
