package web

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

const offsetLayout = "2006-01-02 15:04 -07:00"

var planningTransports = []string{"walk", "bicycle", "transit", "car", "other"}

type occurrenceKeyFields struct{ Source, Calendar, Occurrence string }

func keyFieldsOf(key planningdomain.OccurrenceKey) occurrenceKeyFields {
	return occurrenceKeyFields{Source: key.SourceID.String(), Calendar: key.CalendarID, Occurrence: key.OccurrenceID}
}

func overrideURL(path string, key planningdomain.OccurrenceKey) string {
	return path + "?" + url.Values{"source": {key.SourceID.String()}, "calendar": {key.CalendarID}, "occurrence": {key.OccurrenceID}}.Encode()
}

func newOccurrenceKey(source, calendar, occurrence string) (planningdomain.OccurrenceKey, bool) {
	id, err := uuid.Parse(source)
	if err != nil || id.String() != source {
		return planningdomain.OccurrenceKey{}, false
	}
	key, err := planningdomain.NewOccurrenceKey(planningdomain.OccurrenceKey{SourceID: id, CalendarID: calendar, OccurrenceID: occurrence})
	return key, err == nil
}

// occurrenceKeyFromQuery reads exactly the three identifying query parameters.
func occurrenceKeyFromQuery(w http.ResponseWriter, r *http.Request) (planningdomain.OccurrenceKey, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err == nil && len(query) == 3 && len(query["source"]) == 1 && len(query["calendar"]) == 1 && len(query["occurrence"]) == 1 {
		if key, ok := newOccurrenceKey(query["source"][0], query["calendar"][0], query["occurrence"][0]); ok {
			return key, true
		}
	}
	http.Error(w, "invalid occurrence", http.StatusBadRequest)
	return planningdomain.OccurrenceKey{}, false
}

// occurrenceKeyFromForm reads the identifying fields of a POST body. Callers
// have already parsed the form.
func occurrenceKeyFromForm(w http.ResponseWriter, r *http.Request) (planningdomain.OccurrenceKey, bool) {
	source, okSource := planningSingleField(r, "source", true)
	calendar, okCalendar := planningSingleField(r, "calendar", true)
	occurrence, okOccurrence := planningSingleField(r, "occurrence", true)
	if okSource && okCalendar && okOccurrence {
		if key, ok := newOccurrenceKey(source, calendar, occurrence); ok {
			return key, true
		}
	}
	http.Error(w, "invalid occurrence", http.StatusBadRequest)
	return planningdomain.OccurrenceKey{}, false
}

func revisionAtLeast(text string, minimum int64) (int64, bool) {
	revision, err := strconv.ParseInt(text, 10, 64)
	return revision, err == nil && revision >= minimum && strconv.FormatInt(revision, 10) == text
}

// overrideForm holds the text of every input of the override form, so a
// rejected submission is shown back exactly as it was typed.
type overrideForm struct {
	Preparation, Margin, Travel, ArrivalAdvance string
	Transport, Destination                      string
	OriginMode, Origin                          string
	TravelRequired                              string
}

// overridePost is a submitted save form: its inputs and the two hidden values
// that say which stored version and which occurrence content it was made from.
type overridePost struct {
	Form     overrideForm
	Revision string
	Snapshot string
}

var overridePostFields = []string{
	"source", "calendar", "occurrence", "revision", "snapshot", "preparation", "margin", "travel", "arrival_advance",
	"transport", "destination", "origin_mode", "origin", "travel_required",
}

func readOverridePost(r *http.Request) (overridePost, bool) {
	valid := true
	read := func(name string) string {
		value, single := planningSingleField(r, name, true)
		valid = valid && single
		return value
	}
	post := overridePost{
		Form: overrideForm{
			Preparation: read("preparation"), Margin: read("margin"), Travel: read("travel"), ArrivalAdvance: read("arrival_advance"),
			Transport: read("transport"), Destination: read("destination"),
			OriginMode: read("origin_mode"), Origin: read("origin"), TravelRequired: read("travel_required"),
		},
		Revision: read("revision"), Snapshot: read("snapshot"),
	}
	return post, valid
}

// values turns the typed text into override values. A field that is empty
// inherits; the domain rejects the combinations that exclude each other.
func (f overrideForm) values() (planningdomain.OverrideValues, bool) {
	var values planningdomain.OverrideValues
	var okPreparation, okMargin, okTravel, okAdvance, okTransport bool
	values.PreparationMinutes, okPreparation = parsePlanningMinutes(f.Preparation)
	values.MarginMinutes, okMargin = parsePlanningMinutes(f.Margin)
	values.TravelMinutes, okTravel = parsePlanningMinutes(f.Travel)
	values.ArrivalAdvanceMinutes, okAdvance = parsePlanningMinutes(f.ArrivalAdvance)
	values.Transport, okTransport = parsePlanningTransport(f.Transport, true)
	if !okPreparation || !okMargin || !okTravel || !okAdvance || !okTransport {
		return planningdomain.OverrideValues{}, false
	}
	if f.Destination != "" {
		destination := f.Destination
		values.DestinationAlias = &destination
	}
	switch f.OriginMode {
	case "inherit":
		if f.Origin != "" {
			return planningdomain.OverrideValues{}, false
		}
	case "alias":
		origin := f.Origin
		values.OriginAlias = &origin
	case "unknown":
		if f.Origin != "" {
			return planningdomain.OverrideValues{}, false
		}
		values.OriginUnknown = true
	default:
		return planningdomain.OverrideValues{}, false
	}
	switch f.TravelRequired {
	case "":
	case "required", "not_required":
		required := f.TravelRequired == "required"
		values.TravelRequired = &required
	default:
		return planningdomain.OverrideValues{}, false
	}
	return values, true
}

func overrideFormOf(values planningdomain.OverrideValues) overrideForm {
	form := overrideForm{
		Preparation: optionalMinutesText(values.PreparationMinutes), Margin: optionalMinutesText(values.MarginMinutes),
		Travel: optionalMinutesText(values.TravelMinutes), ArrivalAdvance: optionalMinutesText(values.ArrivalAdvanceMinutes),
		OriginMode: "inherit",
	}
	if values.Transport != nil {
		form.Transport = string(*values.Transport)
	}
	if values.DestinationAlias != nil {
		form.Destination = *values.DestinationAlias
	}
	switch {
	case values.OriginUnknown:
		form.OriginMode = "unknown"
	case values.OriginAlias != nil:
		form.OriginMode, form.Origin = "alias", *values.OriginAlias
	}
	if values.TravelRequired != nil {
		form.TravelRequired = "not_required"
		if *values.TravelRequired {
			form.TravelRequired = "required"
		}
	}
	return form
}

// valueRow is one labelled value. Set is true when the person gave the value
// themselves, as opposed to leaving it to inherit.
type valueRow struct {
	Label, Text string
	Set         bool
}

// overrideValueRows lists every override value in a fixed order, with the
// inherited ones named as such, so two versions can be compared row by row.
func overrideValueRows(values planningdomain.OverrideValues) []valueRow {
	minutes := func(label string, value *planningdomain.Minutes) valueRow {
		if value == nil {
			return valueRow{Label: label, Text: "継承"}
		}
		return valueRow{Label: label, Text: strconv.Itoa(int(*value)) + " 分", Set: true}
	}
	origin := valueRow{Label: "出発地", Text: "継承（普段の場所）"}
	switch {
	case values.OriginUnknown:
		origin.Text, origin.Set = "不明に固定", true
	case values.OriginAlias != nil:
		origin.Text, origin.Set = *values.OriginAlias, true
	}
	transport, destination, travelRequired := valueRow{Label: "移動手段", Text: "継承"}, valueRow{Label: "目的地", Text: "継承（予定の場所）"}, valueRow{Label: "移動の要否", Text: "継承（移動あり扱い）"}
	if values.Transport != nil {
		transport.Text, transport.Set = string(*values.Transport), true
	}
	if values.DestinationAlias != nil {
		destination.Text, destination.Set = *values.DestinationAlias, true
	}
	if values.TravelRequired != nil {
		travelRequired.Text, travelRequired.Set = "移動不要", true
		if *values.TravelRequired {
			travelRequired.Text = "移動あり"
		}
	}
	return []valueRow{
		minutes("準備時間", values.PreparationMinutes), minutes("余裕時間", values.MarginMinutes),
		minutes("移動時間", values.TravelMinutes), minutes("到着の前倒し", values.ArrivalAdvanceMinutes),
		transport, origin, destination, travelRequired,
	}
}

func locationText(location *string) string {
	switch {
	case location == nil:
		return "なし"
	case *location == "":
		return "（空）"
	}
	return *location
}

func describeOccurrence(occurrence calendardomain.Occurrence, location *time.Location) string {
	if occurrence.StartAt != nil && occurrence.EndAt != nil {
		return occurrence.StartAt.In(location).Format(offsetLayout) + " 〜 " + occurrence.EndAt.In(location).Format(offsetLayout) + "（" + location.String() + "）"
	}
	return formatOccurrenceTime(occurrence, location)
}

func describeSnapshot(snapshot planningdomain.OccurrenceSnapshot, location *time.Location) string {
	text := "日時を確認できません"
	if snapshot.StartAt != nil && snapshot.EndAt != nil {
		text = snapshot.StartAt.In(location).Format(offsetLayout) + " 〜 " + snapshot.EndAt.In(location).Format(offsetLayout)
	}
	return text + " / 場所: " + locationText(snapshot.Location)
}

func describeChange(snapshot calendardomain.ChangeSnapshot, location *time.Location) string {
	text := "日時なし"
	switch {
	case snapshot.Kind == calendardomain.ChangeTimed && snapshot.StartAt != nil && snapshot.EndAt != nil:
		text = snapshot.StartAt.In(location).Format(offsetLayout) + " 〜 " + snapshot.EndAt.In(location).Format(offsetLayout)
	case snapshot.Kind == calendardomain.ChangeAllDay && snapshot.StartDate != nil && snapshot.EndDate != nil:
		text = "終日 " + *snapshot.StartDate + " 〜 " + *snapshot.EndDate + "（終了日は含まない）"
	}
	return text + " / 場所: " + locationText(snapshot.Location)
}

func parseShownSnapshot(text string) (planningdomain.OccurrenceSnapshot, bool) {
	var snapshot planningdomain.OccurrenceSnapshot
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	return snapshot, decoder.Decode(&snapshot) == nil
}

type changeView struct {
	Before, After, ChangedAt string
	Count, Revision          int64
}

type overridePage struct {
	CSRFField                 template.HTML
	Message                   string
	Key                       occurrenceKeyFields
	EditURL, HistoryURL       string
	HasTarget                 bool
	Summary, Timing, Location string
	Savable, ShowForm         bool
	Revision, Snapshot        string
	Form                      overrideForm
	Transports                []string
	UsualOrigin               string
	HasOverride               bool
	CurrentRevision           int64
	Current                   []valueRow
	Change                    *changeView
}

type diffRow struct {
	Label, Current, Version string
	Changed                 bool
}

type overrideVersionView struct {
	Revision             int64
	Current, Restorable  bool
	ChangedAt, Confirmed string
	Rows                 []diffRow
}

type overrideHistoryPage struct {
	CSRFField                 template.HTML
	Message                   string
	Key                       occurrenceKeyFields
	EditURL                   string
	Summary, Timing, Location string
	Savable                   bool
	Snapshot                  string
	CurrentRevision           int64
	Versions                  []overrideVersionView
}

// occurrenceKeyTemplate renders the three fields that identify one occurrence.
const occurrenceKeyTemplate = `{{define "key"}}<input type="hidden" name="source" value="{{.Source}}"><input type="hidden" name="calendar" value="{{.Calendar}}"><input type="hidden" name="occurrence" value="{{.Occurrence}}">{{end}}`

var overrideTemplates = template.Must(template.New("override").Parse(occurrenceKeyTemplate + `
{{define "edit"}}<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>予定別の設定</title></head><body><main>
<h1>予定別の設定</h1>{{if .Message}}<p role="alert">{{.Message}}</p>{{end}}
{{if .HasTarget}}<section class="override-target"><h2>対象の予定</h2><p>{{.Summary}}</p><p>{{.Timing}}</p><p>場所: {{.Location}}</p>
<p>この設定はこのアプリの補助情報です。Google の予定は変更されません。</p></section>
{{if .Change}}<section class="occurrence-change"><h2>この予定は変更されました（未確認 {{.Change.Count}} 回）</h2>
<p>変更前: {{.Change.Before}}</p><p>変更後: {{.Change.After}}</p><p>検出: {{.Change.ChangedAt}}</p>
<p>保存済みの設定は変更後の予定にそのまま適用しています。変更前の場所などに合わせた値の可能性があります。</p>
<form action="/calendar/changes/ack" method="post">{{.CSRFField}}{{template "key" .Key}}<input type="hidden" name="notice_revision" value="{{.Change.Revision}}"><button type="submit">確認したので閉じる</button></form></section>{{end}}
{{if .Current}}<section class="override-current"><h2>現在保存されている設定（版 {{.CurrentRevision}}）</h2><ul>{{range .Current}}<li>{{.Label}}: {{.Text}}</li>{{end}}</ul></section>{{end}}
{{if not .Savable}}<p>この予定は現在、逆算の対象外（取消・辞退・仮予定・出欠未確認・終日・終了済みのいずれか）のため、新しい設定を保存できません。{{if .HasOverride}}保存済みの設定は残り、対象に戻ると再び適用されます。{{end}}</p>{{end}}
{{else}}<p role="alert">予定を読み込めませんでした。入力内容は保持されています。</p>{{end}}
{{if .ShowForm}}<form action="/calendar/override" method="post">{{.CSRFField}}{{template "key" .Key}}<input type="hidden" name="revision" value="{{.Revision}}"><input type="hidden" name="snapshot" value="{{.Snapshot}}">
<p>空欄は継承（全体設定・登録経路・アプリ既定）です。0 は本人が指定した 0 分です。</p>
<label>準備時間（分）<input name="preparation" value="{{.Form.Preparation}}" inputmode="numeric"></label>
<label>余裕時間（分）<input name="margin" value="{{.Form.Margin}}" inputmode="numeric"></label>
<label>移動時間（分）<input name="travel" value="{{.Form.Travel}}" inputmode="numeric"></label>
<label>到着の前倒し（分）<input name="arrival_advance" value="{{.Form.ArrivalAdvance}}" inputmode="numeric"></label>
<label>移動手段<select name="transport"><option value="">継承</option>{{range .Transports}}<option value="{{.}}" {{if eq . $.Form.Transport}}selected{{end}}>{{.}}</option>{{end}}</select></label>
<label>目的地 alias（空欄は予定の場所）<input name="destination" value="{{.Form.Destination}}"></label>
<fieldset><legend>出発地</legend>
<label><input type="radio" name="origin_mode" value="inherit" {{if eq .Form.OriginMode "inherit"}}checked{{end}}>普段の場所を使う{{if .UsualOrigin}}（本人設定の出発地を仮定: {{.UsualOrigin}}）{{else}}（未設定）{{end}}</label>
<label><input type="radio" name="origin_mode" value="alias" {{if eq .Form.OriginMode "alias"}}checked{{end}}>この予定の場所を指定</label><label>出発地 alias<input name="origin" value="{{.Form.Origin}}"></label>
<label><input type="radio" name="origin_mode" value="unknown" {{if eq .Form.OriginMode "unknown"}}checked{{end}}>不明</label></fieldset>
<label>移動の要否<select name="travel_required"><option value="" {{if eq .Form.TravelRequired ""}}selected{{end}}>継承（移動あり扱い）</option><option value="required" {{if eq .Form.TravelRequired "required"}}selected{{end}}>移動あり</option><option value="not_required" {{if eq .Form.TravelRequired "not_required"}}selected{{end}}>移動不要</option></select></label>
<button type="submit">保存</button></form>{{end}}
{{if .HasOverride}}<form action="/calendar/override/reset" method="post">{{.CSRFField}}{{template "key" .Key}}<input type="hidden" name="revision" value="{{.CurrentRevision}}"><label><input type="checkbox" name="confirm" value="yes" required>この予定の設定をすべて継承に戻す（履歴には残ります）</label><button type="submit">継承に戻す</button></form>{{end}}
<p><a href="{{.HistoryURL}}">履歴・以前の版へ戻す</a> / <a href="/calendar">次の予定へ戻る</a></p>
</main></body></html>{{end}}
{{define "history"}}<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>予定別設定の履歴</title></head><body><main>
<h1>予定別設定の履歴</h1>{{if .Message}}<p role="alert">{{.Message}}</p>{{end}}
<section class="override-target"><h2>対象の予定</h2><p>{{.Summary}}</p><p>{{.Timing}}</p><p>場所: {{.Location}}</p></section>
<p>戻せるのは、このアプリに保存した設定の以前の版です。Google の予定の日時・場所・取消は戻せません。直近 10 版（現在の版を含む）が残り、戻した結果は現在の版の次の新しい版として保存されます。履歴は消えません。保存当時の予定の内容は説明用で、戻しても現在の予定の内容が使われます。</p>
{{if not .Savable}}<p>この予定は現在、逆算の対象外のため、以前の版へは戻せません。</p>{{end}}
{{if .Versions}}<ol>{{range .Versions}}<li class="override-version"><h2>版 {{.Revision}}{{if .Current}}（現在）{{end}}</h2><p>保存: {{.ChangedAt}}</p><p>保存当時の予定: {{.Confirmed}}</p>
<table><tr><th></th><th>現在</th><th>この版</th></tr>{{range .Rows}}<tr><th>{{.Label}}</th><td>{{.Current}}</td><td>{{.Version}}{{if .Changed}}（現在と異なる）{{end}}</td></tr>{{end}}</table>
{{if .Restorable}}<form action="/calendar/override/restore" method="post">{{$.CSRFField}}{{template "key" $.Key}}<input type="hidden" name="expected_revision" value="{{$.CurrentRevision}}"><input type="hidden" name="target_revision" value="{{.Revision}}"><input type="hidden" name="snapshot" value="{{$.Snapshot}}"><label><input type="checkbox" name="confirm" value="yes" required>この版の値を現在の予定に適用する</label><button type="submit">この版へ戻す</button></form>{{end}}</li>{{end}}</ol>
{{else}}<p>この予定に保存された設定の履歴はありません。</p>{{end}}
<p><a href="{{.EditURL}}">予定別の設定へ戻る</a></p>
</main></body></html>{{end}}`))

func (s *server) writeOverridePage(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = overrideTemplates.ExecuteTemplate(w, name, data)
}

func occurrenceSummary(occurrence calendardomain.Occurrence) string {
	if occurrence.Summary != nil && *occurrence.Summary != "" {
		return *occurrence.Summary
	}
	return "名称なし"
}

func overrideErrorResponse(err error) (int, string) {
	switch {
	case errors.Is(err, planningdomain.ErrInvalid):
		return http.StatusBadRequest, "入力内容を確認してください。"
	case errors.Is(err, planningdomain.ErrConflict):
		return http.StatusConflict, "保存済みの設定または予定の内容が変わっています。再読み込みして現在の値を確認してから、もう一度操作してください。"
	default:
		return http.StatusServiceUnavailable, "処理を完了できませんでした。入力内容は保持されています。再読み込みして保存状態を確認してください。"
	}
}

// renderOverride shows one occurrence's override form. posted is the rejected
// submission, whose inputs and hidden versions are kept as sent while the
// stored values are shown beside them; nil means a plain read.
func (s *server) renderOverride(w http.ResponseWriter, r *http.Request, status int, message string, key planningdomain.OccurrenceKey, posted *overridePost) {
	page := overridePage{
		CSRFField: csrf.TemplateField(r), Message: message, Key: keyFieldsOf(key),
		EditURL: overrideURL("/calendar/override", key), HistoryURL: overrideURL("/calendar/override/history", key),
		Transports: planningTransports, ShowForm: posted != nil,
	}
	target, err := s.planning.GetOverrideTarget(r.Context(), key)
	var location *time.Location
	if err == nil {
		location, err = time.LoadLocation(target.DisplayTimezone)
	}
	switch {
	case errors.Is(err, planningdomain.ErrNotFound):
		http.Error(w, "occurrence not found", http.StatusNotFound)
		return
	case err != nil && posted == nil:
		http.Error(w, "override unavailable", http.StatusServiceUnavailable)
		return
	case err != nil:
		status, page.ShowForm = http.StatusServiceUnavailable, true
	default:
		page.HasTarget = true
		occurrence := target.Occurrence
		page.Summary, page.Timing, page.Location = occurrenceSummary(occurrence), describeOccurrence(occurrence, location), locationText(occurrence.Location)
		page.Savable, page.ShowForm = target.Savable, target.Savable || posted != nil
		if target.UsualOriginAlias != nil {
			page.UsualOrigin = *target.UsualOriginAlias
		}
		page.Revision = "0"
		page.Form = overrideFormOf(planningdomain.OverrideValues{})
		if target.Override != nil {
			page.HasOverride, page.CurrentRevision = true, target.Override.Revision
			page.Revision, page.Form = strconv.FormatInt(target.Override.Revision, 10), overrideFormOf(target.Override.Values)
			if posted != nil || !target.Savable {
				page.Current = overrideValueRows(target.Override.Values)
			}
		}
		if target.Savable {
			encoded, err := json.Marshal(target.Snapshot)
			if err != nil {
				http.Error(w, "override unavailable", http.StatusServiceUnavailable)
				return
			}
			page.Snapshot = string(encoded)
		}
		if change := target.Change; change != nil {
			page.Change = &changeView{
				Before: describeChange(change.Before, location), After: describeChange(change.After, location),
				ChangedAt: change.ChangedAt.In(location).Format(offsetLayout),
				Count:     change.NoticeRevision - change.AcknowledgedRevision, Revision: change.NoticeRevision,
			}
		}
	}
	if posted != nil {
		page.Form, page.Revision, page.Snapshot = posted.Form, posted.Revision, posted.Snapshot
	}
	s.writeOverridePage(w, status, "edit", page)
}

func (s *server) overrideEdit(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	key, ok := occurrenceKeyFromQuery(w, r)
	if !ok {
		return
	}
	s.renderOverride(w, r, http.StatusOK, "", key, nil)
}

// overrideFailed answers a rejected write by showing the form again with the
// reason; a target that no longer exists has no form to show.
func (s *server) overrideFailed(w http.ResponseWriter, r *http.Request, key planningdomain.OccurrenceKey, err error, posted *overridePost) {
	if errors.Is(err, planningdomain.ErrNotFound) {
		http.Error(w, "occurrence or override not found", http.StatusNotFound)
		return
	}
	status, message := overrideErrorResponse(err)
	s.renderOverride(w, r, status, message, key, posted)
}

func (s *server) saveOverride(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, overridePostFields...) {
		return
	}
	key, ok := occurrenceKeyFromForm(w, r)
	if !ok {
		return
	}
	post, single := readOverridePost(r)
	revision, okRevision := revisionAtLeast(post.Revision, 0)
	shown, okShown := parseShownSnapshot(post.Snapshot)
	values, okValues := post.Form.values()
	if !single || !okRevision || !okShown || !okValues {
		s.renderOverride(w, r, http.StatusBadRequest, "入力内容を確認してください。", key, &post)
		return
	}
	if _, err := s.planning.SaveOverride(r.Context(), key, revision, shown, values); err != nil {
		s.overrideFailed(w, r, key, err, &post)
		return
	}
	http.Redirect(w, r, overrideURL("/calendar/override", key), http.StatusSeeOther)
}

func (s *server) resetOverride(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, "source", "calendar", "occurrence", "revision", "confirm") {
		return
	}
	key, ok := occurrenceKeyFromForm(w, r)
	if !ok {
		return
	}
	revisionText, okRevisionField := planningSingleField(r, "revision", true)
	confirmation, okConfirm := planningSingleField(r, "confirm", true)
	revision, okRevision := revisionAtLeast(revisionText, 1)
	if !okRevisionField || !okConfirm || !okRevision || confirmation != "yes" {
		s.renderOverride(w, r, http.StatusBadRequest, "継承に戻す確認が必要です。", key, nil)
		return
	}
	if err := s.planning.DeleteOverride(r.Context(), key, revision); err != nil {
		s.overrideFailed(w, r, key, err, nil)
		return
	}
	http.Redirect(w, r, overrideURL("/calendar/override", key), http.StatusSeeOther)
}

// renderOverrideHistory shows the versions of one occurrence's override. A
// version that cannot be read fails the whole page; nothing is dropped.
func (s *server) renderOverrideHistory(w http.ResponseWriter, r *http.Request, status int, message string, key planningdomain.OccurrenceKey) {
	history, err := s.planning.GetOverrideHistory(r.Context(), key)
	var location *time.Location
	if err == nil {
		location, err = time.LoadLocation(history.DisplayTimezone)
	}
	if errors.Is(err, planningdomain.ErrNotFound) {
		http.Error(w, "occurrence not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "override history unavailable", http.StatusServiceUnavailable)
		return
	}
	page := overrideHistoryPage{
		CSRFField: csrf.TemplateField(r), Message: message, Key: keyFieldsOf(key), EditURL: overrideURL("/calendar/override", key),
		Summary: occurrenceSummary(history.Occurrence), Timing: describeOccurrence(history.Occurrence, location),
		Location: locationText(history.Occurrence.Location), Savable: history.Savable,
	}
	var current planningdomain.OverrideValues
	if history.Override != nil {
		page.CurrentRevision, current = history.Override.Revision, history.Override.Values
	}
	if history.Savable {
		encoded, err := json.Marshal(history.Snapshot)
		if err != nil {
			http.Error(w, "override history unavailable", http.StatusServiceUnavailable)
			return
		}
		page.Snapshot = string(encoded)
	}
	currentRows := overrideValueRows(current)
	for _, version := range history.Versions {
		isCurrent := history.Override != nil && version.Revision == history.Override.Revision
		view := overrideVersionView{
			Revision: version.Revision, Current: isCurrent, Restorable: history.Savable && !isCurrent,
			ChangedAt: version.ChangedAt.In(location).Format(offsetLayout), Confirmed: describeSnapshot(version.Confirmed, location),
		}
		for index, row := range overrideValueRows(version.Values) {
			view.Rows = append(view.Rows, diffRow{Label: row.Label, Current: currentRows[index].Text, Version: row.Text, Changed: row.Text != currentRows[index].Text})
		}
		page.Versions = append(page.Versions, view)
	}
	s.writeOverridePage(w, status, "history", page)
}

func (s *server) overrideHistory(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	key, ok := occurrenceKeyFromQuery(w, r)
	if !ok {
		return
	}
	s.renderOverrideHistory(w, r, http.StatusOK, "", key)
}

func (s *server) restoreOverride(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, "source", "calendar", "occurrence", "expected_revision", "target_revision", "snapshot", "confirm") {
		return
	}
	key, ok := occurrenceKeyFromForm(w, r)
	if !ok {
		return
	}
	expectedText, okExpectedField := planningSingleField(r, "expected_revision", true)
	targetText, okTargetField := planningSingleField(r, "target_revision", true)
	snapshotText, okSnapshotField := planningSingleField(r, "snapshot", true)
	confirmation, okConfirm := planningSingleField(r, "confirm", true)
	expected, okExpected := revisionAtLeast(expectedText, 1)
	target, okTarget := revisionAtLeast(targetText, 1)
	shown, okShown := parseShownSnapshot(snapshotText)
	if !okExpectedField || !okTargetField || !okSnapshotField || !okConfirm || !okExpected || !okTarget || !okShown || confirmation != "yes" {
		s.renderOverrideHistory(w, r, http.StatusBadRequest, "以前の版へ戻す確認が必要です。", key)
		return
	}
	if _, err := s.planning.RestoreOverride(r.Context(), key, expected, target, shown); err != nil {
		if errors.Is(err, planningdomain.ErrNotFound) {
			http.Error(w, "occurrence, override or version not found", http.StatusNotFound)
			return
		}
		status, message := overrideErrorResponse(err)
		s.renderOverrideHistory(w, r, status, message, key)
		return
	}
	http.Redirect(w, r, overrideURL("/calendar/override", key), http.StatusSeeOther)
}

func (s *server) acknowledgeChange(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, "source", "calendar", "occurrence", "notice_revision", "return") {
		return
	}
	key, ok := occurrenceKeyFromForm(w, r)
	if !ok {
		return
	}
	revisionText, single := planningSingleField(r, "notice_revision", true)
	revision, valid := revisionAtLeast(revisionText, 1)
	// The Calendar screen asks to come back to itself; any other value is refused rather than followed.
	back, okBack := planningSingleField(r, "return", false)
	if !single || !valid || !okBack || back != "" && back != "calendar" {
		http.Error(w, "invalid notice revision", http.StatusBadRequest)
		return
	}
	switch err := s.planning.AcknowledgeChange(r.Context(), key, revision); {
	case err == nil && back == "calendar":
		http.Redirect(w, r, "/calendar", http.StatusSeeOther)
	case err == nil:
		http.Redirect(w, r, overrideURL("/calendar/override", key), http.StatusSeeOther)
	case errors.Is(err, planningdomain.ErrNotFound):
		http.Error(w, "change notice not found", http.StatusNotFound)
	case errors.Is(err, planningdomain.ErrConflict):
		s.renderOverride(w, r, http.StatusConflict, "この予定にはその後の変更があり、通知は閉じていません。新しい内容を確認してから閉じてください。", key, nil)
	case errors.Is(err, planningdomain.ErrInvalid):
		http.Error(w, "invalid notice revision", http.StatusBadRequest)
	default:
		http.Error(w, "change notice unavailable", http.StatusServiceUnavailable)
	}
}
