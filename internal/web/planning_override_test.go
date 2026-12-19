package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	"github.com/google/uuid"
)

// fakeChange is the one change-notice row kept per occurrence.
type fakeChange struct {
	before, after                        calendardomain.ChangeSnapshot
	noticeRevision, acknowledgedRevision int64
	changedAt                            time.Time
}

// The methods below keep the storage rules the PostgreSQL repository has, so
// the HTTP tests exercise the routes, forms and error mapping. The database
// behaviour itself is checked by the PostgreSQL tests.

func (r *planningSettingsRepository) recordRouteVersion(route planningdomain.Route) {
	versions := append([]planningdomain.RouteVersion{{Revision: route.Revision, Values: route.Values, ChangedAt: route.UpdatedAt}}, r.routeVersions[route.ID]...)
	if len(versions) > 10 {
		versions = versions[:10]
	}
	r.routeVersions[route.ID] = versions
}

func (r *planningSettingsRepository) recordOverrideVersion(override planningdomain.Override) {
	versions := append([]planningdomain.OverrideVersion{{
		Revision: override.Revision, Values: override.Values, Confirmed: override.ConfirmedSnapshot, ChangedAt: override.UpdatedAt,
	}}, r.overrideVersions[override.Key]...)
	if len(versions) > 10 {
		versions = versions[:10]
	}
	r.overrideVersions[override.Key] = versions
}

// shown is the content a save is checked against; savable says whether a write is accepted.
func (r *planningSettingsRepository) shown(occurrence calendardomain.Occurrence) (planningdomain.OccurrenceSnapshot, bool) {
	if occurrence.StartAt == nil || occurrence.EndAt == nil {
		return planningdomain.OccurrenceSnapshot{}, false
	}
	snapshot := planningdomain.OccurrenceSnapshot{Kind: planningdomain.EventTimed, StartAt: occurrence.StartAt, EndAt: occurrence.EndAt, Location: occurrence.Location}
	savable := occurrence.ProviderStatus == calendardomain.ProviderConfirmed &&
		(occurrence.SelfResponse == calendardomain.ResponseAccepted || occurrence.SelfResponse == calendardomain.ResponseOrganizer) &&
		!occurrence.EndTimeUnspecified && occurrence.EndAt.After(time.Now())
	return snapshot, savable
}

func (r *planningSettingsRepository) target(key planningdomain.OccurrenceKey) (planningapplication.OverrideTarget, error) {
	if r.readFailure != nil {
		return planningapplication.OverrideTarget{}, r.readFailure
	}
	occurrence, ok := r.occurrences[key]
	if !ok {
		return planningapplication.OverrideTarget{}, planningdomain.ErrNotFound
	}
	snapshot, savable := r.shown(occurrence)
	target := planningapplication.OverrideTarget{
		Occurrence: occurrence, DisplayTimezone: "Asia/Tokyo", Savable: savable, Snapshot: snapshot, UsualOriginAlias: r.preferences.OriginAlias,
	}
	if override, ok := r.overrides[key]; ok {
		target.Override = &override
	}
	if change, ok := r.changes[key]; ok && change.noticeRevision > change.acknowledgedRevision {
		target.Change = &planningapplication.UnreadChange{
			Before: change.before, After: change.after, NoticeRevision: change.noticeRevision,
			AcknowledgedRevision: change.acknowledgedRevision, ChangedAt: change.changedAt,
		}
	}
	return target, nil
}

// writable finds the occurrence a write is checked against.
func (r *planningSettingsRepository) writable(key planningdomain.OccurrenceKey, expected planningdomain.OccurrenceSnapshot) (planningdomain.OccurrenceSnapshot, error) {
	if r.writeFailure != nil {
		return planningdomain.OccurrenceSnapshot{}, r.writeFailure
	}
	occurrence, ok := r.occurrences[key]
	if !ok {
		return planningdomain.OccurrenceSnapshot{}, planningdomain.ErrNotFound
	}
	snapshot, savable := r.shown(occurrence)
	if !savable || !planningdomain.SameOccurrenceSnapshot(snapshot, expected) {
		return planningdomain.OccurrenceSnapshot{}, planningdomain.ErrConflict
	}
	return snapshot, nil
}

func (r *planningSettingsRepository) GetOverride(_ context.Context, key planningdomain.OccurrenceKey) (planningdomain.Override, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	override, ok := r.overrides[key]
	if !ok {
		return planningdomain.Override{}, planningdomain.ErrNotFound
	}
	return override, nil
}

func (r *planningSettingsRepository) SaveOverride(_ context.Context, key planningdomain.OccurrenceKey, expectedRevision int64, expected planningdomain.OccurrenceSnapshot, values planningdomain.OverrideValues) (planningdomain.Override, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot, err := r.writable(key, expected)
	if err != nil {
		return planningdomain.Override{}, err
	}
	current := r.overrides[key]
	if current.Revision != expectedRevision {
		return planningdomain.Override{}, planningdomain.ErrConflict
	}
	now := time.Now().UTC()
	saved := planningdomain.Override{Key: key, Values: values, ConfirmedSnapshot: snapshot, Revision: current.Revision + 1, CreatedAt: now, UpdatedAt: now}
	r.overrides[key] = saved
	r.recordOverrideVersion(saved)
	return saved, nil
}

func (r *planningSettingsRepository) DeleteOverride(_ context.Context, key planningdomain.OccurrenceKey, expectedRevision int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.writeFailure != nil {
		return r.writeFailure
	}
	current, ok := r.overrides[key]
	if !ok {
		return planningdomain.ErrNotFound
	}
	if current.Revision != expectedRevision {
		return planningdomain.ErrConflict
	}
	current.Values, current.Revision, current.UpdatedAt = planningdomain.OverrideValues{}, current.Revision+1, time.Now().UTC()
	r.overrides[key] = current
	r.recordOverrideVersion(current)
	return nil
}

func (r *planningSettingsRepository) GetOverrideTarget(_ context.Context, key planningdomain.OccurrenceKey) (planningapplication.OverrideTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.target(key)
}

func (r *planningSettingsRepository) GetOverrideHistory(_ context.Context, key planningdomain.OccurrenceKey) (planningapplication.OverrideHistory, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	target, err := r.target(key)
	if err != nil {
		return planningapplication.OverrideHistory{}, err
	}
	if r.historyCorrupt {
		return planningapplication.OverrideHistory{}, planningdomain.ErrCorrupt
	}
	return planningapplication.OverrideHistory{OverrideTarget: target, Versions: append([]planningdomain.OverrideVersion(nil), r.overrideVersions[key]...)}, nil
}

func (r *planningSettingsRepository) RestoreOverride(_ context.Context, key planningdomain.OccurrenceKey, expectedRevision, targetRevision int64, expected planningdomain.OccurrenceSnapshot) (planningdomain.Override, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot, err := r.writable(key, expected)
	if err != nil {
		return planningdomain.Override{}, err
	}
	current, ok := r.overrides[key]
	switch {
	case !ok:
		return planningdomain.Override{}, planningdomain.ErrNotFound
	case current.Revision != expectedRevision:
		return planningdomain.Override{}, planningdomain.ErrConflict
	case targetRevision == current.Revision:
		return planningdomain.Override{}, planningdomain.ErrInvalid
	}
	for _, version := range r.overrideVersions[key] {
		if version.Revision != targetRevision {
			continue
		}
		if r.historyCorrupt {
			return planningdomain.Override{}, planningdomain.ErrCorrupt
		}
		current.Values, current.ConfirmedSnapshot, current.Revision, current.UpdatedAt = version.Values, snapshot, current.Revision+1, time.Now().UTC()
		r.overrides[key] = current
		r.recordOverrideVersion(current)
		return current, nil
	}
	return planningdomain.Override{}, planningdomain.ErrNotFound
}

func (r *planningSettingsRepository) GetRouteHistory(_ context.Context, id uuid.UUID) (planningapplication.RouteHistory, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	route, ok := r.routes[id]
	if !ok {
		return planningapplication.RouteHistory{}, planningdomain.ErrNotFound
	}
	if r.readFailure != nil {
		return planningapplication.RouteHistory{}, r.readFailure
	}
	return planningapplication.RouteHistory{Route: route, Versions: append([]planningdomain.RouteVersion(nil), r.routeVersions[id]...)}, nil
}

func (r *planningSettingsRepository) RestoreRoute(_ context.Context, id uuid.UUID, expectedRevision, targetRevision int64) (planningdomain.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routeFailure != nil {
		return planningdomain.Route{}, r.routeFailure
	}
	route, ok := r.routes[id]
	switch {
	case !ok:
		return planningdomain.Route{}, planningdomain.ErrNotFound
	case route.Revision != expectedRevision:
		return planningdomain.Route{}, planningdomain.ErrConflict
	case targetRevision == route.Revision:
		return planningdomain.Route{}, planningdomain.ErrInvalid
	}
	for _, version := range r.routeVersions[id] {
		if version.Revision != targetRevision {
			continue
		}
		for otherID, other := range r.routes {
			if otherID != id && other.Values.OriginAlias == version.Values.OriginAlias &&
				other.Values.DestinationAlias == version.Values.DestinationAlias && other.Values.Transport == version.Values.Transport {
				return planningdomain.Route{}, planningdomain.ErrConflict
			}
		}
		route.Values, route.Revision, route.UpdatedAt = version.Values, route.Revision+1, time.Now().UTC()
		r.routes[id] = route
		r.recordRouteVersion(route)
		return route, nil
	}
	return planningdomain.Route{}, planningdomain.ErrNotFound
}

func (r *planningSettingsRepository) AcknowledgeChange(_ context.Context, key planningdomain.OccurrenceKey, noticeRevision int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	change, ok := r.changes[key]
	switch {
	case !ok:
		return planningdomain.ErrNotFound
	case change.noticeRevision != noticeRevision:
		return planningdomain.ErrConflict
	}
	change.acknowledgedRevision = change.noticeRevision
	return nil
}

// recordChange stores a detected change the way the importer does: a change
// made while one is unread keeps the first "before" and counts one more.
func (r *planningSettingsRepository) recordChange(key planningdomain.OccurrenceKey, before, after calendardomain.ChangeSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change, ok := r.changes[key]
	if !ok {
		r.changes[key] = &fakeChange{before: before, after: after, noticeRevision: 1, changedAt: time.Now().UTC()}
		return
	}
	if change.noticeRevision == change.acknowledgedRevision {
		change.before = before
	}
	change.after, change.noticeRevision, change.changedAt = after, change.noticeRevision+1, time.Now().UTC()
}

var attributePattern = regexp.MustCompile(`([a-z-]+)="([^"]*)"`)

// formsOf returns the inputs a browser would submit for each form with this
// action whose HTML contains marker: hidden and text inputs, the checked radio,
// and the selected option. A checkbox is submitted only if the test sets it.
func formsOf(t *testing.T, body, action, marker string) []url.Values {
	t.Helper()
	var forms []url.Values
	opening := `<form action="` + action + `" method="post">`
	for rest := body; ; {
		start := strings.Index(rest, opening)
		if start < 0 {
			break
		}
		rest = rest[start:]
		end := strings.Index(rest, "</form>")
		if end < 0 {
			t.Fatalf("form %s is not closed", action)
		}
		block := rest[:end]
		rest = rest[end:]
		if !strings.Contains(block, marker) {
			continue
		}
		values := url.Values{}
		for _, tag := range regexp.MustCompile(`<input[^>]*>`).FindAllString(block, -1) {
			attributes := map[string]string{}
			for _, match := range attributePattern.FindAllStringSubmatch(tag, -1) {
				attributes[match[1]] = html.UnescapeString(match[2])
			}
			switch attributes["type"] {
			case "checkbox":
			case "radio":
				if regexp.MustCompile(`\schecked[\s>]`).MatchString(tag) {
					values.Set(attributes["name"], attributes["value"])
				}
			default:
				values.Set(attributes["name"], attributes["value"])
			}
		}
		for _, selection := range regexp.MustCompile(`(?s)<select name="([^"]+)">(.*?)</select>`).FindAllStringSubmatch(block, -1) {
			values.Set(selection[1], "")
			if chosen := regexp.MustCompile(`<option value="([^"]*)" [^>]*selected`).FindStringSubmatch(selection[2]); chosen != nil {
				values.Set(selection[1], html.UnescapeString(chosen[1]))
			}
		}
		forms = append(forms, values)
	}
	return forms
}

func formOf(t *testing.T, body, action, marker string) url.Values {
	t.Helper()
	forms := formsOf(t, body, action, marker)
	if len(forms) == 0 {
		t.Fatalf("page has no %s form containing %q", action, marker)
	}
	return forms[0]
}

func (h *planningSettingsHarness) submit(t *testing.T, path string, values url.Values) (int, string, string) {
	t.Helper()
	response := h.post(t, path, values)
	body := readResponse(t, response)
	closeBody(t, response.Body)
	return response.StatusCode, body, response.Header.Get("Location")
}

func (h *planningSettingsHarness) page(t *testing.T, path string) (int, string) {
	t.Helper()
	body, response := h.settingsPage(t, path)
	closeBody(t, response.Body)
	return response.StatusCode, body
}

// seedOccurrence stores a timed occurrence tomorrow, with characters that must
// survive URLs, forms and HTML, and lists it on the Calendar screen.
func (h *planningSettingsHarness) seedOccurrence(location string) planningdomain.OccurrenceKey {
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	end := start.Add(time.Hour)
	summary := "Synthetic <review> & planning"
	occurrence := calendardomain.Occurrence{
		SourceID: uuid.New(), CalendarID: "calendar A/1", OccurrenceID: "event <1>&x=1",
		Summary: &summary, Location: &location, StartAt: &start, EndAt: &end,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
	}
	key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
	h.repository.mu.Lock()
	h.repository.occurrences[key] = occurrence
	h.repository.mu.Unlock()
	h.calendar.mu.Lock()
	h.calendar.overview.Occurrences = append(h.calendar.overview.Occurrences, sourceapplication.CalendarOccurrence{Occurrence: occurrence, SourceLabel: "Synthetic source"})
	h.calendar.mu.Unlock()
	return key
}

func (h *planningSettingsHarness) changeOccurrence(key planningdomain.OccurrenceKey, change func(*calendardomain.Occurrence)) {
	h.repository.mu.Lock()
	defer h.repository.mu.Unlock()
	occurrence := h.repository.occurrences[key]
	change(&occurrence)
	h.repository.occurrences[key] = occurrence
}

func (h *planningSettingsHarness) storedOverride(key planningdomain.OccurrenceKey) planningdomain.Override {
	h.repository.mu.Lock()
	defer h.repository.mu.Unlock()
	return h.repository.overrides[key]
}

// Contract: Issue #53 / planning-override-owner-csrf.
// Why: Every route that reads or changes a person's per-event settings, history or change notice must require the owner session, and every POST must require the CSRF token.
// Risk: A route missing either check lets another session or a foreign page read, rewrite or dismiss private schedule settings.
func TestOverrideHistoryAndChangeRoutesRequireOwnerAndCSRF(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	key := h.seedOccurrence("Office")
	route, err := planningapplication.NewPlanning(h.repository).CreateRoute(context.Background(), planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 10})
	if err != nil {
		t.Fatal(err)
	}
	query := overrideURL("", key)
	routePath := "/settings/planning/routes/" + route.ID.String()
	reads := []string{"/calendar/override" + query, "/calendar/override/history" + query, routePath}
	writes := []string{
		"/calendar/override", "/calendar/override/reset", "/calendar/override/restore", "/calendar/changes/ack", routePath + "/restore",
	}
	for _, path := range reads {
		if status, _ := h.page(t, path); status != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s status = %d, want 401", path, status)
		}
	}
	h.loginOwner(t)
	for _, path := range writes {
		if status, _, _ := h.submit(t, path, url.Values{"confirm": {"yes"}}); status != http.StatusForbidden {
			t.Errorf("owner POST %s without a CSRF token status = %d, want 403", path, status)
		}
	}
	h.repository.mu.Lock()
	defer h.repository.mu.Unlock()
	if len(h.repository.overrides) != 0 || len(h.repository.changes) != 0 || h.repository.routes[route.ID].Revision != 1 {
		t.Fatal("a rejected request changed stored settings")
	}
}

// Contract: Issue #53 / planning-override-body-limit.
// Why: The 64 KiB body limit must wrap the override routes outside the CSRF and form parsing, so a valid session with a valid token still cannot make the server read an oversized form.
// Risk: A write route outside the limit reads an unbounded body before any check runs; without the limit this request would reach the field check (400) or the save (303), not be refused.
func TestOverrideWriteRefusesBodyOverTheLimit(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	key := h.seedOccurrence("Office")
	h.loginOwner(t)
	_, body := h.page(t, overrideURL("/calendar/override", key))
	values := formOf(t, body, "/calendar/override", "")
	values.Set("preparation", "10")
	values.Set("padding", strings.Repeat("x", 70*1024))
	if status, _, _ := h.submit(t, "/calendar/override", values); status != http.StatusForbidden && status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized override POST status = %d, want 403 or 413", status)
	}
	h.repository.mu.Lock()
	defer h.repository.mu.Unlock()
	if len(h.repository.overrides) != 0 {
		t.Fatal("an oversized request saved an override")
	}
}

// Contract: Issue #53 / planning-override-http.
// Why: The owner must be able to reach every override operation from the Calendar screen with plain links and forms, and an explicit zero, an unset value and a pinned unknown origin must survive save, reset, re-save and restore.
// Risk: A handler that is not linked, or a form that collapses zero, unset or unknown, silently changes the departure time the person relies on.
func TestOverrideFormsSaveResetAndRestoreFromTheCalendarScreen(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	key := h.seedOccurrence("Office <3F>")
	h.loginOwner(t)

	_, calendar := h.page(t, "/calendar")
	link := regexp.MustCompile(`href="(/calendar/override\?[^"]+)"`).FindStringSubmatch(calendar)
	if link == nil {
		t.Fatal("the Calendar row does not link to its override form")
	}
	editPath := html.UnescapeString(link[1])
	save := func(edit func(url.Values)) {
		t.Helper()
		_, body := h.page(t, editPath)
		values := formOf(t, body, "/calendar/override", "")
		edit(values)
		status, _, location := h.submit(t, "/calendar/override", values)
		if status != http.StatusSeeOther || location != editPath {
			t.Fatalf("save status = %d, location %q; want 303 back to the form", status, location)
		}
	}
	readBack := func() url.Values {
		t.Helper()
		status, body := h.page(t, editPath)
		if status != http.StatusOK {
			t.Fatalf("override form status = %d", status)
		}
		return formOf(t, body, "/calendar/override", "")
	}

	if first := readBack(); first.Get("revision") != "0" || first.Get("origin_mode") != "inherit" || first.Get("travel") != "" {
		t.Fatalf("a new override form did not start unset: %v", first)
	}
	save(func(v url.Values) { v.Set("travel", "0"); v.Set("origin_mode", "unknown") })
	if got := readBack(); got.Get("revision") != "1" || got.Get("travel") != "0" || got.Get("preparation") != "" || got.Get("origin_mode") != "unknown" {
		t.Fatalf("first save did not read back an explicit zero, an unset value and an unknown origin: %v", got)
	}
	save(func(v url.Values) {
		v.Set("preparation", "20")
		v.Set("travel", "15")
		v.Set("origin_mode", "alias")
		v.Set("origin", "Home & garden")
	})
	if got := readBack(); got.Get("revision") != "2" || got.Get("origin") != "Home & garden" || got.Get("origin_mode") != "alias" {
		t.Fatalf("second save did not read back: %v", got)
	}

	_, body := h.page(t, editPath)
	reset := formOf(t, body, "/calendar/override/reset", "")
	reset.Set("confirm", "yes")
	if status, _, location := h.submit(t, "/calendar/override/reset", reset); status != http.StatusSeeOther || location != editPath {
		t.Fatalf("reset status = %d, location %q", status, location)
	}
	if got := readBack(); got.Get("revision") != "3" || got.Get("preparation") != "" || got.Get("travel") != "" || got.Get("origin_mode") != "inherit" {
		t.Fatalf("reset did not return every value to inherit as a new revision: %v", got)
	}
	save(func(v url.Values) { v.Set("preparation", "5") })

	_, body = h.page(t, editPath)
	historyLink := regexp.MustCompile(`href="(/calendar/override/history\?[^"]+)"`).FindStringSubmatch(body)
	if historyLink == nil {
		t.Fatal("the override form does not link to its history")
	}
	_, history := h.page(t, html.UnescapeString(historyLink[1]))
	if strings.Count(history, "class=\"override-version\"") != 4 || len(formsOf(t, history, "/calendar/override/restore", "")) != 3 {
		t.Fatal("the history did not list four versions with a restore form for each older one")
	}
	if !strings.Contains(history, "Google の予定の日時・場所・取消は戻せません") {
		t.Fatal("the history did not say that external events cannot be restored")
	}
	restore := formOf(t, history, "/calendar/override/restore", `name="target_revision" value="1"`)
	restore.Set("confirm", "yes")
	if status, _, location := h.submit(t, "/calendar/override/restore", restore); status != http.StatusSeeOther || location != editPath {
		t.Fatalf("restore status = %d, location %q", status, location)
	}
	if got := readBack(); got.Get("revision") != "5" || got.Get("travel") != "0" || got.Get("preparation") != "" || got.Get("origin_mode") != "unknown" {
		t.Fatalf("restoring version 1 did not apply its values as a new revision: %v", got)
	}
	h.repository.mu.Lock()
	versions := h.repository.overrideVersions[key]
	h.repository.mu.Unlock()
	if len(versions) != 5 || versions[0].Revision != 5 || versions[4].Revision != 1 {
		t.Fatalf("restore rewrote history instead of adding a version: %d versions", len(versions))
	}
}

// Contract: Issue #53 / planning-override-errors.
// Why: A rejected override write must leave stored settings alone, keep what the person typed, say why, and use the status that names the cause; occurrences that are not eligible may only be reset.
// Risk: Silent overwrite of a newer value, lost input, or a success page for a failed write leaves the person with a wrong departure time and no way to notice.
func TestOverrideWritesReportEachFailureAndKeepInput(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	key := h.seedOccurrence("Office")
	h.loginOwner(t)
	editPath := overrideURL("/calendar/override", key)
	formNow := func() url.Values {
		t.Helper()
		status, body := h.page(t, editPath)
		if status != http.StatusOK {
			t.Fatalf("override form status = %d", status)
		}
		return formOf(t, body, "/calendar/override", "")
	}
	expectRejected := func(label string, want int, values url.Values, input string) {
		t.Helper()
		status, body, _ := h.submit(t, "/calendar/override", values)
		if status != want {
			t.Fatalf("%s: status = %d, want %d", label, status, want)
		}
		if !strings.Contains(body, `value="`+input+`"`) {
			t.Fatalf("%s: the response did not give back the typed input %q", label, input)
		}
	}

	first := formNow()
	first.Set("preparation", "10")
	if status, _, _ := h.submit(t, "/calendar/override", first); status != http.StatusSeeOther {
		t.Fatalf("first save status = %d", status)
	}
	stored := h.storedOverride(key)

	stale := formNow()
	stale.Set("revision", "0")
	stale.Set("preparation", "44")
	expectRejected("stale revision", http.StatusConflict, stale, "44")

	negative := formNow()
	negative.Set("margin", "-1")
	expectRejected("negative minutes", http.StatusBadRequest, negative, "-1")
	notRequired := formNow()
	notRequired.Set("travel_required", "not_required")
	notRequired.Set("travel", "12")
	expectRejected("no-travel with a travel time", http.StatusBadRequest, notRequired, "12")
	pinnedAndNamed := formNow()
	pinnedAndNamed.Set("origin_mode", "unknown")
	pinnedAndNamed.Set("origin", "Home")
	expectRejected("unknown origin with an origin alias", http.StatusBadRequest, pinnedAndNamed, "Home")
	duplicate := formNow()
	duplicate["preparation"] = []string{"1", "2"}
	if status, _, _ := h.submit(t, "/calendar/override", duplicate); status != http.StatusBadRequest {
		t.Fatalf("repeated field status = %d, want 400", status)
	}
	outsider := formNow()
	outsider.Set("author", "someone")
	if status, _, _ := h.submit(t, "/calendar/override", outsider); status != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", status)
	}

	changed := formNow()
	h.changeOccurrence(key, func(o *calendardomain.Occurrence) { moved := "Other building"; o.Location = &moved })
	changed.Set("preparation", "55")
	expectRejected("occurrence changed since the form was shown", http.StatusConflict, changed, "55")
	h.changeOccurrence(key, func(o *calendardomain.Occurrence) { moved := "Office"; o.Location = &moved })

	h.repository.mu.Lock()
	h.repository.writeFailure = context.DeadlineExceeded
	h.repository.mu.Unlock()
	failing := formNow()
	failing.Set("preparation", "66")
	expectRejected("storage failure", http.StatusServiceUnavailable, failing, "66")
	h.repository.mu.Lock()
	h.repository.writeFailure = nil
	h.repository.mu.Unlock()
	if after := h.storedOverride(key); after.Revision != stored.Revision || *after.Values.PreparationMinutes != 10 {
		t.Fatal("a rejected write changed the stored override")
	}

	// Unknown lookups and stale rows stay editable; cancelled or other ineligible events only reset.
	h.changeOccurrence(key, func(o *calendardomain.Occurrence) { o.LookupState = calendardomain.LookupUnknown })
	unknown := formNow()
	unknown.Set("preparation", "12")
	if status, _, _ := h.submit(t, "/calendar/override", unknown); status != http.StatusSeeOther {
		t.Fatalf("saving for an occurrence whose lookup is unknown status = %d, want 303", status)
	}
	h.changeOccurrence(key, func(o *calendardomain.Occurrence) { o.ProviderStatus = calendardomain.ProviderCancelled })
	status, body := h.page(t, editPath)
	if status != http.StatusOK || len(formsOf(t, body, "/calendar/override", "")) != 0 || len(formsOf(t, body, "/calendar/override/reset", "")) != 1 {
		t.Fatalf("a cancelled occurrence should offer reset but no save form (status %d)", status)
	}
	if status, _, _ := h.submit(t, "/calendar/override", unknown); status != http.StatusConflict {
		t.Fatalf("saving for a cancelled occurrence status = %d, want 409", status)
	}
	reset := formOf(t, body, "/calendar/override/reset", "")
	reset.Set("confirm", "yes")
	if status, _, _ := h.submit(t, "/calendar/override/reset", reset); status != http.StatusSeeOther {
		t.Fatalf("reset of a cancelled occurrence status = %d, want 303", status)
	}
	if status, _, _ := h.submit(t, "/calendar/override/reset", reset); status != http.StatusConflict {
		t.Fatalf("reset with a used revision status = %d, want 409", status)
	}
	reset.Del("confirm")
	if status, _, _ := h.submit(t, "/calendar/override/reset", reset); status != http.StatusBadRequest {
		t.Fatalf("reset without confirmation status = %d, want 400", status)
	}

	missing := overrideURL("/calendar/override", planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "none", OccurrenceID: "none"})
	if status, _ := h.page(t, missing); status != http.StatusNotFound {
		t.Fatalf("form for an unknown occurrence status = %d, want 404", status)
	}
	if status, _ := h.page(t, "/calendar/override?source=not-a-uuid&calendar=x&occurrence=y"); status != http.StatusBadRequest {
		t.Fatalf("form with an invalid identity status = %d, want 400", status)
	}
	h.repository.mu.Lock()
	h.repository.readFailure = context.DeadlineExceeded
	h.repository.mu.Unlock()
	if status, body := h.page(t, editPath); status != http.StatusServiceUnavailable || strings.Contains(body, `name="preparation"`) {
		t.Fatalf("an unreadable occurrence status = %d; it must not show an empty form", status)
	}
}

// Contract: Issue #53 / planning-override-restore-errors.
// Why: A restore must be refused for a stale form, the current version, a version outside the kept history, a broken history, and an occurrence that is no longer eligible, without changing anything or hiding the failure.
// Risk: Restoring from the wrong version, or showing an empty history when it cannot be read, loses or misleads the person's saved settings.
func TestOverrideRestoreRefusesStaleMissingAndBrokenVersions(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	key := h.seedOccurrence("Office")
	h.loginOwner(t)
	editPath := overrideURL("/calendar/override", key)
	for _, preparation := range []string{"1", "2", "3"} {
		_, body := h.page(t, editPath)
		values := formOf(t, body, "/calendar/override", "")
		values.Set("preparation", preparation)
		if status, _, _ := h.submit(t, "/calendar/override", values); status != http.StatusSeeOther {
			t.Fatalf("setup save status = %d", status)
		}
	}
	_, history := h.page(t, overrideURL("/calendar/override/history", key))
	restore := func() url.Values {
		values := formOf(t, history, "/calendar/override/restore", `name="target_revision" value="1"`)
		values.Set("confirm", "yes")
		return values
	}
	expect := func(label string, want int, values url.Values) {
		t.Helper()
		if status, _, _ := h.submit(t, "/calendar/override/restore", values); status != want {
			t.Fatalf("%s: status = %d, want %d", label, status, want)
		}
		if h.storedOverride(key).Revision != 3 {
			t.Fatalf("%s: a refused restore changed the override", label)
		}
	}

	stale := restore()
	stale.Set("expected_revision", "2")
	expect("stale revision", http.StatusConflict, stale)
	current := restore()
	current.Set("target_revision", "3")
	expect("current version", http.StatusBadRequest, current)
	beyond := restore()
	beyond.Set("target_revision", "99")
	expect("version that is not kept", http.StatusNotFound, beyond)
	unconfirmed := restore()
	unconfirmed.Del("confirm")
	expect("missing confirmation", http.StatusBadRequest, unconfirmed)
	forged := restore()
	forged.Set("snapshot", `{"Kind":"timed","StartAt":"2027-01-01T00:00:00Z","EndAt":"2027-01-01T01:00:00Z","Location":"elsewhere"}`)
	expect("content other than the one shown", http.StatusConflict, forged)
	invented := restore()
	invented.Set("values", `{"TravelMinutes":999}`)
	expect("values supplied by the client", http.StatusBadRequest, invented)

	h.repository.mu.Lock()
	h.repository.historyCorrupt = true
	h.repository.mu.Unlock()
	expect("corrupt history", http.StatusServiceUnavailable, restore())
	if status, body := h.page(t, overrideURL("/calendar/override/history", key)); status != http.StatusServiceUnavailable || strings.Contains(body, "override-version") {
		t.Fatalf("a corrupt history status = %d; it must not render a partial or empty history", status)
	}
	h.repository.mu.Lock()
	h.repository.historyCorrupt = false
	h.repository.mu.Unlock()

	h.changeOccurrence(key, func(o *calendardomain.Occurrence) { o.SelfResponse = calendardomain.ResponseDeclined })
	expect("occurrence that is no longer eligible", http.StatusConflict, restore())
	if status, _ := h.page(t, overrideURL("/calendar/override/history", planningdomain.OccurrenceKey{SourceID: key.SourceID, CalendarID: key.CalendarID, OccurrenceID: "other"})); status != http.StatusNotFound {
		t.Fatalf("history of another occurrence status = %d, want 404", status)
	}
}

// Contract: Issue #53 / planning-change-acknowledge.
// Why: Only the owner's POST closes a change notice, only for the revision that was shown, and a later change must stay visible.
// Risk: Closing on GET, or closing a newer change with an old form, hides a schedule change the person has not seen.
func TestChangeNoticeClosesOnlyForThePostedRevision(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	key := h.seedOccurrence("Office")
	h.loginOwner(t)
	editPath := overrideURL("/calendar/override", key)
	at := func(hour int) *time.Time { value := time.Date(2027, 1, 15, hour, 0, 0, 0, time.UTC); return &value }
	timed := func(start, end int) calendardomain.ChangeSnapshot {
		location := "Office"
		return calendardomain.NewChangeSnapshot(at(start), at(end), nil, nil, &location)
	}
	h.repository.recordChange(key, timed(1, 2), timed(2, 3))

	_, body := h.page(t, editPath)
	_, again := h.page(t, editPath)
	if !strings.Contains(body, "未確認 1 回") || !strings.Contains(again, "未確認 1 回") {
		t.Fatal("reading the page closed the change notice")
	}
	if shown := html.UnescapeString(body); !strings.Contains(shown, "10:00 +09:00") || !strings.Contains(shown, "11:00 +09:00") || !strings.Contains(shown, "変更前の場所などに合わせた値の可能性があります") {
		t.Fatal("the notice did not show the before and after times with their offset and the warning about saved settings")
	}
	oldForm := formOf(t, body, "/calendar/changes/ack", "")

	h.repository.recordChange(key, timed(2, 3), timed(3, 4))
	stale, _, _ := h.submit(t, "/calendar/changes/ack", oldForm)
	_, afterStale := h.page(t, editPath)
	if stale != http.StatusConflict || !strings.Contains(afterStale, "未確認 2 回") {
		t.Fatalf("closing a superseded notice status = %d; the newer change must stay unread", stale)
	}
	currentForm := formOf(t, afterStale, "/calendar/changes/ack", "")
	if status, _, location := h.submit(t, "/calendar/changes/ack", currentForm); status != http.StatusSeeOther || location != editPath {
		t.Fatalf("closing the current notice status = %d, location %q", status, location)
	}
	if status, _, _ := h.submit(t, "/calendar/changes/ack", currentForm); status != http.StatusSeeOther {
		t.Fatalf("closing the same notice again status = %d, want 303", status)
	}
	_, closed := h.page(t, editPath)
	if strings.Contains(closed, "occurrence-change") {
		t.Fatal("a closed notice was still shown")
	}
	h.repository.recordChange(key, timed(3, 4), timed(4, 5))
	if status, _, _ := h.submit(t, "/calendar/changes/ack", currentForm); status != http.StatusConflict {
		t.Fatalf("closing an already closed revision after a new change status = %d, want 409", status)
	}
	missing := url.Values{"source": {uuid.NewString()}, "calendar": {"c"}, "occurrence": {"o"}, "notice_revision": {"1"}, csrfFormField: {currentForm.Get(csrfFormField)}}
	if status, _, _ := h.submit(t, "/calendar/changes/ack", missing); status != http.StatusNotFound {
		t.Fatalf("closing a notice that does not exist status = %d, want 404", status)
	}
}

// Contract: Issue #53 / planning-route-history-http.
// Why: A route's earlier versions must be reachable from the settings screen and restorable only as a new revision of that route, with stale forms, the current version and identity collisions refused.
// Risk: Restoring over a newer edit, onto another route's identity, or without the explicit warning changes every departure time that uses the route.
func TestRouteHistoryRestoresAsANewRevisionFromTheSettingsScreen(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	service := planningapplication.NewPlanning(h.repository)
	ctx := context.Background()
	route, err := service.CreateRoute(ctx, planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, minutes := range []planningdomain.Minutes{20, 30} {
		route, err = service.UpdateRoute(ctx, route.ID, route.Revision, planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: minutes})
		if err != nil {
			t.Fatal(err)
		}
	}
	routePath := "/settings/planning/routes/" + route.ID.String()

	_, settings := h.page(t, "/settings/planning")
	if !strings.Contains(settings, `href="`+routePath+`"`) {
		t.Fatal("the settings screen does not link to the route's history")
	}
	status, body := h.page(t, routePath)
	if status != http.StatusOK || strings.Count(body, "class=\"route-version\"") != 3 || len(formsOf(t, body, routePath+"/restore", "")) != 2 {
		t.Fatalf("route history status = %d; want three versions and a restore form for the two older ones", status)
	}
	if !strings.Contains(body, "この経路の履歴もすべて削除され") || !strings.Contains(body, "予定別の値が優先されます") {
		t.Fatal("the route page did not warn that deleting removes its history and that per-event travel times win")
	}
	restore := formOf(t, body, routePath+"/restore", `name="target_revision" value="1"`)
	restore.Set("confirm", "yes")

	stale := url.Values{}
	for key, values := range restore {
		stale[key] = values
	}
	stale.Set("expected_revision", "2")
	if status, _, _ := h.submit(t, routePath+"/restore", stale); status != http.StatusConflict || h.repository.routes[route.ID].Revision != 3 {
		t.Fatalf("stale restore status = %d, want 409 with no change", status)
	}
	current := url.Values{}
	for key, values := range restore {
		current[key] = values
	}
	current.Set("target_revision", "3")
	if status, _, _ := h.submit(t, routePath+"/restore", current); status != http.StatusBadRequest {
		t.Fatalf("restoring the current version status = %d, want 400", status)
	}
	if status, _, location := h.submit(t, routePath+"/restore", restore); status != http.StatusSeeOther || location != routePath {
		t.Fatalf("restore status = %d, location %q", status, location)
	}
	restored := h.repository.routes[route.ID]
	if restored.Revision != 4 || restored.Values.TravelMinutes != 0 || len(h.repository.routeVersions[route.ID]) != 4 {
		t.Fatalf("restore did not add revision 4 with the explicit zero: %+v", restored)
	}

	// A version whose identity another route now uses cannot come back.
	rival, err := service.CreateRoute(ctx, planningdomain.RouteValues{OriginAlias: "Elsewhere", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateRoute(ctx, route.ID, restored.Revision, planningdomain.RouteValues{OriginAlias: "Moved", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateRoute(ctx, rival.ID, rival.Revision, planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 5}); err != nil {
		t.Fatal(err)
	}
	_, body = h.page(t, routePath)
	collision := formOf(t, body, routePath+"/restore", `name="target_revision" value="1"`)
	collision.Set("confirm", "yes")
	if status, _, _ := h.submit(t, routePath+"/restore", collision); status != http.StatusConflict {
		t.Fatalf("restoring an identity another route uses status = %d, want 409", status)
	}
	if status, _ := h.page(t, "/settings/planning/routes/"+uuid.NewString()); status != http.StatusNotFound {
		t.Fatalf("history of an unknown route status = %d, want 404", status)
	}
	if status, _ := h.page(t, "/settings/planning/routes/"+strings.ToUpper(route.ID.String())); status != http.StatusBadRequest {
		t.Fatalf("history of a non-canonical route id status = %d, want 400", status)
	}
	if got := strconv.FormatInt(h.repository.routes[route.ID].Revision, 10); got != "5" {
		t.Fatalf("route revision = %s after refused restores, want 5", got)
	}
}
