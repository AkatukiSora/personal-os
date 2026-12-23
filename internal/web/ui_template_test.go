package web

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
)

// Contract: screen templates use the shared shell and hashed stylesheet references.
// Why: independent page sets must not drift from the shared document shell.
// Risk: a screen can lose shared navigation or stylesheet loading without this check.
func TestScreenTemplatesShareShellPartials(t *testing.T) {
	pages := []struct {
		name     string
		template string
		tmpl     *template.Template
		data     any
	}{
		{name: "capture", template: "capture", tmpl: pageTemplate, data: pageData{Shell: pageShell{Title: "fixture"}}},
		{name: "calendar", template: "calendar", tmpl: calendarPageTemplate, data: calendarPageData{Shell: pageShell{Title: "fixture"}}},
		{name: "selection", template: "selection", tmpl: calendarSelectionTemplate, data: calendarSelectionPageData{Shell: pageShell{Title: "fixture"}}},
		{name: "planning", template: "planning", tmpl: planningSettingsTemplate, data: planningSettingsPageData{Shell: pageShell{Title: "fixture"}}},
		{name: "route history", template: "route-history", tmpl: routeHistoryTemplate, data: routeHistoryPage{Shell: pageShell{Title: "fixture"}}},
		{name: "override edit", template: "edit", tmpl: overrideTemplates, data: overridePage{Shell: pageShell{Title: "fixture"}}},
		{name: "override history", template: "history", tmpl: overrideTemplates, data: overrideHistoryPage{Shell: pageShell{Title: "fixture"}}},
		{name: "sources", template: "sources", tmpl: sourcePageTemplate, data: sourcePageData{Shell: pageShell{Title: "fixture"}}},
		{name: "source deletion", template: "source-delete", tmpl: sourceDeleteTemplate, data: deletePageData{Shell: pageShell{Title: "fixture"}}},
	}
	for _, page := range pages {
		for _, partial := range []string{"ui.head", "ui.start", "ui.end"} {
			if page.tmpl.Lookup(partial) == nil {
				t.Errorf("%s template does not define shared partial %q", page.name, partial)
			}
		}
		var rendered bytes.Buffer
		if err := page.tmpl.ExecuteTemplate(&rendered, page.template, page.data); err != nil {
			t.Errorf("%s template execution failed: %v", page.name, err)
		}
		if !strings.Contains(rendered.String(), `href="/assets/bulma-1.0.4.`) || !strings.Contains(rendered.String(), `href="/assets/ui.`) {
			t.Errorf("%s template did not include shared stylesheet URLs", page.name)
		}
	}
}

// Contract: source connection and event import remain separately visible, typed state axes.
// Why: A connected source can still have importing stopped, and the person must distinguish those facts.
// Risk: Plain text for one axis makes it look identical to the shared, non-color status vocabulary.
func TestSourceListUsesDistinctTypedConnectionAndImportStatuses(t *testing.T) {
	data := sourcePageData{
		Shell: uiFixtureShell("予定ソース", "sources"),
		Sources: []sourceRow{{
			Label: "fixture source", ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"),
			ImportStatus: uiStatus(uiStatusConfirmed, "取込有効"),
		}},
	}
	var rendered bytes.Buffer
	if err := sourcePageTemplate.ExecuteTemplate(&rendered, "sources", data); err != nil {
		t.Fatal(err)
	}
	if strings.Count(rendered.String(), "ui-status-confirmed") != 2 || !strings.Contains(rendered.String(), "取込有効") {
		t.Fatalf("connection and import state were not both rendered as typed statuses: %s", rendered.String())
	}
}

// Contract: authenticated and anonymous shell navigation use the intended landmarks and IDs.
// Why: The duplicate mobile and desktop destinations must be announced distinctly and remain uniquely addressable.
// Risk: Duplicate names/IDs or an anonymous end nav can confuse assistive navigation or expose unavailable destinations.
func TestShellSeparatesAuthenticatedAndAnonymousNavigation(t *testing.T) {
	for _, test := range []struct {
		name          string
		authenticated bool
		wantNavCount  int
		wantEndNav    bool
	}{
		{name: "authenticated", authenticated: true, wantNavCount: 2, wantEndNav: true},
		{name: "anonymous", authenticated: false, wantNavCount: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := pageData{Authenticated: test.authenticated, Shell: pageShell{
				Title: "fixture", Authenticated: test.authenticated,
				CalendarAvailable: true, PlanningAvailable: true, SourcesAvailable: true,
			}}
			var rendered bytes.Buffer
			if err := pageTemplate.ExecuteTemplate(&rendered, "capture", data); err != nil {
				t.Fatal(err)
			}
			html := rendered.String()
			if got := strings.Count(html, `<nav id=`); got != test.wantNavCount {
				t.Fatalf("navigation count = %d, want %d", got, test.wantNavCount)
			}
			if strings.Contains(html, `id="navigation-end"`) != test.wantEndNav {
				t.Fatalf("end navigation presence does not match authentication: %s", html)
			}
			if test.wantEndNav && (!strings.Contains(html, `id="navigation-top"`) || !strings.Contains(html, `id="navigation-end"`) || !strings.Contains(html, `aria-label="メイン（上部）"`) || !strings.Contains(html, `aria-label="メイン（末尾）"`)) {
				t.Fatalf("authenticated navigation IDs or accessible names are not distinct: %s", html)
			}
		})
	}
}

// Contract: unknown statuses show an explicit non-color marker and escape their text.
// Why: Unrecognized state must never appear confirmed, and dynamic wording must remain inert text.
// Risk: Color-only ambiguity or trusted markup can mislead users or create executable HTML.
func TestUnknownStatusHasVisibleNonColorMarkerAndEscapedText(t *testing.T) {
	var rendered bytes.Buffer
	if err := sourcePageTemplate.ExecuteTemplate(&rendered, "ui.status", uiStatus(uiStatusUnknown, `<script>alert("x")</script>`)); err != nil {
		t.Fatal(err)
	}
	html := rendered.String()
	if !strings.Contains(html, `class="tag ui-status ui-status-unknown"`) || !strings.Contains(html, `aria-hidden="true">?</span>`) || !strings.Contains(html, `&lt;script&gt;`) || strings.Contains(html, `<script>`) {
		t.Fatalf("unknown status marker or escaping is missing: %s", html)
	}
}
