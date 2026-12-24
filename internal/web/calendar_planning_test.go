package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

func keyBefore(a, b planningdomain.OccurrenceKey) bool {
	if a.SourceID != b.SourceID {
		return a.SourceID.String() < b.SourceID.String()
	}
	if a.CalendarID != b.CalendarID {
		return a.CalendarID < b.CalendarID
	}
	return a.OccurrenceID < b.OccurrenceID
}

// ReadCalendarSnapshot answers the Calendar screen the way the PostgreSQL
// repository does: candidates that are neither cancelled, declined nor over,
// soonest first and capped at 20; unread notices in key order after the cursor,
// 20 per page and kept whether or not the occurrence still qualifies as a
// candidate; the settings that apply to them. The database behaviour itself is
// checked by the PostgreSQL tests.
func (r *planningSettingsRepository) ReadCalendarSnapshot(ctx context.Context, now time.Time, after *planningdomain.OccurrenceKey) (planningapplication.CalendarSnapshot, error) {
	overview, err := r.calendar.GetCalendarOverview(ctx, now)
	if err != nil {
		return planningapplication.CalendarSnapshot{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snapshotFailure != nil {
		return planningapplication.CalendarSnapshot{}, r.snapshotFailure
	}
	wrap := func(occurrence calendardomain.Occurrence) sourceapplication.CalendarOccurrence {
		return sourceapplication.CalendarOccurrence{
			Occurrence: occurrence, SourceLabel: "Synthetic source", Connection: sourcedomain.ConnectionConnected, Enabled: true,
		}
	}
	keys := make([]planningdomain.OccurrenceKey, 0, len(r.occurrences))
	for key := range r.occurrences {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keyBefore(keys[i], keys[j]) })
	snapshot := planningapplication.CalendarSnapshot{Calendar: overview.Preferences, Statuses: overview.Statuses, Planning: r.preferences}

	var upcoming []calendardomain.Occurrence
	for _, key := range keys {
		occurrence := r.occurrences[key]
		over := occurrence.EndAt != nil && !occurrence.EndAt.After(now)
		if occurrence.StartDate != nil && *occurrence.EndDate <= now.UTC().Format("2006-01-02") {
			over = true
		}
		if occurrence.ProviderStatus != calendardomain.ProviderCancelled && occurrence.SelfResponse != calendardomain.ResponseDeclined && !over {
			upcoming = append(upcoming, occurrence)
		}
	}
	startOf := func(occurrence calendardomain.Occurrence) string {
		if occurrence.StartAt != nil {
			return occurrence.StartAt.UTC().Format(time.RFC3339)
		}
		return *occurrence.StartDate + "T00:00:00Z"
	}
	sort.SliceStable(upcoming, func(i, j int) bool { return startOf(upcoming[i]) < startOf(upcoming[j]) })
	if len(upcoming) > 20 {
		upcoming, snapshot.MoreUpcoming = upcoming[:20], true
	}
	candidates := append([]calendardomain.Occurrence(nil), upcoming...)
	for _, occurrence := range upcoming {
		snapshot.Upcoming = append(snapshot.Upcoming, wrap(occurrence))
	}
	for _, key := range keys {
		change, ok := r.changes[key]
		if !ok || change.noticeRevision <= change.acknowledgedRevision || after != nil && !keyBefore(*after, key) {
			continue
		}
		if len(snapshot.Notices) == 20 {
			snapshot.MoreNotices = true
			break
		}
		snapshot.Notices = append(snapshot.Notices, planningapplication.StoredNotice{
			Occurrence: wrap(r.occurrences[key]), Before: change.before, After: change.after,
			NoticeRevision: change.noticeRevision, AcknowledgedRevision: change.acknowledgedRevision, ChangedAt: change.changedAt,
		})
		candidates = append(candidates, r.occurrences[key])
	}
	for _, occurrence := range candidates {
		key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
		if override, ok := r.overrides[key]; ok {
			snapshot.Overrides = append(snapshot.Overrides, override)
		}
	}
	for _, route := range r.routes {
		snapshot.Routes = append(snapshot.Routes, route)
	}
	return snapshot, nil
}

var syntheticSourceID = uuid.MustParse("00000000-0000-4000-8000-000000000001")

func (h *planningSettingsHarness) setDisplayTimezone(zone string) {
	h.calendar.mu.Lock()
	defer h.calendar.mu.Unlock()
	h.calendar.preferences.DisplayTimezone = zone
}

// seedChange stores a timed occurrence at the given start with an unread change, as the importer would after
// the event moved. It returns the occurrence key.
func (h *planningSettingsHarness) seedChange(index int, from, to time.Time, mutate func(*calendardomain.Occurrence)) planningdomain.OccurrenceKey {
	summary := fmt.Sprintf("Synthetic change %02d", index)
	location := "Office"
	end := to.Add(time.Hour)
	occurrence := calendardomain.Occurrence{
		SourceID: syntheticSourceID, CalendarID: "calendar", OccurrenceID: fmt.Sprintf("event-%02d", index),
		Summary: &summary, Location: &location, StartAt: &to, EndAt: &end,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
	}
	if mutate != nil {
		mutate(&occurrence)
	}
	key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
	h.repository.mu.Lock()
	h.repository.occurrences[key] = occurrence
	h.repository.mu.Unlock()
	fromEnd := from.Add(time.Hour)
	h.repository.recordChange(key, calendardomain.NewChangeSnapshot(&from, &fromEnd, nil, nil, &location), calendardomain.NewChangeSnapshot(occurrence.StartAt, occurrence.EndAt, occurrence.StartDate, occurrence.EndDate, occurrence.Location))
	return key
}

var calendarLinkPattern = regexp.MustCompile(`href="([^"]+)"`)

// followLink returns the href of the first link on the page whose target starts with prefix.
func followLink(t *testing.T, body, prefix string) string {
	t.Helper()
	for _, match := range calendarLinkPattern.FindAllStringSubmatch(body, -1) {
		if target := html.UnescapeString(match[1]); strings.HasPrefix(target, prefix) {
			return target
		}
	}
	t.Fatalf("the page has no link to %s", prefix)
	return ""
}

// Contract: Issue #53 / planning-screens-reachable.
// Why: The owner has to reach the usual departure place, the per-event settings, the change notice and the history from ordinary links and forms alone, with no direct URL and no Google connection, and see each choice change the calculation.
// Risk: A form that omits the origin field wipes it on the next save; a handler nobody links to is dead; a notice that stops the calculation or survives its own closing misleads the person.
func TestOwnerReachesOriginOverrideNoticeAndHistoryFromOrdinaryScreens(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.setDisplayTimezone("Asia/Tokyo")
	key := h.seedOccurrence("Office")
	h.loginOwner(t)
	start := *h.storedOccurrence(key).StartAt

	_, capture := h.page(t, "/captures")
	settingsPath := followLink(t, capture, "/settings/planning")
	_, settings := h.page(t, settingsPath)
	form := formOf(t, settings, "/settings/planning/preferences", "")
	if _, present := form["origin"]; !present {
		t.Fatal("the preferences form has no usual-origin field, so saving it would erase the stored origin")
	}
	form.Set("origin", "Home <1>")
	form.Set("travel", "20")
	form.Set("transport", "walk")
	form.Set("margin", "5")
	if status, _, location := h.submit(t, "/settings/planning/preferences", form); status != http.StatusSeeOther || location != "/settings/planning" {
		t.Fatalf("saving the usual origin status = %d, location %q", status, location)
	}
	_, settings = h.page(t, settingsPath)
	if got := formOf(t, settings, "/settings/planning/preferences", "").Get("origin"); got != "Home <1>" {
		t.Fatalf("the usual origin read back as %q", got)
	}

	_, calendar := h.page(t, followLink(t, settings, "/calendar"))
	calendarText := html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(calendar, ""))
	if !strings.Contains(calendar, "本人設定の出発地を仮定") || !strings.Contains(calendar, "Home &lt;1&gt;") || strings.Contains(calendar, "入力が足りない") ||
		!strings.Contains(calendarText, "準備開始: "+offsetPattern(start.Add(-55*time.Minute), "Asia/Tokyo")) {
		t.Fatalf("the Calendar row did not calculate from the usual origin, say it is an assumption, and show the preparation start with its UTC offset: %s", calendar)
	}

	editPath := followLink(t, calendar, "/calendar/override?")
	_, edit := h.page(t, editPath)
	pinned := formOf(t, edit, "/calendar/override", "")
	pinned.Set("origin_mode", "unknown")
	if status, _, _ := h.submit(t, "/calendar/override", pinned); status != http.StatusSeeOther {
		t.Fatalf("pinning the origin to unknown status = %d", status)
	}
	_, calendar = h.page(t, "/calendar")
	if !strings.Contains(calendar, "出発地が不明です") || !strings.Contains(calendar, "この予定で不明に固定") || strings.Contains(calendar, "本人設定の出発地を仮定") {
		t.Fatal("an origin pinned to unknown fell back to the usual origin")
	}
	_, edit = h.page(t, editPath)
	reset := formOf(t, edit, "/calendar/override/reset", "")
	reset.Set("confirm", "yes")
	if status, _, _ := h.submit(t, "/calendar/override/reset", reset); status != http.StatusSeeOther {
		t.Fatalf("reset status = %d", status)
	}
	_, calendar = h.page(t, "/calendar")
	if !strings.Contains(calendar, "本人設定の出発地を仮定") {
		t.Fatal("after the reset the row did not return to the usual origin")
	}

	_, history := h.page(t, followLink(t, calendar, "/calendar/override/history?"))
	restore := formOf(t, history, "/calendar/override/restore", `name="target_revision" value="1"`)
	restore.Set("confirm", "yes")
	if status, _, _ := h.submit(t, "/calendar/override/restore", restore); status != http.StatusSeeOther || h.storedOverride(key).Revision != 3 {
		t.Fatalf("restoring the earlier version status = %d, revision %d; want 303 and a new version 3", status, h.storedOverride(key).Revision)
	}
	_, calendar = h.page(t, "/calendar")
	if !strings.Contains(calendar, "出発地が不明です") {
		t.Fatal("the restored version was not applied to the calculation")
	}

	_, edit = h.page(t, editPath)
	own := formOf(t, edit, "/calendar/override", "")
	own.Set("origin_mode", "inherit")
	own.Set("preparation", "10")
	if status, _, _ := h.submit(t, "/calendar/override", own); status != http.StatusSeeOther {
		t.Fatalf("saving a preparation time status = %d", status)
	}

	// The importer records a move while the person keeps their override; the notice and the new calculation appear together.
	moved := start.Add(2 * time.Hour)
	movedEnd := moved.Add(time.Hour)
	h.changeOccurrence(key, func(o *calendardomain.Occurrence) { o.StartAt, o.EndAt = &moved, &movedEnd })
	oldEnd := start.Add(time.Hour)
	location := "Office"
	h.repository.recordChange(key, calendardomain.NewChangeSnapshot(&start, &oldEnd, nil, nil, &location), calendardomain.NewChangeSnapshot(&moved, &movedEnd, nil, nil, &location))
	_, noticed := h.page(t, "/calendar")
	shown := html.UnescapeString(noticed)
	shownText := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(shown, "")
	if !strings.Contains(shown, `class="calendar-change"`) || !strings.Contains(shownText, "変更前: "+offsetPattern(start, "Asia/Tokyo")) || !strings.Contains(shownText, "変更後: "+offsetPattern(moved, "Asia/Tokyo")) ||
		!strings.Contains(shownText, "準備時間）を変更後の予定にそのまま適用しています") || !strings.Contains(shownText, "変更前の場所などに合わせた値の可能性があります") ||
		strings.Count(shownText, "準備開始: "+offsetPattern(moved.Add(-35*time.Minute), "Asia/Tokyo")) != 2 {
		t.Fatal("the notice did not show before and after, the warning about the kept preparation time, and the calculation from the new time together with the row")
	}
	if got := h.storedOverride(key).Revision; got != 4 {
		t.Fatalf("an unread notice changed the saved override (revision %d)", got)
	}
	ack := formOf(t, noticed, "/calendar/changes/ack", "")
	if ack.Get("return") != "calendar" {
		t.Fatal("the closing form does not bring the person back to the Calendar screen")
	}
	bad := url.Values{}
	for name, values := range ack {
		bad[name] = values
	}
	bad.Set("return", "https://example.invalid/")
	if status, _, _ := h.submit(t, "/calendar/changes/ack", bad); status != http.StatusBadRequest {
		t.Fatalf("a closing form that names another place to go status = %d, want 400", status)
	}
	if _, stillThere := h.page(t, "/calendar"); !strings.Contains(stillThere, `class="calendar-change"`) {
		t.Fatal("a refused closing form closed the notice")
	}
	if status, _, location := h.submit(t, "/calendar/changes/ack", ack); status != http.StatusSeeOther || location != "/calendar" {
		t.Fatalf("closing the notice status = %d, location %q", status, location)
	}
	_, closed := h.page(t, "/calendar")
	closedText := html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(closed, ""))
	if strings.Contains(closed, `class="calendar-change"`) || strings.Count(closedText, "準備開始: "+offsetPattern(moved.Add(-35*time.Minute), "Asia/Tokyo")) != 1 {
		t.Fatal("the closed notice stayed, or the row's calculation went away with it")
	}
}

// Contract: acquisition quality, unread changes, the leading candidate and later events follow priority order.
// Why: A changed occurrence and an incomplete fetch need attention before the person scans the stored candidate list.
// Risk: Hiding a warning below a list makes stale or changed plans look current.
func TestCalendarPageOrdersChangesBeforeLeadingAndLaterCandidates(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.seedOccurrence("Office")
	h.loginOwner(t)
	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	h.seedChange(98, start.Add(-time.Hour), start, nil)

	_, body := h.page(t, "/calendar")
	body = html.UnescapeString(body)
	sections := []string{
		`<h2 class="title is-4 ui-section-title">取得状態</h2>`,
		`<h2 class="title is-4 ui-section-title">未確認の予定の変更</h2>`,
		`<h2 class="title is-4 ui-section-title">取得済み候補の先頭</h2>`,
		"Synthetic <review> & planning",
		`<h2 class="title is-4 ui-section-title">その後の予定</h2>`,
	}
	previous := -1
	for _, section := range sections {
		position := strings.Index(body, section)
		if position <= previous {
			t.Fatalf("Calendar priority order is missing or reversed at %q", section)
		}
		previous = position
	}
	if !strings.Contains(body[previous:], "Synthetic change 98") {
		t.Fatal("the later-candidate section omitted the following occurrence")
	}
}

func (h *planningSettingsHarness) storedOccurrence(key planningdomain.OccurrenceKey) calendardomain.Occurrence {
	h.repository.mu.Lock()
	defer h.repository.mu.Unlock()
	return h.repository.occurrences[key]
}

// offsetPattern is how the screen writes an instant in a zone: date, time and UTC offset.
func offsetPattern(instant time.Time, zone string) string {
	location, err := time.LoadLocation(zone)
	if err != nil {
		panic(err)
	}
	return instant.In(location).Format(offsetLayout)
}

// Contract: Issue #53 / planning-settings-origin-field.
// Why: Saving the preferences replaces all of them, so an old form without the origin field must be refused, and an invalid origin must come back as typed.
// Risk: Treating a missing field as "no origin" silently deletes the person's usual place on the next unrelated save.
func TestPreferencesSaveRefusesAFormWithoutTheOriginAndKeepsWhatWasTyped(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	_, settings := h.page(t, "/settings/planning")
	form := formOf(t, settings, "/settings/planning/preferences", "")
	form.Set("origin", " Home ")
	if status, _, _ := h.submit(t, "/settings/planning/preferences", form); status != http.StatusSeeOther {
		t.Fatalf("saving an origin status = %d", status)
	}
	_, settings = h.page(t, "/settings/planning")
	if !strings.Contains(settings, "前後に空白があります") {
		t.Fatal("an origin with surrounding spaces was not pointed out")
	}
	stale := formOf(t, settings, "/settings/planning/preferences", "")
	stale.Del("origin")
	if status, _, _ := h.submit(t, "/settings/planning/preferences", stale); status != http.StatusBadRequest || *h.repository.preferences.OriginAlias != " Home " {
		t.Fatalf("a form without the origin field status = %d; the stored origin must stay", status)
	}
	invalid := formOf(t, settings, "/settings/planning/preferences", "")
	invalid.Set("origin", "line\nbreak")
	status, body, _ := h.submit(t, "/settings/planning/preferences", invalid)
	if status != http.StatusBadRequest || !strings.Contains(body, `name="origin" value="line`) {
		t.Fatalf("an origin with a control character status = %d; the typed value must come back", status)
	}
	cleared := formOf(t, settings, "/settings/planning/preferences", "")
	cleared.Set("origin", "")
	if status, _, _ := h.submit(t, "/settings/planning/preferences", cleared); status != http.StatusSeeOther || h.repository.preferences.OriginAlias != nil {
		t.Fatalf("emptying the origin status = %d; it must clear the stored value", status)
	}
}

// Contract: an unread change is its own status axis beside provider, attendance and fetch certainty.
// Why: A tentative or unverified occurrence can also change, and the change must not replace either fact.
// Risk: Merging these axes hides either the event's uncertainty or the update the owner has not acknowledged.
func TestUnreadChangeRendersChangedAlongsideOccurrenceStatuses(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	at := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	h.seedChange(99, at.Add(-time.Hour), at, func(occurrence *calendardomain.Occurrence) {
		occurrence.ProviderStatus = calendardomain.ProviderTentative
		occurrence.SelfResponse = calendardomain.ResponseNeedsAction
		occurrence.LookupState = calendardomain.LookupUnknown
	})

	status, body := h.page(t, "/calendar")
	noticeStart := strings.Index(body, `class="calendar-change"`)
	if status != http.StatusOK || noticeStart < 0 {
		t.Fatalf("Calendar page status=%d did not render its unread notice", status)
	}
	end := strings.Index(body[noticeStart:], "</form></li>")
	if end < 0 {
		t.Fatal("unread notice did not keep its acknowledgement form")
	}
	notice := body[noticeStart : noticeStart+end]
	for _, expected := range []string{`ui-status-changed`, `ui-status-tentative`, `ui-status-unknown`, "未確認の変更", "提供元で仮予定", "出欠未回答", "取得不明", `name="notice_revision"`} {
		if !strings.Contains(notice, expected) {
			t.Errorf("unread notice omitted independent status %q", expected)
		}
	}
}

// Contract: Issue #53 / planning-notices-paging-and-eligibility.
// Why: Every unread change has to be reachable 20 at a time, including ones whose occurrence ended, became all-day or was cancelled, without a calculation being shown for an occurrence that no longer qualifies, and a read failure must say so.
// Risk: A 21st notice with no link, or a notice dropped because its occurrence left the upcoming list, hides a schedule change the owner has not seen; an empty page on a read failure reads as "nothing changed".
func TestUnreadChangesPageByTwentyAndKeepOccurrencesThatNoLongerQualify(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	for index := range 21 {
		h.seedChange(index, start.Add(-time.Hour), start.Add(time.Duration(index)*time.Hour), nil)
	}
	ended := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Hour)
	h.seedChange(30, ended.Add(-time.Hour), ended, nil)
	h.seedChange(31, start, start, func(o *calendardomain.Occurrence) {
		date, endDate := start.Format("2006-01-02"), start.Add(24*time.Hour).Format("2006-01-02")
		o.StartAt, o.EndAt, o.StartDate, o.EndDate = nil, nil, &date, &endDate
	})
	h.seedChange(32, start, start, func(o *calendardomain.Occurrence) { o.ProviderStatus = calendardomain.ProviderCancelled })

	_, first := h.page(t, "/calendar")
	if got := strings.Count(first, `class="calendar-change"`); got != 20 {
		t.Fatalf("the first page lists %d notices, want 20", got)
	}
	next := followLink(t, first, "/calendar?notice_after")
	_, second := h.page(t, next)
	if got := strings.Count(second, `class="calendar-change"`); got != 4 {
		t.Fatalf("the second page lists %d notices, want the remaining 4 (21 upcoming plus the ended, all-day and cancelled ones, 24 in all)", got)
	}
	for _, expected := range []string{"すでに終了しています", "終日の予定です", "予定が取り消されています"} {
		if strings.Count(first+second, expected) < 1 {
			t.Errorf("no notice explained %q", expected)
		}
	}
	ineligible := 0
	for _, block := range strings.Split(second, `class="calendar-change"`)[1:] {
		block = block[:strings.Index(block, "</form></li>")]
		if strings.Contains(block, "逆算の対象外です") {
			ineligible++
			if strings.Contains(block, "準備開始:") {
				t.Fatal("a notice for an occurrence that no longer qualifies still showed a calculation")
			}
		}
	}
	if ineligible != 3 {
		t.Fatalf("%d notices on the second page were marked outside the calculation, want the ended, all-day and cancelled ones", ineligible)
	}

	for _, query := range []string{"notice_after_source=" + syntheticSourceID.String(), "notice_after_calendar=c&notice_after_occurrence=o", "notice_after_source=x&notice_after_calendar=c&notice_after_occurrence=o"} {
		if status, _ := h.page(t, "/calendar?"+query); status != http.StatusBadRequest {
			t.Errorf("incomplete or invalid notice cursor %q status = %d, want 400", query, status)
		}
	}

	h.repository.mu.Lock()
	h.repository.snapshotFailure = context.DeadlineExceeded
	h.repository.mu.Unlock()
	status, body := h.page(t, "/calendar")
	if status != http.StatusServiceUnavailable || strings.Contains(body, "calendar-change") || strings.Contains(body, "現在表示できる予定はありません") {
		t.Fatalf("an unreadable snapshot status = %d; it must not render an empty or partial Calendar", status)
	}
}

// Contract: Issue #53 / planning-calendar-rows-basis.
// Why: Each row has to show the calculated times with their UTC offset, where every value came from, what is missing and where to enter it, and must not turn "no travel needed" into a zero-minute departure.
// Risk: A guessed departure, a hidden "unknown" or a missing offset makes the person leave at the wrong time or trust a value they never set.
func TestCalendarRowsShowTimesBasisAndWhatIsMissing(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.setDisplayTimezone("America/New_York")
	key := h.seedOccurrence("Office")
	h.loginOwner(t)
	start := *h.storedOccurrence(key).StartAt

	_, raw := h.page(t, "/calendar")
	body := html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(raw, ""))
	if !strings.Contains(body, "入力が足りないため") || !strings.Contains(body, "移動時間が不明です") || !strings.Contains(body, "出発地が不明です") ||
		!strings.Contains(body, "準備開始: 未確定") || !strings.Contains(body, "到着目標: "+offsetPattern(start, "America/New_York")) ||
		!strings.Contains(body, "移動: 不明") || !strings.Contains(body, "普段の出発地を設定") ||
		!strings.Contains(raw, `href="/settings/planning">普段の出発地`) {
		t.Fatal("a row without travel time or origin did not show the arrival target, the unknown values and where to enter them")
	}
	sequence := []string{
		"準備開始: 未確定", "出発: 未確定", "到着目標: " + offsetPattern(start, "America/New_York"),
		"予定の開始: " + offsetPattern(start, "America/New_York"),
	}
	previous := -1
	for _, item := range sequence {
		position := strings.Index(body, item)
		if position <= previous {
			t.Fatalf("plan times are not shown in preparation-to-event order at %q", item)
		}
		previous = position
	}

	_, edit := h.page(t, followLink(t, raw, "/calendar/override?"))
	notNeeded := formOf(t, edit, "/calendar/override", "")
	notNeeded.Set("travel_required", "not_required")
	if status, _, _ := h.submit(t, "/calendar/override", notNeeded); status != http.StatusSeeOther {
		t.Fatalf("saving no-travel status = %d", status)
	}
	_, raw = h.page(t, "/calendar")
	body = html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(raw, ""))
	preparation := offsetPattern(start.Add(-45*time.Minute), "America/New_York")
	if !strings.Contains(body, "準備開始: "+preparation) || !strings.Contains(body, "出発: なし（本人指定：移動不要）") || !strings.Contains(body, "準備 30 分（アプリ既定）") || strings.Contains(body, "出発 0 分") {
		t.Fatal("a no-travel row did not show the preparation start with its offset, no departure, and the application defaults as the source")
	}
}
