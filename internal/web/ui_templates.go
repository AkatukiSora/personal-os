package web

import (
	"embed"
	"html/template"
	"net/http"
)

//go:embed templates/*.gohtml vendor/bulma-1.0.4/* assets/*.css
var uiFiles embed.FS

var (
	pageTemplate              = uiTemplate("capture", []string{"capture"}, "capture.gohtml")
	calendarPageTemplate      = uiTemplate("calendar", []string{"calendar"}, "occurrence_key.gohtml", "calendar.gohtml")
	calendarSelectionTemplate = uiTemplate("selection", []string{"calendar_selection"}, "calendar_selection.gohtml")
	planningSettingsTemplate  = uiTemplate("planning", []string{"planning_settings"}, "planning_settings.gohtml")
	routeHistoryTemplate      = uiTemplate("route-history", []string{"route_history"}, "route_history.gohtml")
	overrideTemplates         = uiTemplate("edit", []string{"override", "override_history"}, "occurrence_key.gohtml", "override.gohtml", "override_history.gohtml")
	sourcePageTemplate        = uiTemplate("sources", []string{"sources"}, "sources.gohtml")
	sourceDeleteTemplate      = uiTemplate("source-delete", []string{"source_delete"}, "source_delete.gohtml")
	notificationsTemplate     = uiTemplate("notifications", []string{"notifications"}, "notifications.gohtml")
)

type pageShell struct {
	Title                  string
	ActiveNav              string
	Authenticated          bool
	SourcesAvailable       bool
	CalendarAvailable      bool
	PlanningAvailable      bool
	NotificationsAvailable bool
}

type uiStatusKind uint8

const (
	uiStatusNeutral uiStatusKind = iota
	uiStatusConfirmed
	uiStatusTentative
	uiStatusUnknown
	uiStatusChanged
	uiStatusExcluded
)

type uiStatusData struct {
	Kind uiStatusKind
	Text string
}

type uiAlertKind uint8

const (
	uiAlertInfo uiAlertKind = iota
	uiAlertSuccess
	uiAlertWarning
	uiAlertError
)

type uiAlertData struct {
	Kind uiAlertKind
	Text string
}

type uiSectionData struct {
	Title string
}

type uiActionKind uint8

const (
	uiActionSubmit uiActionKind = iota
	uiActionLink
)

type uiActionData struct {
	Kind     uiActionKind
	Label    string
	Href     string
	Name     string
	Value    string
	Primary  bool
	Disabled bool
}

type uiNavPosition uint8

const (
	uiNavTop uiNavPosition = iota
	uiNavEnd
)

type uiNavData struct {
	Shell    pageShell
	Position uiNavPosition
}

func uiStatus(kind uiStatusKind, text string) uiStatusData {
	if kind > uiStatusExcluded {
		kind = uiStatusNeutral
	}
	return uiStatusData{Kind: kind, Text: text}
}

func uiAlert(kind uiAlertKind, text string) uiAlertData {
	if kind > uiAlertError {
		kind = uiAlertInfo
	}
	return uiAlertData{Kind: kind, Text: text}
}

func uiInfoAlert(text string) uiAlertData {
	return uiAlert(uiAlertInfo, text)
}

func uiWarningAlert(text string) uiAlertData {
	return uiAlert(uiAlertWarning, text)
}

func uiResponseAlert(status int, text string) uiAlertData {
	kind := uiAlertInfo
	switch {
	case status >= http.StatusInternalServerError:
		kind = uiAlertError
	case status >= http.StatusBadRequest:
		kind = uiAlertWarning
	}
	return uiAlert(kind, text)
}

func uiNeutralStatus(text string) uiStatusData {
	return uiStatus(uiStatusNeutral, text)
}

func uiSection(title string) uiSectionData {
	return uiSectionData{Title: title}
}

func uiAction(label string, primary bool) uiActionData {
	return uiActionData{Kind: uiActionSubmit, Label: label, Primary: primary}
}

func uiLinkAction(label, href string, primary bool) uiActionData {
	return uiActionData{Kind: uiActionLink, Label: label, Href: href, Primary: primary}
}

func uiNav(shell pageShell, position uiNavPosition) uiNavData {
	if position > uiNavEnd {
		position = uiNavTop
	}
	return uiNavData{Shell: shell, Position: position}
}

func uiStatusClass(kind uiStatusKind) string {
	switch kind {
	case uiStatusConfirmed:
		return "confirmed"
	case uiStatusTentative:
		return "tentative"
	case uiStatusUnknown:
		return "unknown"
	case uiStatusChanged:
		return "changed"
	case uiStatusExcluded:
		return "excluded"
	default:
		return "neutral"
	}
}

func uiAlertClass(kind uiAlertKind) string {
	switch kind {
	case uiAlertSuccess:
		return "success"
	case uiAlertWarning:
		return "warning"
	case uiAlertError:
		return "error"
	default:
		return "info"
	}
}

func uiAlertRole(kind uiAlertKind) string {
	if kind == uiAlertWarning || kind == uiAlertError {
		return "alert"
	}
	return "status"
}

func uiActionClass(action uiActionData) string {
	if action.Primary {
		return "primary"
	}
	return "secondary"
}

func uiStatusHasMarker(kind uiStatusKind) bool {
	return kind == uiStatusUnknown
}

func uiNavClass(position uiNavPosition) string {
	if position == uiNavEnd {
		return "end"
	}
	return "top"
}

func uiNavID(position uiNavPosition) string {
	if position == uiNavEnd {
		return "navigation-end"
	}
	return "navigation-top"
}

func uiNavLabel(position uiNavPosition) string {
	if position == uiNavEnd {
		return "メイン（末尾）"
	}
	return "メイン（上部）"
}

func uiTemplate(root string, cssNames []string, screenFiles ...string) *template.Template {
	files := []string{"templates/layout.gohtml", "templates/styles.gohtml"}
	for _, file := range screenFiles {
		files = append(files, "templates/"+file)
	}
	return template.Must(template.New(root).Funcs(template.FuncMap{
		"stylesheetURLs": func() []string {
			return uiAssetURLs(append([]string{"bulma-1.0.4", "ui"}, cssNames...)...)
		},
		"uiAction":          uiAction,
		"uiLinkAction":      uiLinkAction,
		"uiStatus":          uiStatus,
		"uiNeutralStatus":   uiNeutralStatus,
		"uiStatusClass":     uiStatusClass,
		"uiStatusHasMarker": uiStatusHasMarker,
		"uiAlert":           uiAlert,
		"uiInfoAlert":       uiInfoAlert,
		"uiWarningAlert":    uiWarningAlert,
		"uiAlertClass":      uiAlertClass,
		"uiAlertRole":       uiAlertRole,
		"uiSection":         uiSection,
		"uiNav":             uiNav,
		"uiNavTop":          func() uiNavPosition { return uiNavTop },
		"uiNavEnd":          func() uiNavPosition { return uiNavEnd },
		"uiNavClass":        uiNavClass,
		"uiNavID":           uiNavID,
		"uiNavLabel":        uiNavLabel,
		"uiActionClass":     uiActionClass,
	}).ParseFS(uiFiles, files...))
}

func (s *server) uiShell(title, active string, authenticated bool) pageShell {
	return pageShell{
		Title: title, ActiveNav: active, Authenticated: authenticated,
		SourcesAvailable: s.sources != nil, CalendarAvailable: s.calendarScreens != nil,
		PlanningAvailable: s.planning != nil, NotificationsAvailable: s.notifications != nil,
	}
}
