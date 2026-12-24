package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/google/uuid"
)

type planningSettingsRepository struct {
	mu                     sync.Mutex
	preferences            planningdomain.Preferences
	routes                 map[uuid.UUID]planningdomain.Route
	readFailure            error
	preferencesReadFailure error
	routesReadFailure      error
	writeFailure           error
	routeFailure           error

	// snapshotFailure fails the Calendar snapshot read; calendar supplies the fetch states and display timezone.
	snapshotFailure error
	calendar        *calendarScreenTestRepository

	// Override, history and change-notice state, used by the override tests.
	occurrences      map[planningdomain.OccurrenceKey]calendardomain.Occurrence
	overrides        map[planningdomain.OccurrenceKey]planningdomain.Override
	overrideVersions map[planningdomain.OccurrenceKey][]planningdomain.OverrideVersion
	routeVersions    map[uuid.UUID][]planningdomain.RouteVersion
	changes          map[planningdomain.OccurrenceKey]*fakeChange
	historyCorrupt   bool
}

func newPlanningSettingsRepository(now time.Time) *planningSettingsRepository {
	return &planningSettingsRepository{
		preferences:      planningdomain.Preferences{Revision: 1, UpdatedAt: now.UTC()},
		routes:           make(map[uuid.UUID]planningdomain.Route),
		occurrences:      make(map[planningdomain.OccurrenceKey]calendardomain.Occurrence),
		overrides:        make(map[planningdomain.OccurrenceKey]planningdomain.Override),
		overrideVersions: make(map[planningdomain.OccurrenceKey][]planningdomain.OverrideVersion),
		routeVersions:    make(map[uuid.UUID][]planningdomain.RouteVersion),
		changes:          make(map[planningdomain.OccurrenceKey]*fakeChange),
	}
}

func (r *planningSettingsRepository) GetPreferences(context.Context) (planningdomain.Preferences, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.preferencesReadFailure != nil {
		return planningdomain.Preferences{}, r.preferencesReadFailure
	}
	if r.readFailure != nil {
		return planningdomain.Preferences{}, r.readFailure
	}
	return r.preferences, nil
}

func (r *planningSettingsRepository) SavePreferences(_ context.Context, revision int64, values planningdomain.PreferenceValues) (planningdomain.Preferences, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.writeFailure != nil {
		return planningdomain.Preferences{}, r.writeFailure
	}
	if r.preferences.Revision != revision {
		return planningdomain.Preferences{}, planningdomain.ErrConflict
	}
	validated, err := planningdomain.NewPreferenceValues(values)
	if err != nil {
		return planningdomain.Preferences{}, planningdomain.ErrInvalid
	}
	r.preferences.PreferenceValues = validated
	r.preferences.Revision++
	r.preferences.UpdatedAt = time.Now().UTC()
	return r.preferences, nil
}

func (r *planningSettingsRepository) GetRoute(_ context.Context, id uuid.UUID) (planningdomain.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	route, ok := r.routes[id]
	if !ok {
		return planningdomain.Route{}, planningdomain.ErrNotFound
	}
	return route, nil
}

func (r *planningSettingsRepository) ListRoutes(_ context.Context, after *uuid.UUID, limit int) ([]planningdomain.Route, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routesReadFailure != nil {
		return nil, false, r.routesReadFailure
	}
	if r.readFailure != nil {
		return nil, false, r.readFailure
	}
	ids := make([]uuid.UUID, 0, len(r.routes))
	for id := range r.routes {
		if after == nil || id.String() > after.String() {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	hasMore := len(ids) > limit
	if hasMore {
		ids = ids[:limit]
	}
	routes := make([]planningdomain.Route, 0, len(ids))
	for _, id := range ids {
		routes = append(routes, r.routes[id])
	}
	return routes, hasMore, nil
}

func (r *planningSettingsRepository) CreateRoute(_ context.Context, id uuid.UUID, values planningdomain.RouteValues) (planningdomain.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routeFailure != nil {
		return planningdomain.Route{}, r.routeFailure
	}
	validated, err := planningdomain.NewRouteValues(values)
	if err != nil {
		return planningdomain.Route{}, planningdomain.ErrInvalid
	}
	for _, route := range r.routes {
		if route.Values.OriginAlias == validated.OriginAlias && route.Values.DestinationAlias == validated.DestinationAlias && route.Values.Transport == validated.Transport {
			return planningdomain.Route{}, planningdomain.ErrConflict
		}
	}
	now := time.Now().UTC()
	route := planningdomain.Route{ID: id, Values: validated, Revision: 1, CreatedAt: now, UpdatedAt: now}
	r.routes[id] = route
	r.recordRouteVersion(route)
	return route, nil
}

func (r *planningSettingsRepository) UpdateRoute(_ context.Context, id uuid.UUID, revision int64, values planningdomain.RouteValues) (planningdomain.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routeFailure != nil {
		return planningdomain.Route{}, r.routeFailure
	}
	route, ok := r.routes[id]
	if !ok {
		return planningdomain.Route{}, planningdomain.ErrNotFound
	}
	if route.Revision != revision {
		return planningdomain.Route{}, planningdomain.ErrConflict
	}
	validated, err := planningdomain.NewRouteValues(values)
	if err != nil {
		return planningdomain.Route{}, planningdomain.ErrInvalid
	}
	for otherID, other := range r.routes {
		if otherID != id && other.Values.OriginAlias == validated.OriginAlias && other.Values.DestinationAlias == validated.DestinationAlias && other.Values.Transport == validated.Transport {
			return planningdomain.Route{}, planningdomain.ErrConflict
		}
	}
	route.Values = validated
	route.Revision++
	route.UpdatedAt = time.Now().UTC()
	r.routes[id] = route
	r.recordRouteVersion(route)
	return route, nil
}

func (r *planningSettingsRepository) DeleteRoute(_ context.Context, id uuid.UUID, revision int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.routeFailure != nil {
		return r.routeFailure
	}
	route, ok := r.routes[id]
	if !ok {
		return planningdomain.ErrNotFound
	}
	if route.Revision != revision {
		return planningdomain.ErrConflict
	}
	delete(r.routes, id)
	return nil
}

func (r *planningSettingsRepository) seedRoutes(t *testing.T, count int) {
	t.Helper()
	for i := range count {
		values := planningdomain.RouteValues{
			OriginAlias: "origin-" + uuid.NewString(), DestinationAlias: "destination-" + uuid.NewString(),
			Transport: planningdomain.TransportWalk, TravelMinutes: planningdomain.Minutes(i),
		}
		if _, err := planningapplication.NewPlanning(r).CreateRoute(context.Background(), values); err != nil {
			t.Fatalf("seed route: %v", err)
		}
	}
}

type planningSettingsHarness struct {
	*webHarness
	repository *planningSettingsRepository
	calendar   *calendarScreenTestRepository
}

func newPlanningSettingsHarness(t *testing.T) *planningSettingsHarness {
	t.Helper()
	idp := newFakeIDP(t, testRedirectURL, nil)
	cfg := config.Runtime{
		Issuer: idp.server.URL, ClientID: "personal-os-web", ClientSecret: "synthetic-client-secret",
		RedirectURL: testRedirectURL, OwnerSubject: "owner-subject",
	}
	for i := range cfg.CSRFKey {
		cfg.CSRFKey[i] = byte(i + 1)
	}
	provider, err := newOIDCRP(context.Background(), cfg, idp.server.Client())
	if err != nil {
		t.Fatalf("create OIDC relying party: %v", err)
	}
	clock := newTestClock()
	planningRepo := newPlanningSettingsRepository(clock.Now())
	planning := planningapplication.NewPlanning(planningRepo)
	calendarRepo := newCalendarScreenTestRepository(clock.Now())
	planningRepo.calendar = calendarRepo
	calendarScreens, err := sourceapplication.NewCalendarScreens(calendarRepo)
	if err != nil {
		t.Fatalf("create calendar preferences service: %v", err)
	}
	logs := &logBuffer{}
	handler := newHandlerWithSettings(diagnostics.New(logs, diagnostics.LevelDebug), cfg, newMemoryRepository(), provider, newSessionManager(memstore.New()), clock, planning, planningapplication.NewCalendarPlanner(planningRepo), nil, calendarScreens)
	app := httptest.NewTLSServer(handler)
	t.Cleanup(app.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := app.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &planningSettingsHarness{
		webHarness: &webHarness{app: app, idp: idp, client: client, clock: clock, repo: newMemoryRepository(), logs: logs},
		repository: planningRepo, calendar: calendarRepo,
	}
}

func (h *planningSettingsHarness) settingsPage(t *testing.T, path string) (string, *http.Response) {
	t.Helper()
	response, err := h.client.Get(h.app.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return readResponse(t, response), response
}

func (h *planningSettingsHarness) post(t *testing.T, path string, values url.Values) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, h.app.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", h.app.URL)
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return response
}

func planningCSRFToken(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`name="gorilla\.csrf\.Token" value="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("planning settings page omitted CSRF token")
	}
	return match[1]
}

func (h *planningSettingsHarness) loginOwner(t *testing.T) {
	t.Helper()
	closeBody(t, h.login(t).Body)
}

// Contract: Issue #53 / planning-settings-owner-csrf.
// Why: Private settings must remain unavailable without the configured owner session and cross-site forms must not change them.
// Risk: A missing owner or CSRF check could expose or alter a person's schedule settings.
func TestPlanningSettingsRequiresOwnerAndCSRFWithoutGoogleCredentials(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	response, err := h.client.Get(h.app.URL + "/settings/planning")
	if err != nil {
		t.Fatal("request unauthenticated planning settings")
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated settings status = %d, want 401", response.StatusCode)
	}

	// The test runtime leaves Google Calendar disabled and supplies no Google credentials.
	authorization, start := h.beginLogin(t)
	closeBody(t, start.Body)
	loggedIn := h.finishLogin(t, authorization.Get("state"))
	closeBody(t, loggedIn.Body)
	if loggedIn.StatusCode != http.StatusSeeOther {
		t.Fatalf("owner login status = %d, want redirect", loggedIn.StatusCode)
	}
	home, homeResponse := h.settingsPage(t, "/")
	closeBody(t, homeResponse.Body)
	if !strings.Contains(home, "/settings/planning") {
		t.Fatal("Capture page did not link to planning settings")
	}
	body, page := h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "表示 timezone") || !strings.Contains(body, "登録経路") || !strings.Contains(body, "登録経路はありません。") {
		t.Fatalf("settings page status=%d did not render personal settings and the successfully empty route state", page.StatusCode)
	}
	token := planningCSRFToken(t, body)
	forged := h.post(t, "/settings/planning/preferences", url.Values{"revision": {"1"}, "preparation": {"30"}})
	closeBody(t, forged.Body)
	if forged.StatusCode != http.StatusForbidden {
		t.Fatalf("settings POST without CSRF status = %d, want 403", forged.StatusCode)
	}
	if token == "" {
		t.Fatal("planning form had an empty CSRF token")
	}
}

// Contract: Issue #53 / planning-preferences-http.
// Why: The owner must be able to round-trip explicit zero separately from unset and recover entered values after validation, conflict, or storage failure.
// Risk: Collapsing zero/null or clearing a failed form can produce an incorrect departure calculation or lose the owner's input.
func TestPlanningPreferencesRoundTripAndRetainInputOnHTTPFailures(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	body, page := h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	token := planningCSRFToken(t, body)
	saved := h.post(t, "/settings/planning/preferences", url.Values{
		"revision": {"1"}, "preparation": {"0"}, "margin": {""}, "travel": {"45"}, "transport": {"transit"}, "origin": {"Home"}, csrfFormField: {token},
	})
	closeBody(t, saved.Body)
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("preferences save status = %d, want 303", saved.StatusCode)
	}
	body, page = h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	for _, value := range []string{`name="preparation" value="0"`, `name="margin" value=""`, `name="travel" value="45"`, `value="transit" selected`, `name="origin" value="Home"`} {
		if !strings.Contains(body, value) {
			t.Errorf("preferences page did not read back %q", value)
		}
	}
	token = planningCSRFToken(t, body)
	stale := h.post(t, "/settings/planning/preferences", url.Values{
		"revision": {"1"}, "preparation": {"12"}, "margin": {"15"}, "travel": {"45"}, "transport": {"transit"}, "origin": {"Home"}, csrfFormField: {token},
	})
	staleBody := readResponse(t, stale)
	closeBody(t, stale.Body)
	if stale.StatusCode != http.StatusConflict || !strings.Contains(staleBody, `name="preparation" value="12"`) || !strings.Contains(staleBody, `ui-alert-warning" role="alert"`) {
		t.Fatalf("stale preferences response status=%d did not retain input and render a conflict alert", stale.StatusCode)
	}
	invalid := h.post(t, "/settings/planning/preferences", url.Values{
		"revision": {"2"}, "preparation": {"-2"}, "margin": {"15"}, "travel": {"45"}, "transport": {"transit"}, "origin": {"Home"}, csrfFormField: {token},
	})
	invalidBody := readResponse(t, invalid)
	closeBody(t, invalid.Body)
	if invalid.StatusCode != http.StatusBadRequest || !strings.Contains(invalidBody, `name="preparation" value="-2"`) || !strings.Contains(invalidBody, `ui-alert-warning" role="alert"`) {
		t.Fatalf("invalid preferences response status=%d did not retain input and render a validation alert", invalid.StatusCode)
	}
	h.repository.mu.Lock()
	h.repository.writeFailure = errors.New("synthetic storage failure")
	h.repository.mu.Unlock()
	failed := h.post(t, "/settings/planning/preferences", url.Values{
		"revision": {"2"}, "preparation": {"57"}, "margin": {"15"}, "travel": {"45"}, "transport": {"transit"}, "origin": {"Home"}, csrfFormField: {token},
	})
	failedBody := readResponse(t, failed)
	closeBody(t, failed.Body)
	if failed.StatusCode != http.StatusServiceUnavailable || !strings.Contains(failedBody, `name="preparation" value="57"`) || !strings.Contains(failedBody, `ui-alert-error" role="alert"`) {
		t.Fatalf("storage failure response status=%d did not retain input and render an error alert", failed.StatusCode)
	}
}

// Contract: Issue #53 / planning-routes-http.
// Why: Route edits must page through the complete list, detect stale writes, and require an explicit owner delete action.
// Risk: Hidden routes, stale replacement, or accidental deletion can make saved travel estimates unavailable or wrong.
func TestPlanningRoutesPaginateAndSupportExplicitHTTPCRUD(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	h.repository.seedRoutes(t, 21)
	body, page := h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	if page.StatusCode != http.StatusOK || strings.Count(body, "class=\"planning-route\"") != 20 {
		t.Fatalf("first route page status=%d rendered=%d; want 20", page.StatusCode, strings.Count(body, "class=\"planning-route\""))
	}
	next := regexp.MustCompile(`href="(/settings/planning\?after=[^"]+)"`).FindStringSubmatch(body)
	if len(next) != 2 {
		t.Fatal("first route page omitted its next-page link")
	}
	second, secondResponse := h.settingsPage(t, next[1])
	closeBody(t, secondResponse.Body)
	if secondResponse.StatusCode != http.StatusOK || strings.Count(second, "class=\"planning-route\"") != 1 {
		t.Fatalf("second route page status=%d rendered=%d; want 1", secondResponse.StatusCode, strings.Count(second, "class=\"planning-route\""))
	}

	h.repository.mu.Lock()
	h.repository.routes = make(map[uuid.UUID]planningdomain.Route)
	h.repository.mu.Unlock()
	body, page = h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	token := planningCSRFToken(t, body)
	create := h.post(t, "/settings/planning/routes", url.Values{
		"origin": {"Home <north>"}, "destination": {"Office & studio"}, "transport": {"walk"}, "travel": {"18"}, csrfFormField: {token},
	})
	closeBody(t, create.Body)
	if create.StatusCode != http.StatusSeeOther {
		t.Fatalf("route create status = %d, want 303", create.StatusCode)
	}

	h.repository.mu.Lock()
	var route planningdomain.Route
	for _, candidate := range h.repository.routes {
		if candidate.Values.OriginAlias == "Home <north>" {
			route = candidate
			break
		}
	}
	h.repository.mu.Unlock()
	if route.ID == uuid.Nil {
		t.Fatal("route create did not persist")
	}
	body, page = h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	if !strings.Contains(body, "Home &lt;north&gt;") || !strings.Contains(body, "Office &amp; studio") {
		t.Fatal("route aliases were not escaped in the settings page")
	}
	token = planningCSRFToken(t, body)
	routePath := "/settings/planning/routes/" + route.ID.String()
	stale := h.post(t, routePath, url.Values{
		"revision": {"0"}, "origin": {"New origin"}, "destination": {"Office"}, "transport": {"walk"}, "travel": {"22"}, csrfFormField: {token},
	})
	closeBody(t, stale.Body)
	if stale.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid route revision status = %d, want 400", stale.StatusCode)
	}
	conflict := h.post(t, routePath, url.Values{
		"revision": {"2"}, "origin": {"New origin"}, "destination": {"Office"}, "transport": {"walk"}, "travel": {"22"}, csrfFormField: {token},
	})
	conflictBody := readResponse(t, conflict)
	closeBody(t, conflict.Body)
	if conflict.StatusCode != http.StatusConflict || !strings.Contains(conflictBody, `name="origin" value="New origin"`) {
		t.Fatalf("stale route edit status=%d did not retain input", conflict.StatusCode)
	}
	update := h.post(t, routePath, url.Values{
		"revision": {"1"}, "origin": {"Home"}, "destination": {"Office"}, "transport": {"car"}, "travel": {"27"}, csrfFormField: {token},
	})
	closeBody(t, update.Body)
	if update.StatusCode != http.StatusSeeOther {
		t.Fatalf("route update status = %d, want 303", update.StatusCode)
	}
	deletePath := routePath + "/delete"
	missingConfirmation := h.post(t, deletePath, url.Values{"revision": {"2"}, csrfFormField: {token}})
	closeBody(t, missingConfirmation.Body)
	if missingConfirmation.StatusCode != http.StatusBadRequest {
		t.Fatalf("route delete without explicit confirmation status = %d, want 400", missingConfirmation.StatusCode)
	}
	deleted := h.post(t, deletePath, url.Values{"revision": {"2"}, "confirm": {"yes"}, csrfFormField: {token}})
	closeBody(t, deleted.Body)
	if deleted.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed route delete status = %d, want 303", deleted.StatusCode)
	}
	if _, err := planningapplication.NewPlanning(h.repository).GetRoute(context.Background(), route.ID); !errors.Is(err, planningdomain.ErrNotFound) {
		t.Fatal("confirmed HTTP route deletion did not remove the route")
	}

	h.repository.mu.Lock()
	h.repository.routeFailure = errors.New("synthetic storage failure")
	h.repository.mu.Unlock()
	failed := h.post(t, "/settings/planning/routes", url.Values{
		"origin": {"Keep <this>"}, "destination": {"Destination"}, "transport": {"walk"}, "travel": {"13"}, csrfFormField: {token},
	})
	failedBody := readResponse(t, failed)
	closeBody(t, failed.Body)
	if failed.StatusCode != http.StatusServiceUnavailable || !strings.Contains(failedBody, "Keep &lt;this&gt;") {
		t.Fatalf("route storage failure status=%d did not retain and escape input", failed.StatusCode)
	}
}

// Contract: Issue #53 / planning-settings-read-failure.
// Why: Unavailable reads must not look like empty or default personal settings.
// Risk: The owner may assume a saved route or value was deleted and replace it.
func TestPlanningSettingsReadFailureDoesNotInventEmptyState(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	h.repository.seedRoutes(t, 1)
	control, response := h.settingsPage(t, "/settings/planning")
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(control, `class="planning-route"`) {
		t.Fatal("control did not render the saved route")
	}
	token := planningCSRFToken(t, control)

	h.repository.mu.Lock()
	h.repository.readFailure = errors.New("synthetic unavailable read")
	h.repository.writeFailure = errors.New("synthetic unavailable write")
	h.repository.mu.Unlock()
	h.calendar.mu.Lock()
	h.calendar.failure = errors.New("synthetic unavailable calendar read")
	h.calendar.mu.Unlock()

	body, page := h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	if page.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("read failure status=%d, want 503", page.StatusCode)
	}
	sections := strings.Split(body, `<section class="planning-settings__section">`)
	if len(sections) != 4 {
		t.Fatalf("settings page has %d readable-area sections, want 3", len(sections)-1)
	}
	for i, section := range sections[1:] {
		if !strings.Contains(section, "読み込めませんでした") {
			t.Errorf("section %d did not report an unavailable read", i+1)
		}
	}
	if strings.Contains(body, `action="/settings/planning/preferences"`) ||
		strings.Contains(body, `action="/settings/planning/timezone"`) ||
		strings.Contains(body, "登録経路はありません。") ||
		strings.Contains(body, `class="planning-route"`) {
		t.Fatal("unavailable reads rendered defaults, an empty route state, or saved route rows")
	}

	failed := h.post(t, "/settings/planning/preferences", url.Values{
		"revision": {"7"}, "preparation": {"57"}, "margin": {"15"}, "travel": {"45"},
		"transport": {"transit"}, csrfFormField: {token},
	})
	failedBody := readResponse(t, failed)
	closeBody(t, failed.Body)
	if failed.StatusCode != http.StatusServiceUnavailable ||
		!strings.Contains(failedBody, `action="/settings/planning/preferences"`) ||
		!strings.Contains(failedBody, `name="preparation" value="57"`) ||
		!strings.Contains(failedBody, `name="revision" value="7"`) {
		t.Fatal("failed POST did not retain its input in the submitted preferences form")
	}
	if strings.Contains(failedBody, `action="/settings/planning/timezone"`) ||
		strings.Contains(failedBody, `name="timezone" value="UTC"`) ||
		strings.Contains(failedBody, "登録経路はありません。") {
		t.Fatal("failed POST presented an unreadable separate section as a stored default or empty state")
	}
}

// Why: Each settings repository can fail independently while the owner may still edit another readable section.
// Risk: Treating an unreadable section as empty or hiding unrelated saved values can cause accidental replacement or lost input.
func TestPlanningSettingsPartialReadFailuresKeepIndependentValuesAndSubmittedInput(t *testing.T) {
	for _, name := range []string{"preferences", "timezone", "routes"} {
		t.Run(name, func(t *testing.T) {
			h := newPlanningSettingsHarness(t)
			h.loginOwner(t)
			h.repository.seedRoutes(t, 1)
			syntheticFailure := errors.New("synthetic unavailable read")
			switch name {
			case "preferences":
				h.repository.mu.Lock()
				h.repository.preferencesReadFailure = syntheticFailure
				h.repository.writeFailure = syntheticFailure
				h.repository.mu.Unlock()
			case "timezone":
				h.calendar.mu.Lock()
				h.calendar.failure = syntheticFailure
				h.calendar.mu.Unlock()
			case "routes":
				h.repository.mu.Lock()
				h.repository.routesReadFailure = syntheticFailure
				h.repository.routeFailure = syntheticFailure
				h.repository.mu.Unlock()
			}

			body, page := h.settingsPage(t, "/settings/planning")
			closeBody(t, page.Body)
			if page.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("partial read failure status = %d, want 503", page.StatusCode)
			}
			warning := map[string]string{
				"preferences": "本人設定を読み込めませんでした。",
				"timezone":    "表示 timezone を読み込めませんでした。",
				"routes":      "登録経路を読み込めませんでした。",
			}[name]
			if !strings.Contains(body, warning) {
				t.Fatalf("page omitted %s read warning", name)
			}
			switch name {
			case "preferences":
				if strings.Contains(body, `action="/settings/planning/preferences"`) ||
					!strings.Contains(body, `name="timezone" value="UTC"`) || !strings.Contains(body, `class="planning-route"`) {
					t.Fatal("unreadable preferences appeared editable or hid readable timezone/routes")
				}
			case "timezone":
				if strings.Contains(body, `action="/settings/planning/timezone"`) ||
					!strings.Contains(body, `action="/settings/planning/preferences"`) || !strings.Contains(body, `class="planning-route"`) {
					t.Fatal("unreadable timezone appeared editable or hid readable preferences/routes")
				}
			case "routes":
				if strings.Contains(body, `class="planning-route"`) || strings.Contains(body, "登録経路はありません。") ||
					!strings.Contains(body, `action="/settings/planning/preferences"`) || !strings.Contains(body, `name="timezone" value="UTC"`) {
					t.Fatal("unreadable routes appeared empty or hid readable preferences/timezone")
				}
			}

			token := planningCSRFToken(t, body)
			var path string
			var values url.Values
			var retained string
			switch name {
			case "preferences":
				path = "/settings/planning/preferences"
				values = url.Values{"revision": {"1"}, "preparation": {"73"}, "margin": {"12"}, "travel": {"20"}, "transport": {"transit"}, "origin": {"Home"}, csrfFormField: {token}}
				retained = `name="preparation" value="73"`
			case "timezone":
				path = "/settings/planning/timezone"
				values = url.Values{"revision": {"1"}, "timezone": {"Asia/Tokyo"}, csrfFormField: {token}}
				retained = `name="timezone" value="Asia/Tokyo"`
			case "routes":
				path = "/settings/planning/routes"
				values = url.Values{"origin": {"Home"}, "destination": {"Office"}, "transport": {"walk"}, "travel": {"18"}, csrfFormField: {token}}
				retained = `name="origin" value="Home"`
			}
			failed := h.post(t, path, values)
			failedBody := readResponse(t, failed)
			closeBody(t, failed.Body)
			if failed.StatusCode != http.StatusServiceUnavailable || !strings.Contains(failedBody, retained) {
				t.Fatalf("failed %s submission status=%d did not retain %s", name, failed.StatusCode, retained)
			}
		})
	}
}

// Why: Each save action must identify its target, while destructive route deletion stays in a final, explicit section.
// Risk: Ambiguous save scope or a misplaced delete can change unrelated settings or hide a destructive action.
func TestPlanningSettingsSeparatesSaveScopesAndRouteDeletion(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	h.repository.seedRoutes(t, 1)
	body, page := h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("planning settings status = %d, want 200", page.StatusCode)
	}
	for _, text := range []string{
		"このフォームで保存する内容：準備時間・余裕時間・移動時間・移動手段・普段の出発地",
		"このフォームで保存する内容：表示 timezone のみ",
		"このフォームは表示 timezone だけを保存します。",
		"経路を追加すると、この1件だけが保存されます。alias は完全一致で照合します。",
		"経路の削除",
		"この経路の履歴もすべて削除され、戻せなくなります",
	} {
		if !strings.Contains(body, text) {
			t.Errorf("settings page omitted save-scope or deletion explanation %q", text)
		}
	}
	deleteSection := strings.Index(body, `<section class="planning-settings__destructive">`)
	if deleteSection < 0 || deleteSection != strings.LastIndex(body, "<section") {
		t.Fatal("route deletion was not placed in the final independent section")
	}
	if strings.Count(body, `action="/settings/planning/routes/`) < 2 ||
		!strings.Contains(body, `action="/settings/planning/routes"`) || !strings.Contains(body, `name="confirm" value="yes" required`) {
		t.Fatal("route add, update, and explicit deletion forms were not separately available")
	}
}

// Contract: Issue #53 / planning-display-timezone-without-source.
// Why: Display timezone is an owner preference and must be editable before Google is connected.
// Risk: Coupling it to a Calendar source can block setup or alter scheduler/source state unexpectedly.
func TestPlanningTimezoneSavesWithoutGoogleAndLeavesSourceStateUntouched(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	sourceID := uuid.New()
	cursor := uuid.New()
	h.calendar.mu.Lock()
	h.calendar.sourceRevisions[sourceID] = 7
	h.calendar.schedulerCursor = &cursor
	h.calendar.mu.Unlock()
	body, page := h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	token := planningCSRFToken(t, body)
	saved := h.post(t, "/settings/planning/timezone", url.Values{
		"revision": {"1"}, "timezone": {"Asia/Tokyo"}, csrfFormField: {token},
	})
	closeBody(t, saved.Body)
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("timezone save without a source status = %d, want 303", saved.StatusCode)
	}
	body, page = h.settingsPage(t, "/settings/planning")
	closeBody(t, page.Body)
	if !strings.Contains(body, `name="timezone" value="Asia/Tokyo"`) {
		t.Fatal("updated display timezone was not read back")
	}
	h.calendar.mu.Lock()
	unchangedSourceRevision := h.calendar.sourceRevisions[sourceID] == 7
	unchangedCursor := h.calendar.schedulerCursor != nil && *h.calendar.schedulerCursor == cursor
	updatedPreferences := h.calendar.preferences.DisplayTimezone == "Asia/Tokyo" && h.calendar.preferences.Revision == 2
	h.calendar.mu.Unlock()
	if !updatedPreferences || !unchangedSourceRevision || !unchangedCursor {
		t.Fatal("timezone save changed unrelated scheduler/source state or was not persisted")
	}
}
