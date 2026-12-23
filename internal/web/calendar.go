package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

type calendarNotice struct {
	Title, Detail string
}

type calendarTimezoneSource struct {
	Value, Label string
}

type calendarEventRow struct {
	Summary, Timing, CalendarName, SourceLabel, ConfirmedAt string
	EditURL, HistoryURL                                     string
	Statuses                                                []uiStatusData
	Plan                                                    *planView
}

// calendarChangeRow is an unread change notice with the occurrence as it is
// now and its latest calculation.
type calendarChangeRow struct {
	Event                    calendarEventRow
	ChangedStatus            uiStatusData
	Before, After, ChangedAt string
	Count, Revision          int64
	Reverted                 bool
	Retained                 []string
	Key                      occurrenceKeyFields
}

type calendarPageData struct {
	Shell                                       pageShell
	NextEvent                                   *calendarEventRow
	LaterEvents                                 []calendarEventRow
	Changes                                     []calendarChangeRow
	Notices                                     []calendarNotice
	TimezoneSources                             []calendarTimezoneSource
	LatestAttempt, LastSuccess, DisplayTimezone string
	CalculatedAt, NextChanges                   string
	PreferencesRevision                         int64
	FreshnessWarning, More, ChangesContinued    bool
	CSRFField                                   template.HTML
}

func (s *server) calendar(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planner == nil {
		http.Error(w, "calendar view unavailable", http.StatusServiceUnavailable)
		return
	}
	after, ok := noticeCursor(w, r)
	if !ok {
		return
	}
	now := s.clock.Now()
	// One snapshot supplies the candidates, their fetch quality, the settings and
	// the unread notices; any failure is the whole page's failure, never an empty list.
	view, err := s.planner.View(r.Context(), now, after)
	if err != nil {
		http.Error(w, "予定と変更通知を読み込めません。保存済みの内容は変わっていません。", http.StatusServiceUnavailable)
		return
	}
	location, err := time.LoadLocation(view.Calendar.DisplayTimezone)
	if err != nil {
		http.Error(w, "予定と変更通知を読み込めません。保存済みの内容は変わっていません。", http.StatusServiceUnavailable)
		return
	}
	data := calendarPageData{
		Shell:               s.uiShell("次の予定", "calendar", true),
		LatestAttempt:       formatTime(view.LatestAttemptAt, location),
		LastSuccess:         formatTime(view.LastSuccessAt, location),
		DisplayTimezone:     view.Calendar.DisplayTimezone,
		CalculatedAt:        now.In(location).Format(offsetLayout),
		PreferencesRevision: view.Calendar.Revision,
		FreshnessWarning:    view.LastSuccessAt == nil || now.Sub(*view.LastSuccessAt) > 5*time.Minute,
		More:                view.More,
		ChangesContinued:    after != nil,
		CSRFField:           csrf.TemplateField(r),
	}
	seenTimezoneSources := make(map[uuid.UUID]struct{})
	for _, status := range view.Statuses {
		if status.SourceID == uuid.Nil || status.SourceRevision < 1 {
			continue
		}
		if _, exists := seenTimezoneSources[status.SourceID]; exists {
			continue
		}
		seenTimezoneSources[status.SourceID] = struct{}{}
		data.TimezoneSources = append(data.TimezoneSources, calendarTimezoneSource{
			Value: status.SourceID.String() + ":" + strconv.FormatInt(status.SourceRevision, 10), Label: status.SourceLabel,
		})
	}
	catalogNotices, unavailable, partial, incomplete, sourceStates, staleCalendars := make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{})
	for _, status := range view.Statuses {
		sourceState := ""
		if status.Connection == sourcedomain.ConnectionDisconnected {
			sourceState = "切断済み"
		} else if status.Connection == sourcedomain.ConnectionReauth {
			sourceState = "再同意待ち"
		} else if !status.Enabled {
			sourceState = "停止中"
		}
		if sourceState != "" {
			sourceStates[status.SourceLabel+" — "+sourceState] = struct{}{}
		}
		name := status.SourceLabel
		if status.CalendarName != nil && *status.CalendarName != "" {
			name = status.SourceLabel + " / " + *status.CalendarName
		}
		if status.Kind == sourcedomain.FetchCatalog && (status.Outcome != sourcedomain.FetchSuccess || !status.CatalogComplete) {
			detail := name + " の Calendar 一覧が未完了です（" + fetchOutcomeLabel(status.Outcome) + "）。"
			if status.Outcome == sourcedomain.FetchRunning {
				if status.StartedAt != nil && now.Sub(*status.StartedAt) > 5*time.Minute {
					detail = name + " の Calendar 一覧が未完了です（開始: " + formatTime(status.StartedAt, location) + "）。"
				} else {
					detail = name + " の Calendar 一覧は取得中です。"
				}
			}
			if status.Outcome == sourcedomain.FetchPartial || status.Outcome == sourcedomain.FetchFailed {
				if label := fetchErrorLabel(status.Error); label != "" {
					detail += " " + label
				}
			}
			catalogNotices[detail] = struct{}{}
		}
		if status.Kind == sourcedomain.FetchEvents {
			if status.LastSuccessAt == nil {
				staleCalendars[name+" の予定に成功した取得がありません。"] = struct{}{}
			} else if now.Sub(*status.LastSuccessAt) > 5*time.Minute {
				staleCalendars[name+" の予定の最終成功取得から5分を超えています（"+formatTime(status.LastSuccessAt, location)+"）。"] = struct{}{}
			}
			if status.Outcome == sourcedomain.FetchFailed {
				detail := name + " の予定を取得できませんでした。"
				if label := fetchErrorLabel(status.Error); label != "" {
					detail += " " + label
				}
				unavailable[detail] = struct{}{}
			}
			if status.Outcome == sourcedomain.FetchRunning && status.StartedAt != nil && now.Sub(*status.StartedAt) > 5*time.Minute {
				incomplete[name+" の予定取得が未完了です（開始: "+formatTime(status.StartedAt, location)+"）。"] = struct{}{}
			}
			if status.Outcome == sourcedomain.FetchPartial || status.CandidatesTruncated || status.RecheckTruncated {
				detail := name + " の保存済み候補には未確認の予定があります。"
				if status.CandidatesTruncated {
					detail += " 候補取得を打ち切りました。"
				}
				if status.RecheckTruncated {
					detail += " 既存予定の照合が途中です。"
				}
				if !status.CandidatesTruncated && !status.RecheckTruncated {
					detail += " 取得が部分完了です。"
				}
				if status.Outcome == sourcedomain.FetchPartial {
					if label := fetchErrorLabel(status.Error); label != "" {
						detail += " " + label
					}
				}
				partial[detail] = struct{}{}
			}
		}
	}
	for text := range catalogNotices {
		data.Notices = append(data.Notices, calendarNotice{Title: "Calendar 一覧", Detail: text})
	}
	for text := range unavailable {
		data.Notices = append(data.Notices, calendarNotice{Title: "取得不能 Calendar", Detail: text})
	}
	for text := range partial {
		data.Notices = append(data.Notices, calendarNotice{Title: "取得の打切り", Detail: text})
	}
	for text := range incomplete {
		data.Notices = append(data.Notices, calendarNotice{Title: "未完了の取得", Detail: text})
	}
	for text := range sourceStates {
		data.Notices = append(data.Notices, calendarNotice{Title: "ソースの状態", Detail: text + "。保存済み予定は最新とは限りません。"})
	}
	for text := range staleCalendars {
		data.Notices = append(data.Notices, calendarNotice{Title: "Calendar の鮮度", Detail: text})
	}
	for _, planned := range view.Occurrences {
		event := calendarEvent(planned, now, location)
		if data.NextEvent == nil {
			data.NextEvent = &event
			continue
		}
		data.LaterEvents = append(data.LaterEvents, event)
	}
	for _, notice := range view.Notices {
		occurrence := notice.Occurrence.Occurrence
		key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
		change := calendarChangeRow{
			Event:         calendarEvent(notice.PlannedOccurrence, now, location),
			ChangedStatus: uiStatus(uiStatusChanged, "未確認の変更"),
			Before:        describeChange(notice.Before, location), After: describeChange(notice.After, location),
			ChangedAt: notice.ChangedAt.In(location).Format(offsetLayout),
			Count:     notice.NoticeRevision - notice.AcknowledgedRevision, Revision: notice.NoticeRevision,
			Reverted: calendardomain.SameChangeSnapshot(notice.Before, notice.After), Key: keyFieldsOf(key),
		}
		if notice.Override != nil {
			for _, row := range overrideValueRows(notice.Override.Values) {
				if row.Set {
					change.Retained = append(change.Retained, row.Label)
				}
			}
		}
		data.Changes = append(data.Changes, change)
	}
	if view.MoreNotices && len(data.Changes) > 0 {
		last := view.Notices[len(view.Notices)-1].Occurrence.Occurrence
		data.NextChanges = "/calendar?" + url.Values{
			"notice_after_source": {last.SourceID.String()}, "notice_after_calendar": {last.CalendarID}, "notice_after_occurrence": {last.OccurrenceID},
		}.Encode()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = calendarPageTemplate.ExecuteTemplate(w, "calendar", data)
}

// noticeCursor reads the position in the unread-change list. The three parts
// identify one occurrence and are given together or not at all.
func noticeCursor(w http.ResponseWriter, r *http.Request) (*planningdomain.OccurrenceKey, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err == nil {
		sources, calendars, occurrences := query["notice_after_source"], query["notice_after_calendar"], query["notice_after_occurrence"]
		if len(sources)+len(calendars)+len(occurrences) == 0 {
			return nil, true
		}
		if len(sources) == 1 && len(calendars) == 1 && len(occurrences) == 1 {
			if key, ok := newOccurrenceKey(sources[0], calendars[0], occurrences[0]); ok {
				return &key, true
			}
		}
	}
	http.Error(w, "invalid change notice cursor", http.StatusBadRequest)
	return nil, false
}

// calendarEvent describes one occurrence as the screen shows it: what it is,
// how trustworthy the stored copy is, and the calculation made from it.
func calendarEvent(planned planningapplication.PlannedOccurrence, now time.Time, location *time.Location) calendarEventRow {
	item := planned.Occurrence
	occurrence := item.Occurrence
	statuses := []uiStatusData{uiStatus(uiStatusNeutral, "Google Calendar")}
	addStatus := func(kind uiStatusKind, text string) {
		statuses = append(statuses, uiStatus(kind, text))
	}
	switch occurrence.ProviderStatus {
	case calendardomain.ProviderConfirmed:
		addStatus(uiStatusConfirmed, "提供元で確定")
	case calendardomain.ProviderTentative:
		addStatus(uiStatusTentative, "提供元で仮予定")
	case calendardomain.ProviderCancelled:
		addStatus(uiStatusExcluded, "提供元で取消")
	default:
		addStatus(uiStatusUnknown, "提供元状態不明")
	}
	switch occurrence.SelfResponse {
	case calendardomain.ResponseAccepted:
		addStatus(uiStatusConfirmed, "出欠確認済み")
	case calendardomain.ResponseDeclined:
		addStatus(uiStatusExcluded, "辞退")
	case calendardomain.ResponseTentative:
		addStatus(uiStatusTentative, "仮参加")
	case calendardomain.ResponseNeedsAction:
		addStatus(uiStatusUnknown, "出欠未回答")
	case calendardomain.ResponseOrganizer:
		addStatus(uiStatusNeutral, "本人が主催者")
	case calendardomain.ResponseUnknown:
		addStatus(uiStatusUnknown, "出欠不明")
	default:
		addStatus(uiStatusUnknown, "出欠状態不明")
	}
	if occurrence.LookupState == calendardomain.LookupUnknown {
		addStatus(uiStatusUnknown, "取得不明。以前の予定内容を保持しています")
	} else if occurrence.LookupState != calendardomain.LookupFound {
		addStatus(uiStatusUnknown, "取得状態不明")
	}
	if item.FetchGeneration > 0 && (occurrence.LastConfirmedGeneration == nil || *occurrence.LastConfirmedGeneration < item.FetchGeneration) {
		addStatus(uiStatusUnknown, "今回の取得では未確認")
	}
	if occurrence.LastConfirmedAt == nil {
		addStatus(uiStatusUnknown, "確認時刻がありません")
	} else if now.Sub(*occurrence.LastConfirmedAt) > 5*time.Minute {
		addStatus(uiStatusUnknown, "取得結果が5分を超えて古い可能性があります")
	}
	statuses = append(statuses, sourceConnectionStatus(item.Connection))
	if !item.Enabled {
		addStatus(uiStatusNeutral, "停止中")
	}
	if label := occurrenceErrorLabel(occurrence.Error); label != "" {
		addStatus(uiStatusUnknown, label)
	}
	calendarName := "名称不明"
	if item.CalendarName != nil && *item.CalendarName != "" {
		calendarName = *item.CalendarName
	}
	confirmed := formatTime(occurrence.LastConfirmedAt, location)
	if confirmed == "" {
		confirmed = "未確認"
	}
	summary := "名称なし"
	if occurrence.Summary != nil && *occurrence.Summary != "" {
		summary = *occurrence.Summary
	}
	key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
	editURL := overrideURL("/calendar/override", key)
	var plan *planView
	switch planned.Calculation.Status {
	case planningdomain.CalculationReady, planningdomain.CalculationNeedsInput, planningdomain.CalculationIneligible:
		view := describePlan(planned, editURL)
		plan = &view
	}
	return calendarEventRow{
		Summary: summary, Timing: formatOccurrenceTime(occurrence, location),
		CalendarName: calendarName, SourceLabel: item.SourceLabel,
		Statuses: statuses, ConfirmedAt: confirmed,
		EditURL: editURL, HistoryURL: overrideURL("/calendar/override/history", key),
		Plan: plan,
	}
}

func (s *server) saveCalendarPreferences(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.calendarScreens == nil {
		http.Error(w, "calendar preferences unavailable", http.StatusServiceUnavailable)
		return
	}
	if !parseSourceForm(w, r) {
		return
	}
	revisions, sources, timezones := r.PostForm["revision"], r.PostForm["source"], r.PostForm["timezone"]
	if len(revisions) != 1 || len(sources) != 1 || len(timezones) != 1 {
		http.Error(w, "invalid calendar preference", http.StatusBadRequest)
		return
	}
	revision, err := strconv.ParseInt(revisions[0], 10, 64)
	if err != nil || revision < 1 || strconv.FormatInt(revision, 10) != revisions[0] {
		http.Error(w, "invalid calendar preference revision", http.StatusBadRequest)
		return
	}
	sourceIDText, sourceRevisionText, hasSeparator := strings.Cut(sources[0], ":")
	sourceUUID, err := uuid.Parse(sourceIDText)
	if !hasSeparator || err != nil || sourceUUID == uuid.Nil || sourceUUID.String() != sourceIDText {
		http.Error(w, "invalid calendar source", http.StatusBadRequest)
		return
	}
	sourceRevision, err := strconv.ParseInt(sourceRevisionText, 10, 64)
	if err != nil || sourceRevision < 1 || strconv.FormatInt(sourceRevision, 10) != sourceRevisionText {
		http.Error(w, "invalid calendar source revision", http.StatusBadRequest)
		return
	}
	if err := s.calendarScreens.UpdateTimezone(r.Context(), sourcedomain.ID(sourceUUID), sourceRevision, revision, timezones[0]); err != nil {
		switch {
		case errors.Is(err, sourcedomain.ErrNotFound):
			http.Error(w, "source not found", http.StatusNotFound)
		case errors.Is(err, sourcedomain.ErrConflict):
			http.Error(w, "calendar preferences or source changed; reload and retry", http.StatusConflict)
		case errors.Is(err, calendardomain.ErrCorruptCalendar):
			http.Error(w, "invalid display timezone", http.StatusBadRequest)
		default:
			http.Error(w, "calendar preferences unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	http.Redirect(w, r, "/calendar", http.StatusSeeOther)
}

func formatTime(value *time.Time, location *time.Location) string {
	if value == nil {
		return "まだありません"
	}
	return value.In(location).Format("2006-01-02 15:04 MST")
}

func formatOccurrenceTime(occurrence calendardomain.Occurrence, location *time.Location) string {
	if occurrence.StartDate != nil {
		if occurrence.EndDate == nil {
			return *occurrence.StartDate + " (終日)"
		}
		lastDay, err := time.Parse("2006-01-02", *occurrence.EndDate)
		if err == nil {
			lastDay = lastDay.AddDate(0, 0, -1)
			if lastDay.Format("2006-01-02") == *occurrence.StartDate {
				return *occurrence.StartDate + " (終日)"
			}
			return *occurrence.StartDate + " 〜 " + lastDay.Format("2006-01-02") + " (終日)"
		}
		return *occurrence.StartDate + " 〜 " + *occurrence.EndDate + " (終日)"
	}
	if occurrence.StartAt == nil || occurrence.EndAt == nil {
		return "日時を確認できません"
	}
	start := occurrence.StartAt.In(location)
	end := occurrence.EndAt.In(location)
	endLayout := "15:04 MST"
	if start.Format("2006-01-02") != end.Format("2006-01-02") {
		endLayout = "2006-01-02 15:04 MST"
	}
	return start.Format("2006-01-02 15:04 MST") + " 〜 " + end.Format(endLayout)
}

func fetchOutcomeLabel(outcome sourcedomain.FetchOutcome) string {
	switch outcome {
	case sourcedomain.FetchSuccess:
		return "完了"
	case sourcedomain.FetchPartial:
		return "部分完了"
	case sourcedomain.FetchFailed:
		return "失敗"
	case sourcedomain.FetchRunning:
		return "実行中"
	default:
		return "未取得"
	}
}

func fetchErrorLabel(value *sourcedomain.FetchError) string {
	if value == nil {
		return ""
	}
	switch *value {
	case sourcedomain.ErrorUnauthorized:
		return "再同意が必要です。"
	case sourcedomain.ErrorForbidden:
		return "権限が不足しています。"
	case sourcedomain.ErrorNotFound:
		return "Calendar が見つかりません。"
	case sourcedomain.ErrorRateLimited:
		return "取得制限に達しました。"
	case sourcedomain.ErrorTimeout, sourcedomain.ErrorBudget:
		return "取得時間の上限に達しました。"
	case sourcedomain.ErrorCredential:
		return "接続資格情報を確認できません。"
	default:
		return "Google から予定を取得できませんでした。"
	}
}

func occurrenceErrorLabel(value *calendardomain.ErrorCode) string {
	if value == nil {
		return ""
	}
	switch *value {
	case calendardomain.ErrorUnauthorized:
		return "再同意待ち"
	case calendardomain.ErrorForbidden:
		return "Calendar 権限不足"
	case calendardomain.ErrorNotFound:
		return "取得不明"
	case calendardomain.ErrorRateLimited:
		return "取得制限"
	case calendardomain.ErrorTimeout, calendardomain.ErrorBudget:
		return "取得時間超過"
	case calendardomain.ErrorCredential:
		return "接続資格情報を確認できません"
	default:
		return "取得結果を確認できません"
	}
}
