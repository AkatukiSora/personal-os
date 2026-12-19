package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

type planningSettingsPageData struct {
	Preferences         planningPreferenceRow
	PreferencesReadable bool
	Timezone            string
	TimezoneRevision    int64
	TimezoneReadable    bool
	Routes              []planningRouteRow
	RoutesReadable      bool
	SubmittedForm       string
	SubmittedRoute      *planningRouteRow
	Next                string
	CreateOrigin        string
	CreateDestination   string
	CreateTransport     string
	CreateTravel        string
	Message             string
	OriginHasEdgeSpace  bool
	CSRFField           template.HTML
}

type planningPreferenceRow struct {
	Revision    int64
	Preparation string
	Margin      string
	Travel      string
	Transport   string
	Origin      string
}

type planningRouteRow struct {
	ID, Origin, Destination, Transport, Travel string
	Revision                                   int64
}

const planningCSRFFormField = "gorilla.csrf.Token"

var planningSettingsTemplate = template.Must(template.New("planning-settings").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>本人設定・登録経路</title></head><body><main>
<h1>本人設定・登録経路</h1>{{if .Message}}<p role="alert">{{.Message}}</p>{{end}}
<section><h2>予定から逆算する時間</h2>
{{if not .PreferencesReadable}}<p role="alert">本人設定を読み込めませんでした。</p>{{end}}
{{if or .PreferencesReadable (eq .SubmittedForm "preferences")}}{{if not .PreferencesReadable}}<p>以下は今回の入力です。保存済みの値は確認できません。</p>{{end}}
<form action="/settings/planning/preferences" method="post">{{.CSRFField}}<input type="hidden" name="revision" value="{{.Preferences.Revision}}">
<label>準備時間（分）<input name="preparation" value="{{.Preferences.Preparation}}" inputmode="numeric"></label>
<label>余裕時間（分）<input name="margin" value="{{.Preferences.Margin}}" inputmode="numeric"></label>
<label>移動時間（分）<input name="travel" value="{{.Preferences.Travel}}" inputmode="numeric"></label>
<label>移動手段<select name="transport"><option value="">未設定</option><option value="walk" {{if eq .Preferences.Transport "walk"}}selected{{end}}>walk</option><option value="bicycle" {{if eq .Preferences.Transport "bicycle"}}selected{{end}}>bicycle</option><option value="transit" {{if eq .Preferences.Transport "transit"}}selected{{end}}>transit</option><option value="car" {{if eq .Preferences.Transport "car"}}selected{{end}}>car</option><option value="other" {{if eq .Preferences.Transport "other"}}selected{{end}}>other</option></select></label>
<label>普段の出発地 alias<input name="origin" value="{{.Preferences.Origin}}"></label>
<p>普段の出発地は「仮定」です。予定ごとの指定が常に優先され、現在地や直前の予定から推定はしません。空欄にすると、予定ごとに指定しない限り出発地は不明として扱います。alias は登録経路の出発地と完全に同じ文字列で照合します。</p>
{{if .OriginHasEdgeSpace}}<p role="alert">普段の出発地の前後に空白があります。空白も含めて、そのまま保存・照合します。</p>{{end}}
<button type="submit">時間設定を保存</button></form>{{end}}</section>
<section><h2>表示 timezone</h2><p>Google Calendar 未接続でも設定できます。</p>
{{if not .TimezoneReadable}}<p role="alert">表示 timezone を読み込めませんでした。</p>{{end}}
{{if or .TimezoneReadable (eq .SubmittedForm "timezone")}}{{if not .TimezoneReadable}}<p>以下は今回の入力です。保存済みの値は確認できません。</p>{{end}}
<form action="/settings/planning/timezone" method="post">{{.CSRFField}}<input type="hidden" name="revision" value="{{.TimezoneRevision}}">
<label>IANA timezone<input name="timezone" value="{{.Timezone}}" required></label><button type="submit">timezone を保存</button></form>{{end}}</section>
<section><h2>登録経路</h2>
{{if .RoutesReadable}}{{if .Routes}}<ul>{{range .Routes}}<li class="planning-route"><h3>{{.Origin}} → {{.Destination}}</h3>
<form action="/settings/planning/routes/{{.ID}}" method="post">{{$.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}">
<label>出発地 alias<input name="origin" value="{{.Origin}}" required></label><label>目的地 alias<input name="destination" value="{{.Destination}}" required></label>
<label>移動手段<select name="transport"><option value="walk" {{if eq .Transport "walk"}}selected{{end}}>walk</option><option value="bicycle" {{if eq .Transport "bicycle"}}selected{{end}}>bicycle</option><option value="transit" {{if eq .Transport "transit"}}selected{{end}}>transit</option><option value="car" {{if eq .Transport "car"}}selected{{end}}>car</option><option value="other" {{if eq .Transport "other"}}selected{{end}}>other</option></select></label>
<label>移動時間（分）<input name="travel" inputmode="numeric" value="{{.Travel}}" required></label><button type="submit">更新</button></form>
<form action="/settings/planning/routes/{{.ID}}/delete" method="post">{{$.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><label><input type="checkbox" name="confirm" value="yes" required>この経路を削除する（この経路の履歴もすべて削除され、戻せなくなります）</label><button type="submit">削除</button></form>
<p><a href="/settings/planning/routes/{{.ID}}">履歴・以前の版へ戻す</a></p>
</li>{{end}}</ul>{{else}}<p>登録経路はありません。</p>{{end}}
{{if .Next}}<p><a href="/settings/planning?after={{.Next}}">次の20件</a></p>{{end}}
{{else}}<p role="alert">登録経路を読み込めませんでした。</p>{{end}}
{{if or .RoutesReadable (eq .SubmittedForm "route-create")}}{{if not .RoutesReadable}}<p>以下は今回の入力です。保存済みの経路は確認できません。</p>{{end}}
<h3>経路を追加</h3><form action="/settings/planning/routes" method="post">{{.CSRFField}}
<label>出発地 alias<input name="origin" value="{{.CreateOrigin}}" required></label><label>目的地 alias<input name="destination" value="{{.CreateDestination}}" required></label>
<label>移動手段<select name="transport"><option value="walk" {{if eq .CreateTransport "walk"}}selected{{end}}>walk</option><option value="bicycle" {{if eq .CreateTransport "bicycle"}}selected{{end}}>bicycle</option><option value="transit" {{if eq .CreateTransport "transit"}}selected{{end}}>transit</option><option value="car" {{if eq .CreateTransport "car"}}selected{{end}}>car</option><option value="other" {{if eq .CreateTransport "other"}}selected{{end}}>other</option></select></label>
<label>移動時間（分）<input name="travel" inputmode="numeric" value="{{.CreateTravel}}" required></label><button type="submit">経路を追加</button></form>{{end}}
{{if .SubmittedRoute}}<h3>今回送信した経路の入力（保存状態は確認できません）</h3>
<form action="/settings/planning/routes/{{.SubmittedRoute.ID}}" method="post">{{.CSRFField}}<input type="hidden" name="revision" value="{{.SubmittedRoute.Revision}}">
<label>出発地 alias<input name="origin" value="{{.SubmittedRoute.Origin}}" required></label><label>目的地 alias<input name="destination" value="{{.SubmittedRoute.Destination}}" required></label>
<label>移動手段<select name="transport"><option value="walk" {{if eq .SubmittedRoute.Transport "walk"}}selected{{end}}>walk</option><option value="bicycle" {{if eq .SubmittedRoute.Transport "bicycle"}}selected{{end}}>bicycle</option><option value="transit" {{if eq .SubmittedRoute.Transport "transit"}}selected{{end}}>transit</option><option value="car" {{if eq .SubmittedRoute.Transport "car"}}selected{{end}}>car</option><option value="other" {{if eq .SubmittedRoute.Transport "other"}}selected{{end}}>other</option></select></label>
<label>移動時間（分）<input name="travel" inputmode="numeric" value="{{.SubmittedRoute.Travel}}" required></label><button type="submit">更新</button></form>{{end}}</section>
<p><a href="/calendar">次の予定</a> / <a href="/captures">思考の退避へ戻る</a></p>
</main></body></html>`))

func (s *server) planningSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	after, ok := planningRouteCursor(w, r)
	if !ok {
		return
	}
	s.renderPlanningSettings(w, r, http.StatusOK, "", after, nil, "", "")
}

func planningRouteCursor(w http.ResponseWriter, r *http.Request) (*uuid.UUID, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) > 1 {
		http.Error(w, "invalid route cursor", http.StatusBadRequest)
		return nil, false
	}
	values, exists := query["after"]
	if !exists {
		if len(query) != 0 {
			http.Error(w, "invalid route cursor", http.StatusBadRequest)
			return nil, false
		}
		return nil, true
	}
	if len(values) != 1 {
		http.Error(w, "invalid route cursor", http.StatusBadRequest)
		return nil, false
	}
	id, err := uuid.Parse(values[0])
	if err != nil || id == uuid.Nil || id.String() != values[0] {
		http.Error(w, "invalid route cursor", http.StatusBadRequest)
		return nil, false
	}
	return &id, true
}

func (s *server) renderPlanningSettings(w http.ResponseWriter, r *http.Request, status int, message string, after *uuid.UUID, posted url.Values, formKind, targetID string) {
	data := planningSettingsPageData{
		Message: message, CSRFField: csrf.TemplateField(r), SubmittedForm: formKind,
	}
	if s.planning == nil || s.calendarScreens == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	preferences, err := s.planning.GetPreferences(r.Context())
	if err != nil {
		status = http.StatusServiceUnavailable
	} else {
		data.PreferencesReadable = true
		data.Preferences = planningPreferenceRow{
			Revision: preferences.Revision, Preparation: optionalMinutesText(preferences.PreparationMinutes),
			Margin: optionalMinutesText(preferences.MarginMinutes), Travel: optionalMinutesText(preferences.TravelMinutes),
		}
		if preferences.Transport != nil {
			data.Preferences.Transport = string(*preferences.Transport)
		}
		if preferences.OriginAlias != nil {
			data.Preferences.Origin = *preferences.OriginAlias
		}
	}
	calendarPreferences, err := s.calendarScreens.Preferences(r.Context())
	if err != nil {
		status = http.StatusServiceUnavailable
	} else {
		data.TimezoneReadable = true
		data.Timezone, data.TimezoneRevision = calendarPreferences.DisplayTimezone, calendarPreferences.Revision
	}
	routes, hasMore, err := s.planning.ListRoutes(r.Context(), after, 20)
	if err != nil {
		status = http.StatusServiceUnavailable
	} else {
		data.RoutesReadable = true
		data.CreateTransport = string(planningdomain.TransportWalk)
		data.Routes = make([]planningRouteRow, 0, len(routes))
		for _, route := range routes {
			data.Routes = append(data.Routes, planningRouteRow{
				ID: route.ID.String(), Revision: route.Revision, Origin: route.Values.OriginAlias,
				Destination: route.Values.DestinationAlias, Transport: string(route.Values.Transport),
				Travel: strconv.FormatInt(int64(route.Values.TravelMinutes), 10),
			})
		}
		if hasMore && len(routes) > 0 {
			data.Next = routes[len(routes)-1].ID.String()
		}
	}
	if posted != nil {
		switch formKind {
		case "preferences":
			data.Preferences.Preparation = firstFormValue(posted, "preparation")
			data.Preferences.Margin = firstFormValue(posted, "margin")
			data.Preferences.Travel = firstFormValue(posted, "travel")
			data.Preferences.Transport = firstFormValue(posted, "transport")
			data.Preferences.Origin = firstFormValue(posted, "origin")
			if revision, err := canonicalRevision(firstFormValue(posted, "revision")); err == nil {
				data.Preferences.Revision = revision
			}
		case "timezone":
			data.Timezone = firstFormValue(posted, "timezone")
			if revision, err := canonicalRevision(firstFormValue(posted, "revision")); err == nil {
				data.TimezoneRevision = revision
			}
		case "route-create":
			data.CreateOrigin = firstFormValue(posted, "origin")
			data.CreateDestination = firstFormValue(posted, "destination")
			data.CreateTransport = firstFormValue(posted, "transport")
			data.CreateTravel = firstFormValue(posted, "travel")
		case "route-update":
			revision, _ := strconv.ParseInt(firstFormValue(posted, "revision"), 10, 64)
			matched := false
			for i := range data.Routes {
				if data.Routes[i].ID == targetID {
					data.Routes[i].Origin = firstFormValue(posted, "origin")
					data.Routes[i].Destination = firstFormValue(posted, "destination")
					data.Routes[i].Transport = firstFormValue(posted, "transport")
					data.Routes[i].Travel = firstFormValue(posted, "travel")
					if revision > 0 {
						data.Routes[i].Revision = revision
					}
					matched = true
					break
				}
			}
			if !matched {
				data.SubmittedRoute = &planningRouteRow{
					ID: targetID, Revision: revision, Origin: firstFormValue(posted, "origin"),
					Destination: firstFormValue(posted, "destination"), Transport: firstFormValue(posted, "transport"),
					Travel: firstFormValue(posted, "travel"),
				}
			}
		}
	}
	data.OriginHasEdgeSpace = strings.TrimSpace(data.Preferences.Origin) != data.Preferences.Origin
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = planningSettingsTemplate.Execute(w, data)
}

func firstFormValue(values url.Values, key string) string {
	entries := values[key]
	if len(entries) == 0 {
		return ""
	}
	return entries[0]
}

func optionalMinutesText(value *planningdomain.Minutes) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(int64(*value), 10)
}

func canonicalRevision(value string) (int64, error) {
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil || revision < 1 || strconv.FormatInt(revision, 10) != value {
		return 0, planningdomain.ErrInvalid
	}
	return revision, nil
}

func planningFormFields(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	if !parseSourceForm(w, r) {
		return false
	}
	valid := make(map[string]struct{}, len(allowed)+1)
	valid[planningCSRFFormField] = struct{}{}
	for _, key := range allowed {
		valid[key] = struct{}{}
	}
	for key := range r.PostForm {
		if _, exists := valid[key]; !exists {
			http.Error(w, "invalid planning input", http.StatusBadRequest)
			return false
		}
	}
	return true
}

func planningSingleField(r *http.Request, key string, required bool) (string, bool) {
	values, exists := r.PostForm[key]
	if !exists && !required {
		return "", true
	}
	returnValue := ""
	if len(values) == 1 {
		returnValue = values[0]
	}
	return returnValue, len(values) == 1
}

func parsePlanningMinutes(value string) (*planningdomain.Minutes, bool) {
	if value == "" {
		return nil, true
	}
	minutes, err := strconv.ParseInt(value, 10, 32)
	if err != nil || strconv.FormatInt(minutes, 10) != value {
		return nil, false
	}
	parsed, err := planningdomain.NewMinutes(minutes)
	if err != nil {
		return nil, false
	}
	return &parsed, true
}

func parsePlanningTransport(value string, optional bool) (*planningdomain.Transport, bool) {
	if value == "" && optional {
		return nil, true
	}
	transport := planningdomain.Transport(value)
	values, err := planningdomain.NewPreferenceValues(planningdomain.PreferenceValues{Transport: &transport})
	if err != nil {
		return nil, false
	}
	return values.Transport, true
}

func (s *server) savePlanningPreferences(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil || !planningFormFields(w, r, "revision", "preparation", "margin", "travel", "transport", "origin") {
		if s.planning == nil {
			http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	revisionText, okRevision := planningSingleField(r, "revision", true)
	preparationText, okPreparation := planningSingleField(r, "preparation", true)
	marginText, okMargin := planningSingleField(r, "margin", true)
	travelText, okTravel := planningSingleField(r, "travel", true)
	transportText, okTransport := planningSingleField(r, "transport", true)
	// The save replaces every preference, so a form without the origin field must not pass as "no origin".
	originText, okOrigin := planningSingleField(r, "origin", true)
	revision, revisionErr := canonicalRevision(revisionText)
	preparation, validPreparation := parsePlanningMinutes(preparationText)
	margin, validMargin := parsePlanningMinutes(marginText)
	travel, validTravel := parsePlanningMinutes(travelText)
	transport, validTransport := parsePlanningTransport(transportText, true)
	var origin *string
	if originText != "" {
		origin = &originText
	}
	if !okRevision || !okPreparation || !okMargin || !okTravel || !okTransport || !okOrigin || revisionErr != nil ||
		!validPreparation || !validMargin || !validTravel || !validTransport {
		s.renderPlanningSettings(w, r, http.StatusBadRequest, "時間設定を確認してください。", nil, r.PostForm, "preferences", "")
		return
	}
	_, err := s.planning.SavePreferences(r.Context(), revision, planningdomain.PreferenceValues{
		PreparationMinutes: preparation, MarginMinutes: margin, TravelMinutes: travel, Transport: transport, OriginAlias: origin,
	})
	if err != nil {
		status, message := planningErrorResponse(err)
		s.renderPlanningSettings(w, r, status, message, nil, r.PostForm, "preferences", "")
		return
	}
	http.Redirect(w, r, "/settings/planning", http.StatusSeeOther)
}

func (s *server) savePlanningTimezone(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil || s.calendarScreens == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, "revision", "timezone") {
		return
	}
	revisionText, revisionOK := planningSingleField(r, "revision", true)
	timezone, timezoneOK := planningSingleField(r, "timezone", true)
	revision, err := canonicalRevision(revisionText)
	if !revisionOK || !timezoneOK || err != nil || strings.TrimSpace(timezone) != timezone {
		s.renderPlanningSettings(w, r, http.StatusBadRequest, "表示 timezone を確認してください。", nil, r.PostForm, "timezone", "")
		return
	}
	if err := s.calendarScreens.UpdateDisplayTimezone(r.Context(), revision, timezone); err != nil {
		status, message := http.StatusServiceUnavailable, "表示 timezone を保存できませんでした。入力内容は保持されています。"
		switch {
		case errors.Is(err, sourcedomain.ErrConflict):
			status, message = http.StatusConflict, "設定が更新されています。再読み込みしてから保存してください。"
		case errors.Is(err, calendardomain.ErrCorruptCalendar):
			status, message = http.StatusBadRequest, "有効な IANA timezone を入力してください。"
		}
		s.renderPlanningSettings(w, r, status, message, nil, r.PostForm, "timezone", "")
		return
	}
	http.Redirect(w, r, "/settings/planning", http.StatusSeeOther)
}

func (s *server) createPlanningRoute(w http.ResponseWriter, r *http.Request) {
	s.savePlanningRoute(w, r, false)
}

func (s *server) updatePlanningRoute(w http.ResponseWriter, r *http.Request) {
	s.savePlanningRoute(w, r, true)
}

func (s *server) savePlanningRoute(w http.ResponseWriter, r *http.Request, update bool) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	fields := []string{"origin", "destination", "transport", "travel"}
	if update {
		fields = append(fields, "revision")
	}
	if !planningFormFields(w, r, fields...) {
		return
	}
	origin, originOK := planningSingleField(r, "origin", true)
	destination, destinationOK := planningSingleField(r, "destination", true)
	transportText, transportOK := planningSingleField(r, "transport", true)
	travelText, travelOK := planningSingleField(r, "travel", true)
	transport, validTransport := parsePlanningTransport(transportText, false)
	travel, validTravel := parsePlanningMinutes(travelText)
	if !originOK || !destinationOK || !transportOK || !travelOK || !validTransport || !validTravel || travel == nil {
		s.renderPlanningSettings(w, r, http.StatusBadRequest, "経路の内容を確認してください。", nil, r.PostForm, routeFormKind(update), planningRouteID(r, update))
		return
	}
	values := planningdomain.RouteValues{
		OriginAlias: origin, DestinationAlias: destination, Transport: *transport, TravelMinutes: *travel,
	}
	var err error
	if update {
		id, ok := planningRouteIDValue(w, r)
		if !ok {
			return
		}
		revisionText, revisionOK := planningSingleField(r, "revision", true)
		revision, revisionErr := canonicalRevision(revisionText)
		if !revisionOK || revisionErr != nil {
			s.renderPlanningSettings(w, r, http.StatusBadRequest, "経路の版を確認してください。", nil, r.PostForm, "route-update", id.String())
			return
		}
		_, err = s.planning.UpdateRoute(r.Context(), id, revision, values)
	} else {
		_, err = s.planning.CreateRoute(r.Context(), values)
	}
	if err != nil {
		status, message := planningErrorResponse(err)
		s.renderPlanningSettings(w, r, status, message, nil, r.PostForm, routeFormKind(update), planningRouteID(r, update))
		return
	}
	http.Redirect(w, r, "/settings/planning", http.StatusSeeOther)
}

func routeFormKind(update bool) string {
	if update {
		return "route-update"
	}
	return "route-create"
}

func planningRouteID(r *http.Request, update bool) string {
	if !update {
		return ""
	}
	return r.PathValue("id")
}

func planningRouteIDValue(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	raw := r.PathValue("id")
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil || id.String() != raw {
		http.Error(w, "invalid route id", http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

func (s *server) deletePlanningRoute(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, "revision", "confirm") {
		return
	}
	id, ok := planningRouteIDValue(w, r)
	if !ok {
		return
	}
	revisionText, revisionOK := planningSingleField(r, "revision", true)
	confirmation, confirmOK := planningSingleField(r, "confirm", true)
	revision, revisionErr := canonicalRevision(revisionText)
	if !revisionOK || !confirmOK || revisionErr != nil || confirmation != "yes" {
		s.renderPlanningSettings(w, r, http.StatusBadRequest, "削除の確認が必要です。", nil, nil, "", "")
		return
	}
	if err := s.planning.DeleteRoute(r.Context(), id, revision); err != nil {
		status, message := planningErrorResponse(err)
		s.renderPlanningSettings(w, r, status, message, nil, nil, "", "")
		return
	}
	http.Redirect(w, r, "/settings/planning", http.StatusSeeOther)
}

func planningErrorResponse(err error) (int, string) {
	switch {
	case errors.Is(err, planningdomain.ErrInvalid):
		return http.StatusBadRequest, "入力内容を確認してください。"
	case errors.Is(err, planningdomain.ErrConflict):
		return http.StatusConflict, "設定が更新されています。再読み込みしてから保存してください。"
	case errors.Is(err, planningdomain.ErrNotFound):
		return http.StatusNotFound, "指定した設定が見つかりません。"
	default:
		return http.StatusServiceUnavailable, "設定を保存できませんでした。入力内容は保持されています。"
	}
}

type routeVersionView struct {
	Revision            int64
	Current, Restorable bool
	ChangedAt           string
	Rows                []diffRow
}

type routeHistoryPage struct {
	CSRFField template.HTML
	Message   string
	ID        string
	Revision  int64
	Current   []valueRow
	Versions  []routeVersionView
}

var routeHistoryTemplate = template.Must(template.New("route-history").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>登録経路の履歴</title></head><body><main>
<h1>登録経路の履歴</h1>{{if .Message}}<p role="alert">{{.Message}}</p>{{end}}
<section><h2>現在の経路（版 {{.Revision}}）</h2><ul>{{range .Current}}<li>{{.Label}}: {{.Text}}</li>{{end}}</ul></section>
<p>戻せるのは、この経路の以前の版です。直近 10 版（現在の版を含む）が残り、戻した結果は現在の版の次の新しい版として保存されます。履歴は消えません。経路を戻すと、この経路を使うすべての予定の計算に影響します。予定別に移動時間を指定した予定では、経路より予定別の値が優先されます。</p>
<ol>{{range .Versions}}<li class="route-version"><h2>版 {{.Revision}}{{if .Current}}（現在）{{end}}</h2><p>保存: {{.ChangedAt}}</p>
<table><tr><th></th><th>現在</th><th>この版</th></tr>{{range .Rows}}<tr><th>{{.Label}}</th><td>{{.Current}}</td><td>{{.Version}}{{if .Changed}}（現在と異なる）{{end}}</td></tr>{{end}}</table>
{{if .Restorable}}<form action="/settings/planning/routes/{{$.ID}}/restore" method="post">{{$.CSRFField}}<input type="hidden" name="expected_revision" value="{{$.Revision}}"><input type="hidden" name="target_revision" value="{{.Revision}}"><label><input type="checkbox" name="confirm" value="yes" required>この版の値を現在の経路に適用する</label><button type="submit">この版へ戻す</button></form>{{end}}</li>{{end}}</ol>
<section><h2>経路の削除</h2><p>削除すると、この経路の履歴もすべて削除され、戻せなくなります。</p>
<form action="/settings/planning/routes/{{.ID}}/delete" method="post">{{.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><label><input type="checkbox" name="confirm" value="yes" required>この経路とその履歴を削除する</label><button type="submit">削除</button></form></section>
<p><a href="/settings/planning">本人設定・登録経路へ戻る</a></p>
</main></body></html>`))

func routeValueRows(values planningdomain.RouteValues) []valueRow {
	return []valueRow{
		{Label: "出発地", Text: values.OriginAlias}, {Label: "目的地", Text: values.DestinationAlias},
		{Label: "移動手段", Text: string(values.Transport)}, {Label: "移動時間", Text: strconv.Itoa(int(values.TravelMinutes)) + " 分"},
	}
}

// renderRouteHistory shows one route and its versions. A version that cannot
// be read fails the whole page; nothing is dropped.
func (s *server) renderRouteHistory(w http.ResponseWriter, r *http.Request, status int, message string, id uuid.UUID) {
	history, err := s.planning.GetRouteHistory(r.Context(), id)
	if errors.Is(err, planningdomain.ErrNotFound) {
		http.Error(w, "route not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "route history unavailable", http.StatusServiceUnavailable)
		return
	}
	page := routeHistoryPage{
		CSRFField: csrf.TemplateField(r), Message: message, ID: id.String(),
		Revision: history.Route.Revision, Current: routeValueRows(history.Route.Values),
	}
	for _, version := range history.Versions {
		isCurrent := version.Revision == history.Route.Revision
		view := routeVersionView{
			Revision: version.Revision, Current: isCurrent, Restorable: !isCurrent,
			ChangedAt: version.ChangedAt.Format("2006-01-02 15:04 -07:00"),
		}
		for index, row := range routeValueRows(version.Values) {
			view.Rows = append(view.Rows, diffRow{Label: row.Label, Current: page.Current[index].Text, Version: row.Text, Changed: row.Text != page.Current[index].Text})
		}
		page.Versions = append(page.Versions, view)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = routeHistoryTemplate.Execute(w, page)
}

func (s *server) planningRouteHistory(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	id, ok := planningRouteIDValue(w, r)
	if !ok {
		return
	}
	s.renderRouteHistory(w, r, http.StatusOK, "", id)
}

func (s *server) restorePlanningRoute(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.planning == nil {
		http.Error(w, "planning settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if !planningFormFields(w, r, "expected_revision", "target_revision", "confirm") {
		return
	}
	id, ok := planningRouteIDValue(w, r)
	if !ok {
		return
	}
	expectedText, okExpectedField := planningSingleField(r, "expected_revision", true)
	targetText, okTargetField := planningSingleField(r, "target_revision", true)
	confirmation, okConfirm := planningSingleField(r, "confirm", true)
	expected, okExpected := revisionAtLeast(expectedText, 1)
	target, okTarget := revisionAtLeast(targetText, 1)
	if !okExpectedField || !okTargetField || !okConfirm || !okExpected || !okTarget || confirmation != "yes" {
		s.renderRouteHistory(w, r, http.StatusBadRequest, "以前の版へ戻す確認が必要です。", id)
		return
	}
	if _, err := s.planning.RestoreRoute(r.Context(), id, expected, target); err != nil {
		if errors.Is(err, planningdomain.ErrNotFound) {
			http.Error(w, "route or version not found", http.StatusNotFound)
			return
		}
		status, message := planningErrorResponse(err)
		s.renderRouteHistory(w, r, status, message, id)
		return
	}
	http.Redirect(w, r, "/settings/planning/routes/"+id.String(), http.StatusSeeOther)
}
