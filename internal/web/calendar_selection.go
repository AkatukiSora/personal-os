package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

type calendarSelectionRow struct {
	ID, Name, AccessLabel, TimeZone string
	TimeZoneKnown                   bool
	AccessInsufficient              bool
	AccessStatus                    uiStatusData
	TimeZoneStatus                  uiStatusData
	SelectionStatus                 uiStatusData
	State                           uiStatusData
	Selected, Selectable            bool
}

type calendarSelectionPageData struct {
	Shell                              pageShell
	SourceID, SourceLabel, After, Next string
	ConnectionStatus, ImportStatus     uiStatusData
	Alert                              uiAlertData
	Revision                           int64
	Calendars                          []calendarSelectionRow
	CanSave                            bool
	CSRFField                          template.HTML
}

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
		Shell:    s.uiShell("対象 Calendar", "calendar", true),
		SourceID: uuid.UUID(source.ID).String(), SourceLabel: source.Label,
		ConnectionStatus: sourceConnectionStatus(source.Connection),
		ImportStatus:     uiStatus(uiStatusNeutral, "取込停止中"),
		Revision:         source.Revision,
		CSRFField:        csrf.TemplateField(r), CanSave: source.Connection == sourcedomain.ConnectionConnected,
	}
	if source.Enabled {
		data.ImportStatus = uiStatus(uiStatusConfirmed, "取込有効")
	}
	if !data.CanSave {
		data.Alert = uiAlert(uiAlertWarning, "接続済みになるまで選択内容は保存できません。")
	}
	if after != nil {
		data.After = url.QueryEscape(*after)
	}
	for _, calendar := range calendars {
		confirmed := calendardomain.ConfirmedInCatalog(calendar, source.CatalogSweepStartedAt, source.CatalogSweepEndedAt)
		accessLabel := "権限を確認できません"
		accessStatus := uiStatus(uiStatusUnknown, "権限を確認できません")
		switch calendar.AccessRole {
		case calendardomain.RoleOwner:
			accessLabel, accessStatus = "所有者", uiStatusData{}
		case calendardomain.RoleWriter:
			accessLabel, accessStatus = "編集可能", uiStatusData{}
		case calendardomain.RoleReader:
			accessLabel, accessStatus = "閲覧可能", uiStatusData{}
		case calendardomain.RoleFreeBusyReader:
			accessLabel, accessStatus = "予定の有無のみ", uiStatus(uiStatusUnknown, "権限不足")
		}
		row := calendarSelectionRow{
			ID: calendar.ID, Name: "名称不明", AccessLabel: accessLabel,
			State:              uiStatus(uiStatusConfirmed, "一覧で確認済み"),
			SelectionStatus:    uiNeutralStatus("未選択"),
			AccessInsufficient: calendar.AccessRole == calendardomain.RoleFreeBusyReader,
			AccessStatus:       accessStatus,
			TimeZoneStatus:     uiStatus(uiStatusUnknown, "不明"),
			Selected:           calendar.Selected,
			Selectable:         calendar.AccessRole != calendardomain.RoleFreeBusyReader && (calendar.Selected || confirmed),
		}
		if calendar.Selected {
			row.SelectionStatus = uiStatus(uiStatusConfirmed, "選択済み")
		}
		if calendar.Name != nil && *calendar.Name != "" {
			row.Name = *calendar.Name
		}
		if calendar.TimeZone != nil && *calendar.TimeZone != "" {
			row.TimeZone, row.TimeZoneKnown = *calendar.TimeZone, true
			row.TimeZoneStatus = uiStatusData{}
		}
		if !confirmed {
			row.State = uiStatus(uiStatusUnknown, "一覧での存在をまだ確認できていません")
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
	_ = calendarSelectionTemplate.ExecuteTemplate(w, "selection", data)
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
