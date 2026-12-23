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
	Shell               pageShell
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
	Alert               uiAlertData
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
		Shell: s.uiShell("本人設定・登録経路", "planning", true),
		Alert: uiResponseAlert(status, message), CSRFField: csrf.TemplateField(r), SubmittedForm: formKind,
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
