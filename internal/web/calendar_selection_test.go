package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

// Contract: Calendar selection saves only the displayed page, rejects stale revisions and enforces CSRF.
// Why: A page update must not clear selections outside the page or overwrite a newer owner change.
// Risk: Incorrect targeting could silently stop collecting selected schedules.
func TestCalendarSelectionPageSaveIsScopedAndProtected(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	source := connectedCalendarSource(t, h, "<img src=x onerror=alert(1)>")
	calendars := make([]calendardomain.Calendar, 25)
	catalogSeenAt := h.clock.Now().UTC().Add(-time.Minute)
	completedSweepAt := h.clock.Now().UTC()
	source.CatalogSweepStartedAt, source.CatalogSweepEndedAt = &completedSweepAt, &completedSweepAt
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[source.ID] = source
	h.sourceRepo.mu.Unlock()
	h.calendarRepo.setSourceCatalogSweep(uuid.UUID(source.ID), source.CatalogSweepStartedAt, source.CatalogSweepEndedAt)
	for i := range calendars {
		name := fmt.Sprintf("Calendar %02d", i)
		if i == 0 {
			name = "<script>calendar-name</script>"
		}
		var calendarName = &name
		if i == 1 {
			calendarName = nil
		}
		zone := "Asia/Tokyo"
		var timezone = &zone
		if i == 3 {
			timezone = nil
		}
		access := calendardomain.RoleReader
		if i == 2 {
			access = calendardomain.RoleFreeBusyReader
		}
		calendars[i] = calendardomain.Calendar{
			SourceID: uuid.UUID(source.ID), ID: fmt.Sprintf("calendar-%02d", i), Name: calendarName,
			AccessRole: access, TimeZone: timezone, Selected: i == 24,
			CatalogSeenAt: &catalogSeenAt, LastFullSweepAt: &completedSweepAt,
		}
	}
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), calendars, source.Revision)
	path := "/settings/sources/" + uuid.UUID(source.ID).String() + "/calendars"
	response, err := h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatal("request first calendar page")
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("calendar selection page status = %d, want 200", response.StatusCode)
	}
	if got := strings.Count(body, "<li>"); got != 20 {
		t.Fatalf("calendar rows = %d, want 20", got)
	}
	if strings.Contains(body, "<script>calendar-name</script>") || !strings.Contains(body, "&lt;script&gt;calendar-name&lt;/script&gt;") ||
		strings.Contains(body, "<img src=x onerror=alert(1)>") {
		t.Fatal("calendar selection page did not escape source and calendar labels")
	}
	for _, text := range []string{
		"このページに表示された20件だけを保存します。",
		"ほかのページの選択は変わりません。",
		"名称不明",
		"タイムゾーン",
		"不明",
		"予定の時間と詳細を確認できる権限がありません",
		"次の20件",
	} {
		if !strings.Contains(body, text) {
			t.Errorf("calendar selection page omitted state or scope explanation %q", text)
		}
	}
	if strings.Contains(body, "一覧での存在をまだ確認できていません") {
		t.Fatal("a calendar confirmed by the completed catalog sweep was marked unconfirmed")
	}
	latestSweepStartedAt := completedSweepAt.Add(30 * time.Second)
	latestSweepAt := completedSweepAt.Add(time.Minute)
	source.CatalogSweepStartedAt, source.CatalogSweepEndedAt = &latestSweepStartedAt, &latestSweepAt
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[source.ID] = source
	h.sourceRepo.mu.Unlock()
	h.calendarRepo.setSourceCatalogSweep(uuid.UUID(source.ID), source.CatalogSweepStartedAt, source.CatalogSweepEndedAt)
	for index := range calendars {
		if index == 0 {
			continue
		}
		calendars[index].CatalogSeenAt, calendars[index].LastFullSweepAt = &latestSweepAt, &latestSweepAt
	}
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), calendars, source.Revision)
	response, err = h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatal("request calendar page after a completed catalog sweep")
	}
	body = readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "一覧での存在をまだ確認できていません") {
		t.Fatal("a calendar omitted from the latest completed sweep was not marked unconfirmed")
	}
	nextSweepStartedAt := latestSweepAt.Add(time.Minute)
	source.CatalogSweepStartedAt, source.CatalogSweepEndedAt = &nextSweepStartedAt, nil
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[source.ID] = source
	h.sourceRepo.mu.Unlock()
	h.calendarRepo.setSourceCatalogSweep(uuid.UUID(source.ID), source.CatalogSweepStartedAt, source.CatalogSweepEndedAt)
	response, err = h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatal("request calendar page while the next catalog sweep is in progress")
	}
	body = readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "一覧での存在をまだ確認できていません") {
		t.Fatal("a calendar omitted from the previous sweep appeared confirmed when the next sweep started")
	}
	pendingSeenAt := nextSweepStartedAt.Add(time.Second)
	calendars[0].CatalogSeenAt = &pendingSeenAt
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), calendars, source.Revision)
	response, err = h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatal("request calendar page after a partial catalog observation")
	}
	body = readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "一覧での存在をまだ確認できていません") {
		t.Fatal("a calendar seen after the last completed sweep was not marked unconfirmed")
	}
	token := calendarCSRFToken(t, body)
	pageIDs := make([]string, 20)
	for index := range pageIDs {
		pageIDs[index] = fmt.Sprintf("calendar-%02d", index)
	}
	newSelection := h.post(t, path, url.Values{
		"revision": {fmt.Sprint(source.Revision)}, "page": pageIDs, "selected": {"calendar-00"}, csrfFormField: {token},
	})
	closeBody(t, newSelection.Body)
	if newSelection.StatusCode != http.StatusBadRequest {
		t.Fatalf("selection of a calendar absent from the latest catalog sweep status = %d, want 400", newSelection.StatusCode)
	}
	csrfRejected := h.post(t, path, url.Values{"revision": {fmt.Sprint(source.Revision)}})
	closeBody(t, csrfRejected.Body)
	if csrfRejected.StatusCode != http.StatusForbidden {
		t.Fatalf("calendar selection without CSRF status = %d, want 403", csrfRejected.StatusCode)
	}
	changedCalendars := append([]calendardomain.Calendar(nil), calendars...)
	changedCalendars = append(changedCalendars, calendars[5])
	changedCalendars[len(changedCalendars)-1].ID = "calendar-05a"
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), changedCalendars, source.Revision)
	stalePage := h.post(t, path, url.Values{
		"revision": {fmt.Sprint(source.Revision)}, "page": pageIDs, "selected": {"calendar-00"}, csrfFormField: {token},
	})
	closeBody(t, stalePage.Body)
	if stalePage.StatusCode != http.StatusConflict {
		t.Fatalf("calendar page changed after it was rendered; save status = %d, want 409", stalePage.StatusCode)
	}
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), calendars, source.Revision)
	nextCompletedSweepAt := nextSweepStartedAt.Add(time.Minute)
	source.CatalogSweepEndedAt = &nextCompletedSweepAt
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[source.ID] = source
	h.sourceRepo.mu.Unlock()
	h.calendarRepo.setSourceCatalogSweep(uuid.UUID(source.ID), source.CatalogSweepStartedAt, source.CatalogSweepEndedAt)
	for index := range calendars {
		calendars[index].CatalogSeenAt, calendars[index].LastFullSweepAt = &nextCompletedSweepAt, &nextCompletedSweepAt
	}
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), calendars, source.Revision)
	response, err = h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatal("request calendar page after the latest sweep completed")
	}
	body = readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || strings.Contains(body, "一覧での存在をまだ確認できていません") {
		t.Fatal("calendar was not confirmed after appearing in the completed catalog sweep")
	}
	token = calendarCSRFToken(t, body)
	response = h.post(t, path, url.Values{
		"revision": {fmt.Sprint(source.Revision)}, "page": pageIDs, "selected": {"calendar-00"}, csrfFormField: {token},
	})
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("calendar page save status = %d, want 303", response.StatusCode)
	}
	selected := h.calendarRepo.selectedCalendars(uuid.UUID(source.ID))
	if !selected["calendar-00"] || !selected["calendar-24"] || selected["calendar-01"] {
		t.Fatal("saving the first calendar page changed a different page or failed to update the current page")
	}
	stale := h.post(t, path+"?after=calendar-19", url.Values{
		"revision": {fmt.Sprint(source.Revision)},
		"page":     {"calendar-20", "calendar-21", "calendar-22", "calendar-23", "calendar-24"},
		"selected": {"calendar-24"}, csrfFormField: {token},
	})
	closeBody(t, stale.Body)
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale calendar page save status = %d, want 409", stale.StatusCode)
	}
}

// Contract: An unconnected source cannot save calendar selections and the page says why.
// Why: A visible checkbox must not imply that a pending connection can accept a change.
// Risk: Misleading save affordances could make the owner believe a selection was persisted.
func TestCalendarSelectionPageExplainsConnectionWaitWithoutSave(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	source := connectedCalendarSource(t, h, "pending calendar connection")
	source.Connection = sourcedomain.ConnectionDisconnected
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[source.ID] = source
	h.sourceRepo.mu.Unlock()

	path := "/settings/sources/" + uuid.UUID(source.ID).String() + "/calendars"
	response, err := h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatal("request calendar selection while source is disconnected")
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("calendar selection status = %d, want 200", response.StatusCode)
	}
	if !strings.Contains(body, "未接続") || !strings.Contains(body, "接続済みになるまで選択内容は保存できません。") ||
		!strings.Contains(body, `role="alert"`) || strings.Contains(body, "このページの選択を保存") {
		t.Fatal("disconnected source did not explain unavailable saving through the shared typed alert")
	}
}
