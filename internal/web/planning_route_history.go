package web

import (
	"errors"
	"html/template"
	"net/http"
	"strconv"

	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

type routeVersionView struct {
	Revision            int64
	Current, Restorable bool
	ChangedAt           string
	Rows                []diffRow
}

type routeHistoryPage struct {
	Shell       pageShell
	CSRFField   template.HTML
	Alert       uiAlertData
	Unavailable bool
	ID          string
	Revision    int64
	Current     []valueRow
	Versions    []routeVersionView
}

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
		Shell: s.uiShell("登録経路の履歴", "planning", true), CSRFField: csrf.TemplateField(r),
		Alert: uiResponseAlert(status, message), ID: id.String(),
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
