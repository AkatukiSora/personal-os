package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

type calendarScreenTestRepository struct {
	mu                    sync.Mutex
	preferences           calendardomain.Preferences
	overview              sourceapplication.CalendarOverview
	schedulerCursor       *uuid.UUID
	calendars             map[uuid.UUID][]calendardomain.Calendar
	revisions             map[uuid.UUID]int64
	sourceRevisions       map[uuid.UUID]int64
	catalogSweepStartedAt map[uuid.UUID]*time.Time
	catalogSweepEndedAt   map[uuid.UUID]*time.Time
	failure               error
}

// overviewSnapshots serves the planner the candidates and fetch states a Calendar screen test
// describes through its overview, so those tests exercise the same page as production.
type overviewSnapshots struct{ overview *calendarScreenTestRepository }

func (o overviewSnapshots) ReadCalendarSnapshot(ctx context.Context, now time.Time, _ *planningdomain.OccurrenceKey) (planningapplication.CalendarSnapshot, error) {
	overview, err := o.overview.GetCalendarOverview(ctx, now)
	if err != nil {
		return planningapplication.CalendarSnapshot{}, err
	}
	snapshot := planningapplication.CalendarSnapshot{
		Calendar: overview.Preferences, Statuses: overview.Statuses, Upcoming: overview.Occurrences,
		Planning: planningdomain.Preferences{Revision: 1, UpdatedAt: now.UTC()},
	}
	if len(snapshot.Upcoming) > 20 {
		snapshot.Upcoming, snapshot.MoreUpcoming = snapshot.Upcoming[:20], true
	}
	return snapshot, nil
}

func newCalendarScreenTestRepository(now time.Time) *calendarScreenTestRepository {
	preferences := calendardomain.Preferences{DisplayTimezone: "UTC", Revision: 1, UpdatedAt: now.UTC()}
	return &calendarScreenTestRepository{
		preferences:           preferences,
		overview:              sourceapplication.CalendarOverview{Preferences: preferences},
		calendars:             make(map[uuid.UUID][]calendardomain.Calendar),
		revisions:             make(map[uuid.UUID]int64),
		sourceRevisions:       make(map[uuid.UUID]int64),
		catalogSweepStartedAt: make(map[uuid.UUID]*time.Time),
		catalogSweepEndedAt:   make(map[uuid.UUID]*time.Time),
	}
}

func (r *calendarScreenTestRepository) ListCalendars(_ context.Context, sourceID uuid.UUID, after *string, limit int, selectedOnly bool) ([]calendardomain.Calendar, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return nil, false, r.failure
	}
	items := append([]calendardomain.Calendar(nil), r.calendars[sourceID]...)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	page := make([]calendardomain.Calendar, 0, len(items))
	for _, item := range items {
		if after != nil && item.ID <= *after || selectedOnly && !item.Selected {
			continue
		}
		page = append(page, item)
	}
	hasMore := len(page) > limit
	if hasMore {
		page = page[:limit]
	}
	return page, hasMore, nil
}

func (r *calendarScreenTestRepository) SaveCalendarPage(_ context.Context, sourceID sourcedomain.ID, after *string, expectedPageIDs, selected []string, expectedRevision int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return r.failure
	}
	id := uuid.UUID(sourceID)
	if r.revisions[id] != expectedRevision {
		return sourcedomain.ErrConflict
	}
	items := append([]calendardomain.Calendar(nil), r.calendars[id]...)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	page := make([]int, 0, 20)
	for i, item := range items {
		if after != nil && item.ID <= *after {
			continue
		}
		page = append(page, i)
		if len(page) == 20 {
			break
		}
	}
	for i, itemIndex := range page {
		if i >= len(expectedPageIDs) || items[itemIndex].ID != expectedPageIDs[i] {
			return sourcedomain.ErrConflict
		}
	}
	if len(page) != len(expectedPageIDs) {
		return sourcedomain.ErrConflict
	}
	selectedIDs := make(map[string]struct{}, len(selected))
	for _, selectedID := range selected {
		selectedIDs[selectedID] = struct{}{}
	}
	pageIDs := make(map[string]struct{}, len(page))
	for _, index := range page {
		pageIDs[items[index].ID] = struct{}{}
	}
	for selectedID := range selectedIDs {
		if _, exists := pageIDs[selectedID]; !exists {
			return sourcedomain.ErrInvalidSource
		}
	}
	for _, index := range page {
		item := items[index]
		if _, isSelected := selectedIDs[item.ID]; isSelected && !item.Selected &&
			!calendardomain.ConfirmedInCatalog(item, r.catalogSweepStartedAt[id], r.catalogSweepEndedAt[id]) {
			return sourcedomain.ErrInvalidSource
		}
		_, items[index].Selected = selectedIDs[item.ID]
	}
	r.calendars[id] = items
	r.revisions[id]++
	return nil
}

func (r *calendarScreenTestRepository) GetCalendarOverview(_ context.Context, _ time.Time) (sourceapplication.CalendarOverview, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return sourceapplication.CalendarOverview{}, r.failure
	}
	overview := r.overview
	overview.Preferences = r.preferences
	return overview, nil
}

func (r *calendarScreenTestRepository) GetPreferences(context.Context) (calendardomain.Preferences, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return calendardomain.Preferences{}, r.failure
	}
	return r.preferences, nil
}

func (r *calendarScreenTestRepository) UpdatePreferences(_ context.Context, sourceID sourcedomain.ID, sourceRevision, preferencesRevision int64, timezone string) (calendardomain.Preferences, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return calendardomain.Preferences{}, r.failure
	}
	if r.sourceRevisions[uuid.UUID(sourceID)] != sourceRevision || r.preferences.Revision != preferencesRevision {
		return calendardomain.Preferences{}, sourcedomain.ErrConflict
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return calendardomain.Preferences{}, calendardomain.ErrCorruptCalendar
	}
	r.preferences.DisplayTimezone = timezone
	r.preferences.Revision++
	r.preferences.UpdatedAt = time.Now().UTC()
	return r.preferences, nil
}

func (r *calendarScreenTestRepository) UpdateDisplayTimezone(_ context.Context, expectedRevision int64, timezone string) (calendardomain.Preferences, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return calendardomain.Preferences{}, r.failure
	}
	if r.preferences.Revision != expectedRevision {
		return calendardomain.Preferences{}, sourcedomain.ErrConflict
	}
	if timezone == "Local" {
		return calendardomain.Preferences{}, calendardomain.ErrCorruptCalendar
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return calendardomain.Preferences{}, calendardomain.ErrCorruptCalendar
	}
	r.preferences.DisplayTimezone = timezone
	r.preferences.Revision++
	r.preferences.UpdatedAt = time.Now().UTC()
	return r.preferences, nil
}

func (r *calendarScreenTestRepository) setOverview(overview sourceapplication.CalendarOverview) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.overview = overview
}

func (r *calendarScreenTestRepository) setCalendars(sourceID uuid.UUID, calendars []calendardomain.Calendar, revision int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calendars[sourceID] = append([]calendardomain.Calendar(nil), calendars...)
	r.revisions[sourceID] = revision
}

func (r *calendarScreenTestRepository) setSourceRevision(sourceID uuid.UUID, revision int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sourceRevisions[sourceID] = revision
}

func (r *calendarScreenTestRepository) setSourceCatalogSweep(sourceID uuid.UUID, startedAt, endedAt *time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.catalogSweepStartedAt[sourceID] = startedAt
	r.catalogSweepEndedAt[sourceID] = endedAt
}

func (r *calendarScreenTestRepository) setFailure(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failure = err
}

func (r *calendarScreenTestRepository) selectedCalendars(sourceID uuid.UUID) map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	selected := make(map[string]bool, len(r.calendars[sourceID]))
	for _, item := range r.calendars[sourceID] {
		selected[item.ID] = item.Selected
	}
	return selected
}

func connectedCalendarSource(t *testing.T, h *sourceWebHarness, label string) sourcedomain.Source {
	t.Helper()
	id := sourcedomain.ID(uuid.New())
	source, err := sourcedomain.NewGoogleCalendarSource(id, label)
	if err != nil {
		t.Fatal("create calendar source fixture")
	}
	accountKey := "synthetic-account-" + uuid.NewString()
	now := h.clock.Now().UTC()
	source.AccountKey, source.Connection, source.Enabled = &accountKey, sourcedomain.ConnectionConnected, true
	source.AuthEpoch, source.CreatedAt, source.UpdatedAt = 1, now, now
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[id] = source
	h.sourceRepo.mu.Unlock()
	return source
}

func calendarCSRFToken(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`name="gorilla\.csrf\.Token" value="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("calendar page did not contain a CSRF token")
	}
	return match[1]
}

func calendarEventFixture(sourceID uuid.UUID, index int, now time.Time) sourceapplication.CalendarOccurrence {
	start := now.Add(time.Duration(index+1) * time.Hour).UTC()
	end := start.Add(time.Hour)
	summary := fmt.Sprintf("event-%02d", index)
	occurrence := calendardomain.Occurrence{
		SourceID: sourceID, CalendarID: "primary", OccurrenceID: fmt.Sprintf("event-%02d", index),
		Summary: &summary, StartAt: &start, EndAt: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
		LastConfirmedAt: &now, LastAttemptAt: &now,
	}
	return sourceapplication.CalendarOccurrence{
		Occurrence: occurrence, SourceLabel: "Primary source", CalendarName: stringPointer("Primary"),
		Connection: sourcedomain.ConnectionConnected, Enabled: true,
	}
}

func stringPointer(value string) *string { return &value }

// Contract: The calendar page preserves cached event evidence, warns when it is stale or partial, and renders no more than 20 escaped events.
// Why: Failed or incomplete fetches must not be mistaken for cancellations, and calendar data is untrusted HTML input.
// Risk: A misleading or injectable schedule can cause missed commitments or execute attacker-controlled markup.
func TestCalendarPageRendersCachedEvidenceWithLimitsAndEscaping(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	now := h.clock.Now().UTC()
	sourceID := uuid.New()
	old := now.Add(-10 * time.Minute)
	attempt := now.Add(-2 * time.Minute)
	partial := sourcedomain.FetchPartial
	failed := sourcedomain.FetchFailed
	forbidden := sourcedomain.ErrorForbidden
	notFoundError := sourcedomain.ErrorNotFound
	statuses := []sourceapplication.CalendarFetchState{
		{SourceID: sourceID, SourceRevision: 1, SourceLabel: "Primary source", Connection: sourcedomain.ConnectionConnected, Enabled: true,
			Kind: sourcedomain.FetchCatalog, Outcome: failed, Error: &notFoundError, StartedAt: &attempt, LastSuccessAt: &now},
		{SourceID: sourceID, SourceRevision: 1, SourceLabel: "Primary source", Connection: sourcedomain.ConnectionConnected, Enabled: true,
			Kind: sourcedomain.FetchEvents, CalendarID: "primary", CalendarName: stringPointer("Primary"), Generation: 2, Outcome: partial, Error: &forbidden,
			CandidatesTruncated: true, StartedAt: &attempt, LastSuccessAt: &old},
		{SourceID: sourceID, SourceRevision: 1, SourceLabel: "Primary source", Connection: sourcedomain.ConnectionConnected, Enabled: true,
			Kind: sourcedomain.FetchEvents, CalendarID: "secondary", CalendarName: stringPointer("Secondary"), Generation: 2, Outcome: failed, Error: &forbidden,
			StartedAt: &attempt, LastSuccessAt: &old},
		{SourceID: uuid.New(), SourceLabel: "Paused source", Connection: sourcedomain.ConnectionConnected, Enabled: false,
			Kind: sourcedomain.FetchCatalog, Outcome: sourcedomain.FetchNever},
		{SourceID: uuid.New(), SourceLabel: "Disconnected source", Connection: sourcedomain.ConnectionDisconnected, Enabled: false,
			Kind: sourcedomain.FetchCatalog, Outcome: sourcedomain.FetchNever},
	}
	events := make([]sourceapplication.CalendarOccurrence, 21)
	confirmedGeneration, previousGeneration := int64(2), int64(1)
	for i := range events {
		events[i] = calendarEventFixture(sourceID, i, now)
		events[i].FetchGeneration = confirmedGeneration
		events[i].LastSuccessAt = &old
		events[i].Occurrence.LastConfirmedGeneration = &confirmedGeneration
	}
	events[0].Occurrence.LastConfirmedAt = &old
	events[0].Occurrence.LastConfirmedGeneration = &previousGeneration
	events[1].Occurrence.LastConfirmedGeneration = &previousGeneration
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	overnightStart, overnightEnd := dayStart.Add(23*time.Hour+30*time.Minute), dayStart.Add(24*time.Hour+30*time.Minute)
	events[3].Occurrence.StartAt, events[3].Occurrence.EndAt = &overnightStart, &overnightEnd
	malicious := "<script>calendar-data</script>"
	events[0].Occurrence.Summary = &malicious
	date := now.Add(24 * time.Hour).Format("2006-01-02")
	endDate := now.Add(48 * time.Hour).Format("2006-01-02")
	events[0].Occurrence.StartAt, events[0].Occurrence.EndAt = nil, nil
	events[0].Occurrence.StartDate, events[0].Occurrence.EndDate = &date, &endDate
	unknown := calendardomain.LookupUnknown
	notFound := calendardomain.ErrorNotFound
	events[1].Occurrence.LookupState, events[1].Occurrence.Error = unknown, &notFound
	events[1].Occurrence.SelfResponse = calendardomain.ResponseUnknown
	events[2].Occurrence.ProviderStatus = calendardomain.ProviderTentative
	events[2].Occurrence.SelfResponse = calendardomain.ResponseNeedsAction
	h.calendarRepo.setSourceRevision(sourceID, 1)
	h.calendarRepo.setOverview(sourceapplication.CalendarOverview{
		Preferences: calendardomain.Preferences{DisplayTimezone: "UTC", Revision: 1, UpdatedAt: now},
		Statuses:    statuses, Occurrences: events,
	})

	response, err := h.client.Get(h.app.URL + "/calendar")
	if err != nil {
		t.Fatal("request calendar page")
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("calendar page status = %d, want 200", response.StatusCode)
	}
	token := calendarCSRFToken(t, body)
	sourceVersion := sourceID.String() + ":1"
	savedTimezone := h.post(t, "/calendar/preferences", url.Values{
		"source": {sourceVersion}, "revision": {"1"}, "timezone": {"Asia/Tokyo"}, csrfFormField: {token},
	})
	closeBody(t, savedTimezone.Body)
	if savedTimezone.StatusCode != http.StatusSeeOther {
		t.Fatalf("timezone save status = %d, want 303", savedTimezone.StatusCode)
	}
	h.calendarRepo.mu.Lock()
	updatedTimezone := h.calendarRepo.preferences.DisplayTimezone
	updatedPreferenceRevision := h.calendarRepo.preferences.Revision
	h.calendarRepo.mu.Unlock()
	if updatedTimezone != "Asia/Tokyo" || updatedPreferenceRevision != 2 {
		t.Fatal("timezone save did not persist the validated preference update")
	}
	h.calendarRepo.setSourceRevision(sourceID, 2)
	staleSource := h.post(t, "/calendar/preferences", url.Values{
		"source": {sourceVersion}, "revision": {fmt.Sprint(updatedPreferenceRevision)}, "timezone": {"UTC"}, csrfFormField: {token},
	})
	closeBody(t, staleSource.Body)
	if staleSource.StatusCode != http.StatusConflict {
		t.Fatalf("timezone save with a stale source revision status = %d, want 409", staleSource.StatusCode)
	}
	if got := strings.Count(body, `class="calendar-event"`) + strings.Count(body, `class="calendar-event calendar-event-next"`); got != 20 {
		t.Fatalf("rendered events = %d, want 20", got)
	}
	for _, expected := range []string{
		"Calendar の鮮度", "予定の最終成功取得から5分を超えています", "Calendar 一覧", "取得不能 Calendar", "取得の打切り",
		"停止中", "切断済み", "取得不明。以前の予定内容を保持しています", "出欠不明", "提供元で仮予定", "出欠未回答", "(終日)",
		"今回の取得では未確認", "取得結果が5分を超えて古い可能性があります", "権限が不足しています。", "Calendar が見つかりません。",
		"&lt;script&gt;calendar-data&lt;/script&gt;", "DB に21件以上の候補",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("calendar page omitted %q", expected)
		}
	}
	if strings.Contains(body, "event-20") || strings.Contains(body, "<script>calendar-data</script>") {
		t.Fatal("calendar page rendered an event beyond the limit or unescaped summary")
	}
	if got := strings.Count(body, "取得結果が5分を超えて古い可能性があります"); got != 1 {
		t.Fatalf("rows marked stale by their own confirmation time = %d, want exactly the one stale row", got)
	}
	if !strings.Contains(body, overnightEnd.Format("2006-01-02 15:04 MST")) {
		t.Fatal("overnight event end time omitted its local date")
	}
}

// Contract: a candidate without a calculation status does not render a plan frame.
// Why: The frame makes a zero-value calculation look like missing timing evidence.
// Risk: Blank blocks add visual noise and can imply that the app has meaningful timing evidence.
func TestCalendarOmitsPlanForZeroValueCalculation(t *testing.T) {
	event := calendarEvent(planningapplication.PlannedOccurrence{}, time.Date(2030, time.January, 2, 8, 0, 0, 0, time.UTC), time.UTC)
	data := calendarPageData{
		Shell:     pageShell{Title: "次の予定", ActiveNav: "calendar", Authenticated: true},
		NextEvent: &event,
	}
	var rendered strings.Builder
	if err := calendarPageTemplate.ExecuteTemplate(&rendered, "calendar", data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered.String(), `class="calendar-plan"`) {
		t.Fatal("an event with a zero-value calculation rendered a plan frame")
	}
}

// Contract: Catalog and event fetches running past five minutes are marked incomplete with their start time.
// Why: A worker interruption can leave a running status persisted without an active request.
// Risk: Showing an old running status as current hides a stalled acquisition.
func TestCalendarPageMarksRunningFetchIncompleteAfterFiveMinutes(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	now := h.clock.Now().UTC()
	startedAt := now.Add(-5 * time.Minute)
	sourceID := uuid.New()
	h.calendarRepo.setOverview(sourceapplication.CalendarOverview{
		Preferences: calendardomain.Preferences{DisplayTimezone: "UTC", Revision: 1, UpdatedAt: now},
		Statuses: []sourceapplication.CalendarFetchState{
			{SourceID: sourceID, SourceRevision: 1, SourceLabel: "Primary source", Connection: sourcedomain.ConnectionConnected,
				Kind: sourcedomain.FetchCatalog, Outcome: sourcedomain.FetchRunning, StartedAt: &startedAt},
			{SourceID: sourceID, SourceRevision: 1, SourceLabel: "Primary source", Connection: sourcedomain.ConnectionConnected,
				Kind: sourcedomain.FetchEvents, CalendarID: "primary", CalendarName: stringPointer("Primary"), Outcome: sourcedomain.FetchRunning, StartedAt: &startedAt},
		},
	})
	requestPage := func() string {
		response, err := h.client.Get(h.app.URL + "/calendar")
		if err != nil {
			t.Fatal("request calendar page")
		}
		body := readResponse(t, response)
		closeBody(t, response.Body)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("calendar page status = %d, want 200", response.StatusCode)
		}
		return body
	}
	body := requestPage()
	if strings.Contains(body, "Calendar 一覧が未完了") || strings.Contains(body, "予定取得が未完了") {
		t.Fatal("fetches exactly five minutes old were marked incomplete")
	}
	h.clock.Advance(time.Second)
	body = requestPage()
	startLabel := startedAt.Format("2006-01-02 15:04 MST")
	for _, expected := range []string{"Calendar 一覧が未完了", "予定取得が未完了", startLabel} {
		if !strings.Contains(body, expected) {
			t.Errorf("calendar page omitted aged-running evidence %q", expected)
		}
	}
}

// Contract: A calendar query failure returns an unavailable response without exposing database details.
// Why: Private storage errors must not be rendered into an authenticated page or public response.
// Risk: Leaked errors can expose internal schema and operational details.
func TestCalendarPagesReturnServiceUnavailableOnRepositoryFailure(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	source := connectedCalendarSource(t, h, "Unavailable screen")
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), []calendardomain.Calendar{{SourceID: uuid.UUID(source.ID), ID: "primary", AccessRole: calendardomain.RoleReader}}, source.Revision)
	h.calendarRepo.setFailure(errors.New("private database detail"))
	for _, path := range []string{"/calendar", "/settings/sources/" + uuid.UUID(source.ID).String() + "/calendars"} {
		response, err := h.client.Get(h.app.URL + path)
		if err != nil {
			t.Fatalf("request %s", path)
		}
		body := readResponse(t, response)
		closeBody(t, response.Body)
		if response.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "private database detail") {
			t.Fatalf("request %s returned status %d or exposed repository error", path, response.StatusCode)
		}
	}
}
