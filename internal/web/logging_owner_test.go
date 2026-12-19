package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/google/uuid"
)

// accessRecord is what the client saw of one request. The log must say the
// same, so the expected log is derived from the responses, not typed in again.
type accessRecord struct {
	route         string
	status        int
	requestID     string
	authenticated bool
}

func seenOf(route string, response *http.Response, authenticated bool) accessRecord {
	return accessRecord{route: route, status: response.StatusCode, requestID: response.Header.Get("X-Request-ID"), authenticated: authenticated}
}

// requireAccessLines checks that every request left exactly one completion line
// with the ID the client received, the route and status it got, and ERROR for
// 5xx. skip is the number of earlier completion lines, such as a login, that
// the caller does not compare.
func requireAccessLines(t *testing.T, logs *logBuffer, skip int, seen []accessRecord) {
	t.Helper()
	completed := logs.events(t, "http.completed")
	if len(completed) != skip+len(seen) {
		t.Fatalf("%d completion lines for %d requests", len(completed), skip+len(seen))
	}
	for index, want := range seen {
		line := completed[skip+index]
		level := "INFO"
		if want.status >= 500 {
			level = "ERROR"
		}
		if line["request_id"] != want.requestID || line["route"] != want.route || line["status"] != float64(want.status) ||
			line["authenticated"] != want.authenticated || line["level"] != level {
			t.Errorf("completion line %d does not describe the %s request that answered %d: %v", index, want.route, want.status, line)
		}
	}
}

// finished reads the response to its end and closes it. The access line is
// written when the handler returns, which can be after the headers reach the
// client, so only the end of the body shows that the line exists.
func finished(t *testing.T, response *http.Response) {
	t.Helper()
	readResponse(t, response)
	closeBody(t, response.Body)
}

// captureStandardLogger routes the standard logger into a buffer, which must
// stay empty: anything written there bypasses the typed log.
func captureStandardLogger(t *testing.T) *logBuffer {
	t.Helper()
	standard := &logBuffer{}
	previous := log.Writer()
	log.SetOutput(standard)
	t.Cleanup(func() { log.SetOutput(previous) })
	return standard
}

// cookieValues returns the browser-side cookies the harness holds, by name.
func cookieValues(h *webHarness) map[string]string {
	values := map[string]string{}
	for _, cookie := range h.client.Jar.Cookies(&url.URL{Scheme: "https", Host: strings.TrimPrefix(h.app.URL, "https://"), Path: "/"}) {
		values["cookie "+cookie.Name] = cookie.Value
	}
	return values
}

// Contract: logging-spec §9.2 / HTTP and OIDC inputs, §9.3 / 409 and 5xx.
// Why: A signed-in owner's login values and saved thoughts reach handlers only after the OIDC exchange, which no unauthenticated request exercises, and each outcome (success, conflict, storage failure) must still leave one access line.
// Risk: Logging the code, state, nonce, verifier, ID token, session or CSRF value, subject, a saved thought, or a storage error would disclose a credential or the owner's private text, and a missing line would hide a failed save.
func TestOwnerLoginAndCaptureRequestsLogTheirOutcomeButNotTheirValues(t *testing.T) {
	const (
		markerCode    = "marker-oidc-code-4d2a"
		markerBody    = "marker-capture-body-91c7"
		markerOther   = "marker-capture-conflicting-body-5e0b"
		markerFailing = "marker-capture-unsaved-body-0f63"
		markerStorage = "marker-storage-failure-37ab"
	)
	h := newWebHarness(t, nil, nil)
	standard := captureStandardLogger(t)
	var seen []accessRecord

	authorization, start := h.beginLogin(t)
	seen = append(seen, seenOf("GET /login", start, false))
	finished(t, start)
	state, nonce := authorization.Get("state"), authorization.Get("nonce")
	callback, err := h.client.Get(h.app.URL + "/auth/callback?" + url.Values{"state": {state}, "code": {markerCode}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	finished(t, callback)
	seen = append(seen, seenOf("GET /auth/callback", callback, true))

	page, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal(err)
	}
	id, token := captureFormFields(t, readResponse(t, page))
	closeBody(t, page.Body)
	seen = append(seen, seenOf("GET /captures", page, true))

	save := func(captureID, body string) {
		t.Helper()
		response := h.postForm(t, url.Values{"id": {captureID}, "body": {body}, csrfFormField: {token}})
		finished(t, response)
		seen = append(seen, seenOf("POST /captures", response, true))
	}
	save(id, markerBody)
	save(id, markerOther) // the same send key with another body: a conflict
	h.repo.mu.Lock()
	h.repo.failure = errors.New(markerStorage)
	h.repo.mu.Unlock()
	save(uuid.NewString(), markerFailing)

	var statuses []int
	for _, record := range seen {
		statuses = append(statuses, record.status)
	}
	wantStatuses := []int{http.StatusFound, http.StatusSeeOther, http.StatusOK, http.StatusSeeOther, http.StatusConflict, http.StatusServiceUnavailable}
	if !slices.Equal(statuses, wantStatuses) {
		t.Fatalf("statuses = %v, want %v", statuses, wantStatuses)
	}
	requireAccessLines(t, h.logs, 0, seen)
	started, completed := h.logs.events(t, "auth.started"), h.logs.events(t, "auth.completed")
	if len(started) != 1 || len(completed) != 1 || completed[0]["reason"] != "success" {
		t.Errorf("login was reported as %v then %v, want one start and one success", started, completed)
	}

	h.idp.mu.Lock()
	secrets := map[string]string{
		"authorization code": markerCode, "state": state, "nonce": nonce, "PKCE verifier": h.idp.codeVerifier,
		"ID token": h.idp.idToken, "access token": "test-access-token", "owner subject": "owner-subject",
		"CSRF token": token, "saved thought": markerBody, "conflicting thought": markerOther, "unsaved thought": markerFailing,
		"storage error": markerStorage, "OIDC client secret": "synthetic-client-secret",
	}
	h.idp.mu.Unlock()
	for name, value := range cookieValues(h) {
		secrets[name] = value
	}
	h.logs.requireNoSecrets(t, secrets)
	if standard.text() != "" {
		t.Fatal("the standard logger received output")
	}
}

// Contract: logging-spec §5.1 / OIDC exchange_failed, §9.2 / provider error text.
// Why: A provider that refuses the code answers with free text that the OAuth library folds into its error, so the rejection must be reported by its reason alone while the public response stays the fixed text.
// Risk: Printing the library error, in the log, the standard logger, or the response, would put provider-controlled text and the values sent to it in front of whoever reads them.
func TestRejectedCodeExchangeIsReportedWithoutTheProvidersText(t *testing.T) {
	const (
		markerCode     = "marker-oidc-code-81be"
		markerProvider = "marker-provider-description-2c90"
	)
	h := newWebHarness(t, nil, nil)
	standard := captureStandardLogger(t)
	h.idp.mu.Lock()
	h.idp.exchangeError = markerProvider
	h.idp.mu.Unlock()

	authorization, start := h.beginLogin(t)
	finished(t, start)
	state, nonce := authorization.Get("state"), authorization.Get("nonce")
	response, err := h.client.Get(h.app.URL + "/auth/callback?" + url.Values{"state": {state}, "code": {markerCode}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusUnauthorized || strings.Contains(body, markerProvider) {
		t.Fatalf("callback answered %d; want 401 without the provider's text", response.StatusCode)
	}

	completed := h.logs.events(t, "auth.completed")
	if len(completed) != 1 || completed[0]["reason"] != "exchange_failed" || completed[0]["level"] != "WARN" {
		t.Fatalf("the refused exchange was reported as %v, want one WARN with reason exchange_failed", completed)
	}
	h.idp.mu.Lock()
	secrets := map[string]string{
		"provider text": markerProvider, "authorization code": markerCode, "state": state, "nonce": nonce,
		"PKCE verifier": h.idp.codeVerifier, "OIDC client secret": "synthetic-client-secret",
	}
	h.idp.mu.Unlock()
	for name, value := range cookieValues(h) {
		secrets[name] = value
	}
	h.logs.requireNoSecrets(t, secrets)
	if standard.text() != "" {
		t.Fatal("the standard logger received output")
	}
}

// Contract: logging-spec §9.2 / planning inputs, §9.3 / 409 and 5xx.
// Why: Aliases, routes, time zones, and the Calendar IDs in a screen's query are the owner's own settings and reach the log's boundary on every settings request, and a conflict or storage failure on them must still be one access line.
// Risk: Logging a form value, a query, a stored event's title or place, or a storage error would write the owner's places and schedule into the log, and a missing line would hide a failed save.
func TestPlanningRequestsLogTheirOutcomeButNotAliasesOrCalendarValues(t *testing.T) {
	const (
		markerHome    = "marker-alias-home-6b1d"
		markerStale   = "marker-alias-stale-17f4"
		markerOrigin  = "marker-route-origin-a3c8"
		markerDest    = "marker-route-destination-52de"
		markerFailing = "marker-route-unsaved-9e01"
		markerZone    = "marker/Zone-4b7a"
		markerPlace   = "marker-event-place-c6d3"
		markerSummary = "marker-event-summary-08aa"
		markerStorage = "marker-planning-storage-failure-e5f2"
	)
	h := newPlanningSettingsHarness(t)
	standard := captureStandardLogger(t)
	h.loginOwner(t)
	const loginLines = 2 // GET /login and GET /auth/callback, compared by the OIDC tests

	key := h.seedOccurrence(markerPlace)
	h.changeOccurrence(key, func(occurrence *calendardomain.Occurrence) {
		summary := markerSummary
		occurrence.Summary = &summary
	})

	var seen []accessRecord
	get := func(route, path string) string {
		t.Helper()
		body, response := h.settingsPage(t, path)
		closeBody(t, response.Body)
		seen = append(seen, seenOf(route, response, true))
		return body
	}
	post := func(route, path string, values url.Values) {
		t.Helper()
		response := h.post(t, path, values)
		finished(t, response)
		seen = append(seen, seenOf(route, response, true))
	}

	get("GET /calendar", "/calendar")
	get("GET /calendar/override", overrideURL("/calendar/override", key))
	token := planningCSRFToken(t, get("GET /settings/planning", "/settings/planning"))
	post("POST /settings/planning/preferences", "/settings/planning/preferences", url.Values{
		"revision": {"1"}, "preparation": {"0"}, "margin": {""}, "travel": {"45"}, "transport": {"transit"}, "origin": {markerHome}, csrfFormField: {token},
	})
	post("POST /settings/planning/preferences", "/settings/planning/preferences", url.Values{ // revision 1 is now stale: 409
		"revision": {"1"}, "preparation": {"12"}, "margin": {"15"}, "travel": {"45"}, "transport": {"transit"}, "origin": {markerStale}, csrfFormField: {token},
	})
	post("POST /settings/planning/timezone", "/settings/planning/timezone", url.Values{"revision": {"1"}, "timezone": {markerZone}, csrfFormField: {token}})
	post("POST /settings/planning/routes", "/settings/planning/routes", url.Values{
		"origin": {markerOrigin}, "destination": {markerDest}, "transport": {"walk"}, "travel": {"18"}, csrfFormField: {token},
	})
	h.repository.mu.Lock()
	h.repository.routeFailure = errors.New(markerStorage)
	h.repository.mu.Unlock()
	post("POST /settings/planning/routes", "/settings/planning/routes", url.Values{
		"origin": {markerFailing}, "destination": {markerDest}, "transport": {"walk"}, "travel": {"13"}, csrfFormField: {token},
	})

	answered := map[int]bool{}
	for _, record := range seen {
		answered[record.status] = true
	}
	for _, status := range []int{http.StatusOK, http.StatusSeeOther, http.StatusConflict, http.StatusBadRequest, http.StatusServiceUnavailable} {
		if !answered[status] {
			t.Fatalf("no request answered %d, so the sequence no longer exercises that outcome", status)
		}
	}
	requireAccessLines(t, h.logs, loginLines, seen)

	secrets := map[string]string{
		"home alias": markerHome, "stale alias": markerStale, "route origin": markerOrigin, "route destination": markerDest,
		"unsaved route": markerFailing, "time zone": markerZone, "event place": markerPlace, "event title": markerSummary,
		"storage error": markerStorage, "CSRF token": token, "source ID": key.SourceID.String(),
		"calendar ID": key.CalendarID, "occurrence ID": key.OccurrenceID,
	}
	for name, value := range cookieValues(h.webHarness) {
		secrets[name] = value
	}
	h.logs.requireNoSecrets(t, secrets)
	if standard.text() != "" {
		t.Fatal("the standard logger received output")
	}
}
