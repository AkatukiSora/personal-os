package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

type calendarSelectionRow struct {
	ID, Name, Access, TimeZone, State string
	Selected, Selectable              bool
}

type calendarSelectionPageData struct {
	SourceID, SourceLabel, Connection, After, Next string
	Revision                                       int64
	Calendars                                      []calendarSelectionRow
	CanSave                                        bool
	CSRFField                                      template.HTML
}

type calendarNotice struct {
	Title, Detail string
}

type calendarTimezoneSource struct {
	Value, Label string
}

type calendarEventRow struct {
	Summary, Timing, CalendarName, SourceLabel, State, ConfirmedAt string
	EditURL, HistoryURL                                            string
	Plan                                                           planView
}

// calendarChangeRow is an unread change notice with the occurrence as it is
// now and its latest calculation.
type calendarChangeRow struct {
	Event                    calendarEventRow
	Before, After, ChangedAt string
	Count, Revision          int64
	Reverted                 bool
	Retained                 []string
	Key                      occurrenceKeyFields
}

type calendarPageData struct {
	Events                                      []calendarEventRow
	Changes                                     []calendarChangeRow
	Notices                                     []calendarNotice
	TimezoneSources                             []calendarTimezoneSource
	LatestAttempt, LastSuccess, DisplayTimezone string
	CalculatedAt, NextChanges                   string
	PreferencesRevision                         int64
	FreshnessWarning, More, ChangesContinued    bool
	CSRFField                                   template.HTML
}

var calendarSelectionTemplate = template.Must(template.New("calendar-selection").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>対象 Calendar</title></head><body><main>
<h1>対象 Calendar</h1><p>{{.SourceLabel}} — {{.Connection}}</p>
{{if .Calendars}}
<form action="/settings/sources/{{.SourceID}}/calendars{{if .After}}?after={{.After}}{{end}}" method="post">
{{.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}">
<ul>{{range .Calendars}}<li><input type="hidden" name="page" value="{{.ID}}">
{{if .Selectable}}<label><input type="checkbox" name="selected" value="{{.ID}}" {{if .Selected}}checked{{end}}>{{.Name}}</label>{{else}}<span>{{.Name}} — {{if eq .Access "freeBusyReader"}}読取権限が不足しています{{else}}一覧での存在が確認できないため新規選択できません{{end}}{{if .Selected}}。保存すると選択解除されます{{end}}</span>{{end}}
<p>権限: {{.Access}}{{if .TimeZone}} / timezone: {{.TimeZone}}{{end}}{{if .State}} / {{.State}}{{end}}</p>
</li>{{end}}</ul>
{{if .CanSave}}<button type="submit">このページの選択を保存</button>{{else}}<p>接続済みになると対象を選択できます。</p>{{end}}
</form>
{{else}}<p>取得済みの Calendar はありません。接続と一覧取得後に、ここへ表示されます。</p>{{end}}
{{if .Next}}<p><a href="/settings/sources/{{.SourceID}}/calendars?after={{.Next}}">次の20件</a></p>{{end}}
<p><a href="/settings/sources">予定ソースへ戻る</a> / <a href="/calendar">次の予定</a></p>
</main></body></html>`))

var calendarPageTemplate = template.Must(template.New("calendar").Parse(occurrenceKeyTemplate + `
{{define "head"}}<p>{{.Timing}}</p><p>Calendar: {{.CalendarName}} / source: {{.SourceLabel}}</p><p>{{.State}}</p><p>最終確認: {{.ConfirmedAt}}</p>{{end}}
{{define "plan"}}<div class="plan"><p class="plan-status">{{.Status}}</p>
{{if .Times}}<ul class="plan-times">{{range .Times}}<li>{{.Label}}: {{.Text}}</li>{{end}}</ul>{{end}}
{{if .Reasons}}<ul class="plan-reasons">{{range .Reasons}}<li>{{.Text}}{{range .Links}} <a href="{{.URL}}">{{.Text}}</a>{{end}}</li>{{end}}</ul>{{end}}
{{if .Basis}}<details><summary>計算の根拠</summary><ul>{{range .Basis}}<li>{{.}}</li>{{end}}</ul></details>{{end}}</div>{{end}}
<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>次の予定</title></head><body><main>
<h1>次の予定</h1>
<p>最新の取得試行: {{.LatestAttempt}}</p><p>最後に成功した取得: {{.LastSuccess}}</p>
{{if .FreshnessWarning}}<p role="alert">取得情報が5分を超えて古いか、まだ成功していません。表示中の予定は最新とは限りません。</p>{{end}}
{{range .Notices}}<section><h2>{{.Title}}</h2><p>{{.Detail}}</p></section>{{end}}
<p>この画面は、開くたびに現在の予定と保存済みの設定から準備開始・出発の時刻を計算し直します（計算時刻 {{.CalculatedAt}}、表示 timezone {{.DisplayTimezone}}）。取得済みの候補の範囲内の次の予定であり、20件より先や未取得の Calendar を含む最短の予定とは限りません。</p>
<p><a href="/settings/planning">本人設定・登録経路・普段の出発地</a></p>
{{if or .Changes .ChangesContinued}}<section class="calendar-changes"><h2>未確認の予定の変更</h2>
<p>予定の開始・終了・場所・日時の種別が変わりました。保存済みの設定は変更後の予定にそのまま適用し、下の計算は変更後の内容によるものです。確認したら「確認したので閉じる」を押してください。押すまでも計算は止まりません。Google の予定そのものの変更は、このアプリでは戻せません。</p>
{{if .Changes}}<ol>{{range .Changes}}<li class="calendar-change"><h3>{{.Event.Summary}}</h3>{{template "head" .Event}}
<p>変更前: {{.Before}}</p><p>変更後: {{.After}}</p><p>検出: {{.ChangedAt}}</p>
{{if gt .Count 1}}<p>未確認の変更が {{.Count}} 回あります。{{if .Reverted}}途中で変更され、現在は元の内容です。{{else}}途中の変更を含みます。{{end}}</p>{{end}}
{{if .Retained}}<p>保存済みの設定（{{range $i, $label := .Retained}}{{if $i}}、{{end}}{{$label}}{{end}}）を変更後の予定にそのまま適用しています。変更前の場所などに合わせた値の可能性があります。<a href="{{.Event.EditURL}}">設定を確認・変更</a> / <a href="{{.Event.HistoryURL}}">履歴・以前の版へ戻す</a></p>{{else}}<p>この予定に保存した設定はありません。<a href="{{.Event.EditURL}}">この予定の設定</a></p>{{end}}
{{template "plan" .Event.Plan}}
<form action="/calendar/changes/ack" method="post">{{$.CSRFField}}{{template "key" .Key}}<input type="hidden" name="notice_revision" value="{{.Revision}}"><input type="hidden" name="return" value="calendar"><button type="submit">確認したので閉じる</button></form></li>{{end}}</ol>
{{else}}<p>このページに未確認の変更はありません。</p>{{end}}
{{if .NextChanges}}<p><a href="{{.NextChanges}}">次の20件の変更通知</a></p>{{end}}
{{if .ChangesContinued}}<p><a href="/calendar">最初の変更通知へ戻る</a></p>{{end}}</section>{{end}}
{{if .TimezoneSources}}<form action="/calendar/preferences" method="post">
{{.CSRFField}}<input type="hidden" name="revision" value="{{.PreferencesRevision}}">
<label for="timezone-source">変更確認に使う予定ソース</label><select id="timezone-source" name="source" required>{{range .TimezoneSources}}<option value="{{.Value}}">{{.Label}}</option>{{end}}</select>
<label for="display-timezone">表示 timezone (IANA)</label><input id="display-timezone" name="timezone" value="{{.DisplayTimezone}}" required>
<button type="submit">表示 timezone を保存</button></form>{{else}}<p>予定ソースを接続すると表示 timezone を設定できます。</p>{{end}}
{{if .Events}}<ol>{{range .Events}}<li class="calendar-event"><h2>{{.Summary}}</h2>{{template "head" .}}
{{template "plan" .Plan}}
<p><a href="{{.EditURL}}">この予定の準備・移動の設定</a> / <a href="{{.HistoryURL}}">設定の履歴・以前の版へ戻す</a></p></li>{{end}}</ol>
{{else}}<p>現在表示できる予定はありません。空き時間を示すものではありません。</p>{{end}}
{{if .More}}<p>DB に21件以上の候補があります。ここでは開始時刻の早い20件だけを表示しています。</p>{{end}}
<p><a href="/settings/sources">予定ソースの管理</a> / <a href="/captures">思考の退避</a></p>
</main></body></html>`))

func (s *server) calendarSelection(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil || s.calendarScreens == nil {
		http.Error(w, "calendar selection unavailable", http.StatusServiceUnavailable)
		return
	}
	id, ok := sourceIDFromPath(w, r)
	if !ok {
		return
	}
	source, err := s.sources.Get(r.Context(), id)
	if err != nil {
		s.writeSourceError(w, err)
		return
	}
	after, ok := calendarCursor(w, r)
	if !ok {
		return
	}
	calendars, hasMore, err := s.calendarScreens.ListCalendars(r.Context(), uuid.UUID(source.ID), after)
	if err != nil {
		http.Error(w, "calendar list unavailable", http.StatusServiceUnavailable)
		return
	}
	data := calendarSelectionPageData{
		SourceID: uuid.UUID(source.ID).String(), SourceLabel: source.Label,
		Connection: sourceConnectionLabel(source.Connection), Revision: source.Revision,
		CSRFField: csrf.TemplateField(r), CanSave: source.Connection == sourcedomain.ConnectionConnected,
	}
	if !source.Enabled && source.Connection == sourcedomain.ConnectionConnected {
		data.Connection += " / 停止中"
	}
	if after != nil {
		data.After = url.QueryEscape(*after)
	}
	for _, calendar := range calendars {
		confirmed := calendardomain.ConfirmedInCatalog(calendar, source.CatalogSweepStartedAt, source.CatalogSweepEndedAt)
		row := calendarSelectionRow{
			ID: calendar.ID, Name: "名称不明", Access: string(calendar.AccessRole),
			Selected:   calendar.Selected,
			Selectable: calendar.AccessRole != calendardomain.RoleFreeBusyReader && (calendar.Selected || confirmed),
		}
		if calendar.Name != nil && *calendar.Name != "" {
			row.Name = *calendar.Name
		}
		if calendar.TimeZone != nil {
			row.TimeZone = *calendar.TimeZone
		}
		if !confirmed {
			row.State = "一覧での存在をまだ確認できていません"
		}
		data.Calendars = append(data.Calendars, row)
	}
	if hasMore && len(calendars) > 0 {
		data.Next = url.QueryEscape(calendars[len(calendars)-1].ID)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = calendarSelectionTemplate.Execute(w, data)
}

func (s *server) saveCalendarSelection(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil || s.calendarScreens == nil {
		http.Error(w, "calendar selection unavailable", http.StatusServiceUnavailable)
		return
	}
	if !parseSourceForm(w, r) {
		return
	}
	id, ok := sourceIDFromPath(w, r)
	if !ok {
		return
	}
	revision, ok := requiredRevision(w, r)
	if !ok {
		return
	}
	after, ok := calendarCursor(w, r)
	if !ok {
		return
	}
	expectedPageIDs := r.PostForm["page"]
	if len(expectedPageIDs) == 0 || len(expectedPageIDs) > 20 {
		http.Error(w, "invalid calendar page", http.StatusBadRequest)
		return
	}
	seenPage := make(map[string]struct{}, len(expectedPageIDs))
	for _, calendarID := range expectedPageIDs {
		if calendarID == "" || len(calendarID) > 2048 || !utf8.ValidString(calendarID) || strings.ContainsRune(calendarID, 0) {
			http.Error(w, "invalid calendar page", http.StatusBadRequest)
			return
		}
		if _, exists := seenPage[calendarID]; exists {
			http.Error(w, "invalid calendar page", http.StatusBadRequest)
			return
		}
		seenPage[calendarID] = struct{}{}
	}
	selected := r.PostForm["selected"]
	if len(selected) > 20 {
		http.Error(w, "too many selected calendars", http.StatusBadRequest)
		return
	}
	seen := make(map[string]struct{}, len(selected))
	for _, calendarID := range selected {
		if calendarID == "" || len(calendarID) > 2048 || !utf8.ValidString(calendarID) || strings.ContainsRune(calendarID, 0) {
			http.Error(w, "invalid calendar selection", http.StatusBadRequest)
			return
		}
		if _, exists := seen[calendarID]; exists {
			http.Error(w, "invalid calendar selection", http.StatusBadRequest)
			return
		}
		seen[calendarID] = struct{}{}
	}
	if err := s.calendarScreens.SaveCalendarPage(r.Context(), id, after, expectedPageIDs, selected, revision); err != nil {
		switch {
		case errors.Is(err, sourcedomain.ErrNotFound):
			http.Error(w, "source not found", http.StatusNotFound)
		case errors.Is(err, sourcedomain.ErrConflict):
			http.Error(w, "source state changed; reload and retry", http.StatusConflict)
		case errors.Is(err, sourcedomain.ErrInvalidSource):
			http.Error(w, "invalid calendar selection", http.StatusBadRequest)
		default:
			http.Error(w, "calendar selection unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	location := "/settings/sources/" + uuid.UUID(id).String() + "/calendars"
	if r.URL.RawQuery != "" {
		location += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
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
		data.Events = append(data.Events, calendarEvent(planned, now, location))
	}
	for _, notice := range view.Notices {
		occurrence := notice.Occurrence.Occurrence
		key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
		change := calendarChangeRow{
			Event:  calendarEvent(notice.PlannedOccurrence, now, location),
			Before: describeChange(notice.Before, location), After: describeChange(notice.After, location),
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
	_ = calendarPageTemplate.Execute(w, data)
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
	state := []string{"Google Calendar"}
	switch occurrence.ProviderStatus {
	case calendardomain.ProviderTentative:
		state = append(state, "提供元で仮予定")
	case calendardomain.ProviderCancelled:
		state = append(state, "提供元で取消")
	}
	switch occurrence.SelfResponse {
	case calendardomain.ResponseDeclined:
		state = append(state, "辞退")
	case calendardomain.ResponseTentative:
		state = append(state, "仮参加")
	case calendardomain.ResponseNeedsAction:
		state = append(state, "出欠未回答")
	case calendardomain.ResponseOrganizer:
		state = append(state, "本人が主催者")
	case calendardomain.ResponseUnknown:
		state = append(state, "出欠不明")
	}
	if occurrence.LookupState == calendardomain.LookupUnknown {
		state = append(state, "取得不明。以前の予定内容を保持しています")
	}
	if item.FetchGeneration > 0 && (occurrence.LastConfirmedGeneration == nil || *occurrence.LastConfirmedGeneration < item.FetchGeneration) {
		state = append(state, "今回の取得では未確認")
	}
	if occurrence.LastConfirmedAt == nil {
		state = append(state, "確認時刻がありません")
	} else if now.Sub(*occurrence.LastConfirmedAt) > 5*time.Minute {
		state = append(state, "取得結果が5分を超えて古い可能性があります")
	}
	if item.Connection == sourcedomain.ConnectionDisconnected {
		state = append(state, "切断済み")
	} else if item.Connection == sourcedomain.ConnectionReauth {
		state = append(state, "再同意待ち")
	} else if !item.Enabled {
		state = append(state, "停止中")
	}
	if label := occurrenceErrorLabel(occurrence.Error); label != "" {
		state = append(state, label)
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
	return calendarEventRow{
		Summary: summary, Timing: formatOccurrenceTime(occurrence, location),
		CalendarName: calendarName, SourceLabel: item.SourceLabel,
		State: strings.Join(state, " / "), ConfirmedAt: confirmed,
		EditURL: editURL, HistoryURL: overrideURL("/calendar/override/history", key),
		Plan: describePlan(planned, editURL),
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

func calendarCursor(w http.ResponseWriter, r *http.Request) (*string, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "invalid calendar cursor", http.StatusBadRequest)
		return nil, false
	}
	values, exists := query["after"]
	if !exists {
		return nil, true
	}
	if len(values) != 1 || values[0] == "" || len(values[0]) > 2048 || !utf8.ValidString(values[0]) || strings.ContainsRune(values[0], 0) {
		http.Error(w, "invalid calendar cursor", http.StatusBadRequest)
		return nil, false
	}
	return &values[0], true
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
