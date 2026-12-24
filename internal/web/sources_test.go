package web

import (
	"context"
	"fmt"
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
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

type sourceWebRepository struct {
	mu          sync.Mutex
	sources     map[sourcedomain.ID]sourcedomain.Source
	credentials map[sourcedomain.ID]sourcedomain.Credential
}

func newSourceWebRepository() *sourceWebRepository {
	return &sourceWebRepository{sources: make(map[sourcedomain.ID]sourcedomain.Source), credentials: make(map[sourcedomain.ID]sourcedomain.Credential)}
}

func (r *sourceWebRepository) CreateSource(_ context.Context, source sourcedomain.Source) (sourcedomain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sources[source.ID]; exists {
		return sourcedomain.Source{}, sourcedomain.ErrConflict
	}
	now := time.Now().UTC()
	source.CreatedAt, source.UpdatedAt = now, now
	r.sources[source.ID] = source
	return source, nil
}

func (r *sourceWebRepository) ListSources(_ context.Context, after *sourcedomain.ID, limit int) ([]sourcedomain.Source, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]sourcedomain.ID, 0, len(r.sources))
	for id := range r.sources {
		if after == nil || uuid.UUID(id).String() > uuid.UUID(*after).String() {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return uuid.UUID(ids[i]).String() < uuid.UUID(ids[j]).String() })
	hasMore := len(ids) > limit
	if hasMore {
		ids = ids[:limit]
	}
	sources := make([]sourcedomain.Source, 0, len(ids))
	for _, id := range ids {
		sources = append(sources, r.sources[id])
	}
	return sources, hasMore, nil
}

func (r *sourceWebRepository) GetSource(_ context.Context, id sourcedomain.ID) (sourcedomain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.Source{}, sourcedomain.ErrNotFound
	}
	return source, nil
}

func (r *sourceWebRepository) CompleteConnection(_ context.Context, id sourcedomain.ID, revision, epoch int64, accountKey string, credential sourcedomain.Credential) (sourcedomain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.Source{}, sourcedomain.ErrNotFound
	}
	if source.Revision != revision || source.AuthEpoch != epoch || source.Enabled {
		return sourcedomain.Source{}, sourcedomain.ErrConflict
	}
	for otherID, other := range r.sources {
		if otherID != id && other.Kind == source.Kind && other.AccountKey != nil && *other.AccountKey == accountKey {
			return sourcedomain.Source{}, sourcedomain.ErrConflict
		}
	}
	source.Connection, source.Enabled, source.AccountKey = sourcedomain.ConnectionConnected, false, &accountKey
	source.Revision++
	source.AuthEpoch++
	source.UpdatedAt = time.Now().UTC()
	credential.AuthEpoch = source.AuthEpoch
	credential.UpdatedAt = source.UpdatedAt
	r.sources[id], r.credentials[id] = source, credential
	return source, nil
}

func (r *sourceWebRepository) PauseSource(_ context.Context, id sourcedomain.ID, revision int64) (sourcedomain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.Source{}, sourcedomain.ErrNotFound
	}
	if source.Revision != revision || (source.Connection != sourcedomain.ConnectionConnected && source.Connection != sourcedomain.ConnectionReauth) {
		return sourcedomain.Source{}, sourcedomain.ErrConflict
	}
	source.Enabled = false
	source.Revision++
	source.UpdatedAt = time.Now().UTC()
	r.sources[id] = source
	return source, nil
}

func (r *sourceWebRepository) ResumeSource(_ context.Context, id sourcedomain.ID, revision int64) (sourcedomain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.Source{}, sourcedomain.ErrNotFound
	}
	if source.Revision != revision || source.Connection != sourcedomain.ConnectionConnected || source.Enabled {
		return sourcedomain.Source{}, sourcedomain.ErrConflict
	}
	source.Enabled = true
	source.Revision++
	source.UpdatedAt = time.Now().UTC()
	r.sources[id] = source
	return source, nil
}

func (r *sourceWebRepository) DisconnectSource(_ context.Context, id sourcedomain.ID, revision int64) (sourcedomain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.Source{}, sourcedomain.ErrNotFound
	}
	if source.Revision != revision || source.Connection == sourcedomain.ConnectionDisconnected {
		return sourcedomain.Source{}, sourcedomain.ErrConflict
	}
	source.Connection, source.Enabled = sourcedomain.ConnectionDisconnected, false
	source.Revision++
	source.AuthEpoch++
	source.UpdatedAt = time.Now().UTC()
	r.sources[id] = source
	delete(r.credentials, id)
	return source, nil
}

func (r *sourceWebRepository) SaveCredential(_ context.Context, credential sourcedomain.Credential) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[credential.SourceID]
	if !exists || source.Connection != sourcedomain.ConnectionConnected || source.AuthEpoch != credential.AuthEpoch {
		return sourcedomain.ErrConflict
	}
	if _, exists := r.credentials[credential.SourceID]; !exists {
		return sourcedomain.ErrConflict
	}
	credential.UpdatedAt = time.Now().UTC()
	r.credentials[credential.SourceID] = credential
	return nil
}

func (r *sourceWebRepository) GetCredential(_ context.Context, id sourcedomain.ID) (sourcedomain.Credential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	credential, exists := r.credentials[id]
	source := r.sources[id]
	if !exists || source.Connection != sourcedomain.ConnectionConnected || credential.AuthEpoch != source.AuthEpoch {
		return sourcedomain.Credential{}, sourcedomain.ErrNotFound
	}
	return credential, nil
}

func (r *sourceWebRepository) DeleteSourceAtRevision(_ context.Context, id sourcedomain.ID, revision int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.ErrNotFound
	}
	if source.Revision != revision {
		return sourcedomain.ErrConflict
	}
	delete(r.sources, id)
	delete(r.credentials, id)
	return nil
}

func (r *sourceWebRepository) MarkReauthRequired(_ context.Context, id sourcedomain.ID, authEpoch int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	source, exists := r.sources[id]
	if !exists {
		return sourcedomain.ErrNotFound
	}
	if source.AuthEpoch != authEpoch || source.Connection != sourcedomain.ConnectionConnected {
		return sourcedomain.ErrConflict
	}
	source.Connection = sourcedomain.ConnectionReauth
	source.Revision++
	source.UpdatedAt = time.Now().UTC()
	r.sources[id] = source
	return nil
}

type sourceWebOAuth struct {
	mu              sync.Mutex
	exchangeCalls   int
	code            string
	verifier        string
	accountKey      string
	exchangeStarted chan struct{}
	exchangeRelease chan struct{}
	exchangeErr     error
	tokens          *sourceapplication.OAuthTokens
	calendarErr     error
}

func (o *sourceWebOAuth) AuthorizationURL(state, verifier string) string {
	query := url.Values{
		"state":                 {state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
	}
	return "https://accounts.google.com/o/oauth2/v2/auth?" + query.Encode()
}

func (o *sourceWebOAuth) Exchange(_ context.Context, code, verifier string) (sourceapplication.OAuthTokens, error) {
	o.mu.Lock()
	o.exchangeCalls++
	o.code, o.verifier = code, verifier
	started, release := o.exchangeStarted, o.exchangeRelease
	exchangeErr, tokens := o.exchangeErr, o.tokens
	o.mu.Unlock()
	if started != nil {
		started <- struct{}{}
		<-release
	}
	if exchangeErr != nil {
		return sourceapplication.OAuthTokens{}, exchangeErr
	}
	if tokens != nil {
		return *tokens, nil
	}
	return sourceapplication.OAuthTokens{
		AccessToken: "synthetic-access-token", RefreshToken: "synthetic-refresh-token",
		Scopes: []string{sourceapplication.GoogleCalendarScope},
	}, nil
}

func (o *sourceWebOAuth) PrimaryCalendar(context.Context, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.calendarErr != nil {
		return "", o.calendarErr
	}
	return o.accountKey, nil
}

func (o *sourceWebOAuth) Refresh(context.Context, string) (sourceapplication.OAuthTokens, error) {
	return sourceapplication.OAuthTokens{AccessToken: "synthetic-access-token"}, nil
}

func (o *sourceWebOAuth) exchanges() (int, string, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.exchangeCalls, o.code, o.verifier
}

type sourceWebHarness struct {
	*webHarness
	sourceRepo   *sourceWebRepository
	oauth        *sourceWebOAuth
	calendarRepo *calendarScreenTestRepository
}

func newSourceWebHarness(t *testing.T) *sourceWebHarness {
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
	sourceRepo := newSourceWebRepository()
	oauth := &sourceWebOAuth{accountKey: "synthetic-primary-calendar"}
	keyring, err := sourcedomain.NewKeyring("calendar-test", map[string][32]byte{"calendar-test": {1}})
	if err != nil {
		t.Fatal("create synthetic Google token keyring")
	}
	connections, err := sourceapplication.NewConnections(sourceRepo, oauth, keyring)
	if err != nil {
		t.Fatal("create Google source connections")
	}
	calendarRepo := newCalendarScreenTestRepository(clock.Now())
	calendarScreens, err := sourceapplication.NewCalendarScreens(calendarRepo)
	if err != nil {
		t.Fatal("create calendar screens")
	}
	captureRepo := newMemoryRepository()
	logs := &logBuffer{}
	planner := planningapplication.NewCalendarPlanner(overviewSnapshots{calendarRepo})
	handler := newHandlerWithSettings(diagnostics.New(logs, diagnostics.LevelDebug), cfg, captureRepo, provider, newSessionManager(memstore.New()), clock, nil, planner, connections, calendarScreens)
	app := httptest.NewTLSServer(handler)
	t.Cleanup(app.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := app.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &sourceWebHarness{
		webHarness: &webHarness{app: app, idp: idp, client: client, clock: clock, repo: captureRepo, logs: logs},
		sourceRepo: sourceRepo, oauth: oauth, calendarRepo: calendarRepo,
	}
}

func (h *sourceWebHarness) sourceCSRF(t *testing.T) string {
	t.Helper()
	response, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal(err)
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("source page status = %d, want 200", response.StatusCode)
	}
	match := regexp.MustCompile(`name="gorilla\.csrf\.Token" value="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("source page did not contain a CSRF token")
	}
	return match[1]
}

// Contract: The source page names connection, import, and the next operation separately.
// Why: A stopped or disconnected source must not look like the same state or action.
// Risk: Confusing connection and import state can offer resume before setup or hide the reconnection action.
func TestSourceListShowsIndependentStatesAndNextOperation(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)

	connectedCalendarSource(t, h, "取込中のソース")
	paused := connectedCalendarSource(t, h, "再開できるソース")
	paused.Enabled = false
	setup := connectedCalendarSource(t, h, "設定待ちのソース")
	setup.Enabled = false
	reauth := connectedCalendarSource(t, h, "再同意が必要なソース")
	reauth.Connection = sourcedomain.ConnectionReauth
	reauth.Enabled = false
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[paused.ID] = paused
	h.sourceRepo.sources[setup.ID] = setup
	h.sourceRepo.sources[reauth.ID] = reauth
	disconnected, err := sourcedomain.NewGoogleCalendarSource(sourcedomain.ID(uuid.New()), "未接続のソース")
	if err != nil {
		h.sourceRepo.mu.Unlock()
		t.Fatal("create disconnected source fixture")
	}
	disconnected.Connection = sourcedomain.ConnectionDisconnected
	h.sourceRepo.sources[disconnected.ID] = disconnected
	h.sourceRepo.mu.Unlock()
	h.calendarRepo.setCalendars(uuid.UUID(paused.ID), []calendardomain.Calendar{{
		SourceID: uuid.UUID(paused.ID), ID: "primary", Selected: true,
	}}, paused.Revision)
	h.calendarRepo.mu.Lock()
	h.calendarRepo.preferences.Revision++
	h.calendarRepo.mu.Unlock()

	response, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal("load source settings")
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("source settings status = %d, want 200", response.StatusCode)
	}
	listHeading := strings.Index(body, "登録済みの予定ソース")
	addHeading := strings.Index(body, "Google Calendar を追加")
	if listHeading < 0 || addHeading <= listHeading {
		t.Fatalf("fresh source HTML heading order = list %d, add %d; want list before add", listHeading, addHeading)
	}
	for _, text := range []string{
		"接続済み", "未接続", "再同意が必要", "取込有効", "取込停止中", "次の操作",
		"Google に再同意して接続を更新します。", "対象 Calendar と表示 timezone を設定します。",
		"予定の取込を開始できます。", "Google Calendar に接続します。",
	} {
		if !strings.Contains(body, text) {
			t.Errorf("source settings page does not explain %q", text)
		}
	}
	if !strings.Contains(body, `action="/settings/sources/`+uuid.UUID(paused.ID).String()+`/resume"`) {
		t.Error("a connected source ready to resume has no import action")
	}
	if !strings.Contains(body, `href="/settings/sources/`+uuid.UUID(setup.ID).String()+`/calendars"`) {
		t.Error("a source waiting for Calendar setup has no settings action")
	}
	if strings.Contains(body, `href="/settings/sources/`+uuid.UUID(disconnected.ID).String()+`/calendars"`) {
		t.Error("a disconnected source offers Calendar settings before reconnection")
	}
}

func (h *sourceWebHarness) post(t *testing.T, path string, values url.Values) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, h.app.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", h.app.URL)
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func (h *sourceWebHarness) addSource(t *testing.T) (sourcedomain.Source, url.Values) {
	t.Helper()
	response := h.post(t, "/settings/sources/google", url.Values{
		"label": {"Synthetic calendar"}, csrfFormField: {h.sourceCSRF(t)},
	})
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("add source status = %d, want redirect", response.StatusCode)
	}
	redirect, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal("parse Google authorization redirect")
	}
	query := redirect.Query()
	if redirect.Scheme != "https" || redirect.Host != "accounts.google.com" || query.Get("state") == "" {
		t.Fatal("source creation did not redirect to the fixed Google authorization endpoint")
	}
	h.sourceRepo.mu.Lock()
	defer h.sourceRepo.mu.Unlock()
	for _, source := range h.sourceRepo.sources {
		return source, query
	}
	t.Fatal("source creation did not persist the pending source")
	return sourcedomain.Source{}, nil
}

func callbackURL(base string, query url.Values) string {
	return base + "/settings/sources/google/callback?" + query.Encode()
}

// Contract: A Google callback only exchanges a code in the initiating owner session with its own state and PKCE verifier.
// Why: A callback from another session or a replay must not attach a Google account to the owner.
// Risk: State or verifier reuse can bind a stolen authorization code to the wrong browser session.
func TestGoogleCallbackRequiresInitiatingSessionAndConsumesStateOnce(t *testing.T) {
	h := newSourceWebHarness(t)
	unauthenticated, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, unauthenticated.Body)
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated source page status = %d, want 401", unauthenticated.StatusCode)
	}
	closeBody(t, h.login(t).Body)
	forged := h.post(t, "/settings/sources/google", url.Values{"label": {"Synthetic calendar"}})
	closeBody(t, forged.Body)
	if forged.StatusCode != http.StatusForbidden {
		t.Fatalf("source creation without CSRF status = %d, want 403", forged.StatusCode)
	}
	h.sourceRepo.mu.Lock()
	before := len(h.sourceRepo.sources)
	h.sourceRepo.mu.Unlock()
	if before != 0 {
		t.Fatal("source creation without CSRF changed persisted state")
	}

	source, authorization := h.addSource(t)
	state := authorization.Get("state")
	otherJar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	otherClient := h.app.Client()
	otherClient.Jar = otherJar
	otherClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	other := *h.webHarness
	other.client = otherClient
	closeBody(t, other.login(t).Body)
	response, err := other.client.Get(callbackURL(h.app.URL, url.Values{"state": {state}, "code": {"synthetic-code"}}))
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback from another owner session status = %d, want 400", response.StatusCode)
	}
	if calls, _, _ := h.oauth.exchanges(); calls != 0 {
		t.Fatal("callback from another session reached the token exchange")
	}

	duplicate := "state=" + url.QueryEscape(state) + "&state=" + url.QueryEscape(state) + "&code=synthetic-code"
	response, err = h.client.Get(h.app.URL + "/settings/sources/google/callback?" + duplicate)
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback with duplicate state status = %d, want 400", response.StatusCode)
	}
	if calls, _, _ := h.oauth.exchanges(); calls != 0 {
		t.Fatal("callback with duplicate state reached the token exchange")
	}
	if _, err := h.sourceRepo.GetSource(context.Background(), source.ID); err != nil {
		t.Fatal("rejected callback changed the pending source")
	}

	connection := "/settings/sources/" + uuid.UUID(source.ID).String() + "/connect"
	started := h.post(t, connection, url.Values{"revision": {"1"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, started.Body)
	if started.StatusCode != http.StatusSeeOther {
		t.Fatalf("reconnect start status = %d, want redirect", started.StatusCode)
	}
	redirect, err := url.Parse(started.Header.Get("Location"))
	if err != nil {
		t.Fatal("parse reconnect authorization URL")
	}
	wrongState := redirect.Query().Get("state") + "-wrong"
	response, err = h.client.Get(callbackURL(h.app.URL, url.Values{"state": {wrongState}, "code": {"synthetic-code"}}))
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback with wrong state status = %d, want 400", response.StatusCode)
	}
	if calls, _, _ := h.oauth.exchanges(); calls != 0 {
		t.Fatal("callback with wrong state reached the token exchange")
	}

	started = h.post(t, connection, url.Values{"revision": {"1"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, started.Body)
	if started.StatusCode != http.StatusSeeOther {
		t.Fatalf("second reconnect start status = %d, want redirect", started.StatusCode)
	}
	redirect, err = url.Parse(started.Header.Get("Location"))
	if err != nil {
		t.Fatal("parse expiring authorization URL")
	}
	expired := url.Values{"state": {redirect.Query().Get("state")}, "code": {"synthetic-code"}}
	h.clock.Advance(googlePendingLifetime)
	response, err = h.client.Get(callbackURL(h.app.URL, expired))
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("expired callback status = %d, want 400", response.StatusCode)
	}
	if calls, _, _ := h.oauth.exchanges(); calls != 0 {
		t.Fatal("expired callback reached the token exchange")
	}
}

// Contract: logout cannot race a pending source callback and restore its authenticated session.
// Why: A callback must finish its SCS session save before logout destroys that session.
// Risk: A concurrent callback save could otherwise resurrect a session after the owner logs out.
func TestGoogleCallbackSerializesWithLogout(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	_, authorization := h.addSource(t)
	logoutCSRF := h.sourceCSRF(t)
	h.oauth.mu.Lock()
	h.oauth.exchangeStarted = make(chan struct{}, 1)
	h.oauth.exchangeRelease = make(chan struct{})
	exchangeStarted, exchangeRelease := h.oauth.exchangeStarted, h.oauth.exchangeRelease
	h.oauth.mu.Unlock()
	var releaseOnce sync.Once
	releaseExchange := func() { releaseOnce.Do(func() { close(exchangeRelease) }) }
	defer releaseExchange()

	type responseResult struct {
		response *http.Response
		err      error
	}
	callbackResult := make(chan responseResult, 1)
	callback := callbackURL(h.app.URL, url.Values{"state": {authorization.Get("state")}, "code": {"synthetic-code"}})
	go func() {
		response, err := h.client.Get(callback)
		callbackResult <- responseResult{response: response, err: err}
	}()
	select {
	case <-exchangeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Google callback did not reach the synthetic token exchange")
	}

	request, err := http.NewRequest(http.MethodPost, h.app.URL+"/logout", strings.NewReader(url.Values{csrfFormField: {logoutCSRF}}.Encode()))
	if err != nil {
		t.Fatal("create logout request")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", h.app.URL)
	logoutResult := make(chan responseResult, 1)
	go func() {
		response, err := h.client.Do(request)
		logoutResult <- responseResult{response: response, err: err}
	}()
	select {
	case result := <-logoutResult:
		releaseExchange()
		if result.response != nil {
			closeBody(t, result.response.Body)
		}
		t.Fatal("logout completed before the in-flight callback saved its session")
	case <-time.After(100 * time.Millisecond):
	}
	releaseExchange()
	callbackResponse := <-callbackResult
	if callbackResponse.err != nil {
		t.Fatal("complete synthetic Google callback")
	}
	closeBody(t, callbackResponse.response.Body)
	if callbackResponse.response.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback response status = %d, want redirect", callbackResponse.response.StatusCode)
	}
	logoutResponse := <-logoutResult
	if logoutResponse.err != nil {
		t.Fatal("complete logout after callback")
	}
	closeBody(t, logoutResponse.response.Body)
	if logoutResponse.response.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout response status = %d, want redirect", logoutResponse.response.StatusCode)
	}
	response, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal("request captures after logout")
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatal("Google callback restored the owner session after logout")
	}
}

// Contract: the source settings page cannot save a stale session while a Google callback is pending.
// Why: The page consumes a flash message from the same session that holds one-time OAuth state.
// Risk: A stale session save can restore an already-consumed callback or undo a concurrent session transition.
func TestSourceListSerializesWithGoogleCallback(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	_, authorization := h.addSource(t)
	h.oauth.mu.Lock()
	h.oauth.exchangeStarted = make(chan struct{}, 1)
	h.oauth.exchangeRelease = make(chan struct{})
	exchangeStarted, exchangeRelease := h.oauth.exchangeStarted, h.oauth.exchangeRelease
	h.oauth.mu.Unlock()
	var releaseOnce sync.Once
	releaseExchange := func() { releaseOnce.Do(func() { close(exchangeRelease) }) }
	defer releaseExchange()

	type responseResult struct {
		response *http.Response
		err      error
	}
	callbackResult := make(chan responseResult, 1)
	callback := callbackURL(h.app.URL, url.Values{"state": {authorization.Get("state")}, "code": {"synthetic-code"}})
	go func() {
		response, err := h.client.Get(callback)
		callbackResult <- responseResult{response: response, err: err}
	}()
	select {
	case <-exchangeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Google callback did not reach the synthetic token exchange")
	}

	sourceListResult := make(chan responseResult, 1)
	go func() {
		response, err := h.client.Get(h.app.URL + "/settings/sources")
		sourceListResult <- responseResult{response: response, err: err}
	}()
	select {
	case result := <-sourceListResult:
		if result.response != nil {
			closeBody(t, result.response.Body)
		}
		t.Fatal("source settings page completed before the callback saved its session")
	case <-time.After(100 * time.Millisecond):
	}
	releaseExchange()
	callbackResponse := <-callbackResult
	if callbackResponse.err != nil {
		t.Fatal("complete synthetic Google callback")
	}
	closeBody(t, callbackResponse.response.Body)
	if callbackResponse.response.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback status = %d, want redirect", callbackResponse.response.StatusCode)
	}
	sourceListResponse := <-sourceListResult
	if sourceListResponse.err != nil {
		t.Fatal("load source settings after callback")
	}
	closeBody(t, sourceListResponse.response.Body)
	if sourceListResponse.response.StatusCode != http.StatusOK {
		t.Fatalf("source settings status = %d, want 200", sourceListResponse.response.StatusCode)
	}
}

// Contract: A valid Google callback saves an encrypted credential, stays separate from OIDC, and cannot be replayed.
// Why: Source authorization must not become sign-in, and the browser must consume its pending approval once.
// Risk: Reusing OIDC state or accepting a replay could authorize a source without the owner's current consent.
func TestGoogleCallbackUsesSeparatePKCEAndRejectsReplay(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	h.idp.mu.Lock()
	oidcState := h.idp.authorization.Get("state")
	h.idp.mu.Unlock()
	source, authorization := h.addSource(t)
	state := authorization.Get("state")
	if state == oidcState {
		t.Fatal("Google callback reused the OIDC state")
	}
	if authorization.Get("code_challenge_method") != "S256" || authorization.Get("code_challenge") == "" {
		t.Fatal("Google authorization did not use an independent S256 challenge")
	}
	response, err := h.client.Get(callbackURL(h.app.URL, url.Values{"state": {state}, "code": {"synthetic-code"}}))
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/settings/sources" ||
		response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("successful callback response status=%d location=%q", response.StatusCode, response.Header.Get("Location"))
	}
	sourcePage, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal("load source page after a successful callback")
	}
	sourcePageBody := readResponse(t, sourcePage)
	closeBody(t, sourcePage.Body)
	if !strings.Contains(sourcePageBody, `ui-alert-success" role="status"`) || !strings.Contains(sourcePageBody, "Google Calendar を接続しました") {
		t.Fatal("a successful Google callback did not render its flash as a status")
	}
	calls, code, verifier := h.oauth.exchanges()
	if calls != 1 || code != "synthetic-code" || oauth2.S256ChallengeFromVerifier(verifier) != authorization.Get("code_challenge") {
		t.Fatal("Google token exchange did not use the one-time code and matching verifier")
	}
	connected, err := h.sourceRepo.GetSource(context.Background(), source.ID)
	if err != nil || connected.Connection != sourcedomain.ConnectionConnected || connected.Enabled {
		t.Fatal("Google callback did not leave the source connected but paused")
	}
	credential, err := h.sourceRepo.GetCredential(context.Background(), source.ID)
	if err != nil {
		t.Fatal("Google callback did not save a credential")
	}
	keyring, err := sourcedomain.NewKeyring("calendar-test", map[string][32]byte{"calendar-test": {1}})
	if err != nil {
		t.Fatal("recreate synthetic token keyring")
	}
	refreshToken, err := keyring.DecryptRefreshToken(credential)
	if err != nil || refreshToken != "synthetic-refresh-token" {
		t.Fatal("Google callback did not persist the encrypted refresh token")
	}

	response, err = h.client.Get(callbackURL(h.app.URL, url.Values{"state": {state}, "code": {"synthetic-code"}}))
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("replayed callback status = %d, want 400", response.StatusCode)
	}
	if calls, _, _ := h.oauth.exchanges(); calls != 1 {
		t.Fatal("replayed callback reached the token exchange")
	}
}

// Contract: a denied Google callback is announced as a failure, not as routine status.
// Why: OAuth errors return through a flash so the owner can act on the result after the redirect.
// Risk: A failed connection announced as a status can be missed as a normal update.
func TestGoogleCallbackFailureRendersFlashAsAlert(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	_, authorization := h.addSource(t)
	response, err := h.client.Get(callbackURL(h.app.URL, url.Values{"state": {authorization.Get("state")}, "error": {"access_denied"}}))
	if err != nil {
		t.Fatal("complete denied Google callback")
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/settings/sources" {
		t.Fatalf("denied callback status=%d location=%q", response.StatusCode, response.Header.Get("Location"))
	}
	sourcePage, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal("load source page after a denied callback")
	}
	body := readResponse(t, sourcePage)
	closeBody(t, sourcePage.Body)
	if !strings.Contains(body, `ui-alert-error" role="alert"`) || !strings.Contains(body, "Google への接続は完了しませんでした") {
		t.Fatal("a denied Google callback did not render its flash as an alert")
	}
}

// Contract: source stop, disconnect, and deletion are revision-checked and preserve credentials only while paused.
// Why: Management requests must reflect the owner's latest state and require explicit confirmation for deletion.
// Risk: A stale or accidental request could restore or permanently remove a linked calendar source.
func TestSourceLifecycleHTTPRequiresCurrentRevisionAndExplicitDeletion(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	source, authorization := h.addSource(t)
	response, err := h.client.Get(callbackURL(h.app.URL, url.Values{"state": {authorization.Get("state")}, "code": {"synthetic-code"}}))
	if err != nil {
		t.Fatal("complete synthetic Google connection")
	}
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("connection callback status = %d, want redirect", response.StatusCode)
	}
	path := "/settings/sources/" + uuid.UUID(source.ID).String()

	stale := h.post(t, path+"/pause", url.Values{"revision": {"1"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, stale.Body)
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale pause status = %d, want 409", stale.StatusCode)
	}
	paused := h.post(t, path+"/pause", url.Values{"revision": {"2"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, paused.Body)
	if paused.StatusCode != http.StatusSeeOther {
		t.Fatalf("pause status = %d, want redirect", paused.StatusCode)
	}
	stored, err := h.sourceRepo.GetSource(context.Background(), source.ID)
	if err != nil || stored.Enabled || stored.Revision != 3 {
		t.Fatal("pause did not persist the owner's stopped state")
	}
	if _, err := h.sourceRepo.GetCredential(context.Background(), source.ID); err != nil {
		t.Fatal("pause removed a credential that should be retained")
	}

	disconnected := h.post(t, path+"/disconnect", url.Values{"revision": {"3"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, disconnected.Body)
	if disconnected.StatusCode != http.StatusSeeOther {
		t.Fatalf("disconnect status = %d, want redirect", disconnected.StatusCode)
	}
	stored, err = h.sourceRepo.GetSource(context.Background(), source.ID)
	if err != nil || stored.Connection != sourcedomain.ConnectionDisconnected || stored.AuthEpoch != 2 {
		t.Fatal("disconnect did not persist the source state")
	}
	if _, err := h.sourceRepo.GetCredential(context.Background(), source.ID); err == nil {
		t.Fatal("disconnect retained the source credential")
	}

	confirmation, err := h.client.Get(h.app.URL + path + "/delete")
	if err != nil {
		t.Fatal("load delete confirmation")
	}
	confirmationBody := readResponse(t, confirmation)
	closeBody(t, confirmation.Body)
	if confirmation.StatusCode != http.StatusOK {
		t.Fatalf("delete confirmation status = %d, want 200", confirmation.StatusCode)
	}
	for _, text := range []string{
		"削除の影響", "保存済みの予定", "接続資格情報", "元に戻せません", "Google 側の許可は解除しません",
		"Google アカウントの接続管理", "このソースと保存済みの予定を削除する",
	} {
		if !strings.Contains(confirmationBody, text) {
			t.Errorf("delete confirmation does not explain %q", text)
		}
	}
	if strings.Index(confirmationBody, "予定ソースへ戻る") > strings.Index(confirmationBody, "method=\"post\"") {
		t.Fatal("return link appears after the destructive form")
	}
	if _, err := h.sourceRepo.GetSource(context.Background(), source.ID); err != nil {
		t.Fatal("GET delete confirmation removed the source")
	}
	unconfirmed := h.post(t, path+"/delete", url.Values{"revision": {"4"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, unconfirmed.Body)
	if unconfirmed.StatusCode != http.StatusBadRequest {
		t.Fatalf("unconfirmed delete status = %d, want 400", unconfirmed.StatusCode)
	}
	deleted := h.post(t, path+"/delete", url.Values{"revision": {"4"}, "confirm": {"yes"}, csrfFormField: {h.sourceCSRF(t)}})
	closeBody(t, deleted.Body)
	if deleted.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed delete status = %d, want redirect", deleted.StatusCode)
	}
	if _, err := h.sourceRepo.GetSource(context.Background(), source.ID); err == nil {
		t.Fatal("confirmed deletion retained the source")
	}
	if _, err := h.sourceRepo.GetCredential(context.Background(), source.ID); err == nil {
		t.Fatal("confirmed deletion retained the source credential")
	}
}

// Contract: the owner can explicitly resume a ready, paused source with CSRF and its current revision.
// Why: Initial connection and reauthorization must remain paused until the owner starts acquisition.
// Risk: Missing or stale controls can either keep the product unusable or start an outdated source state.
func TestSourceResumeHTTPRequiresOwnerCSRFAndCurrentRevision(t *testing.T) {
	h := newSourceWebHarness(t)
	unauthenticated, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal("request source settings without an owner session")
	}
	closeBody(t, unauthenticated.Body)
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated source settings status = %d, want 401", unauthenticated.StatusCode)
	}
	closeBody(t, h.login(t).Body)
	source := connectedCalendarSource(t, h, "Synthetic paused source")
	source.Enabled = false
	h.sourceRepo.mu.Lock()
	h.sourceRepo.sources[source.ID] = source
	h.sourceRepo.mu.Unlock()
	h.calendarRepo.setCalendars(uuid.UUID(source.ID), []calendardomain.Calendar{{
		SourceID: uuid.UUID(source.ID), ID: "primary", Selected: true,
	}}, source.Revision)
	h.calendarRepo.mu.Lock()
	h.calendarRepo.preferences.Revision++
	h.calendarRepo.mu.Unlock()

	page, err := h.client.Get(h.app.URL + "/settings/sources")
	if err != nil {
		t.Fatal("request source settings as owner")
	}
	body := readResponse(t, page)
	closeBody(t, page.Body)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "/resume") || !strings.Contains(body, "予定取込を開始") {
		t.Fatal("ready paused source did not offer the explicit resume action")
	}
	path := "/settings/sources/" + uuid.UUID(source.ID).String() + "/resume"
	csrf := calendarCSRFToken(t, body)
	withoutCSRF := h.post(t, path, url.Values{"revision": {fmt.Sprint(source.Revision)}})
	closeBody(t, withoutCSRF.Body)
	if withoutCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("resume without CSRF status = %d, want 403", withoutCSRF.StatusCode)
	}
	resumed := h.post(t, path, url.Values{
		"revision": {fmt.Sprint(source.Revision)}, csrfFormField: {csrf},
	})
	closeBody(t, resumed.Body)
	if resumed.StatusCode != http.StatusSeeOther {
		t.Fatalf("resume status = %d, want redirect", resumed.StatusCode)
	}
	stored, err := h.sourceRepo.GetSource(context.Background(), source.ID)
	if err != nil || !stored.Enabled || stored.Revision != source.Revision+1 {
		t.Fatal("resume did not enable the source and advance its revision")
	}
	stale := h.post(t, path, url.Values{
		"revision": {fmt.Sprint(source.Revision)}, csrfFormField: {csrf},
	})
	closeBody(t, stale.Body)
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("resume with stale revision status = %d, want 409", stale.StatusCode)
	}
}

// Contract: stopping a source over HTTP during reauthorization invalidates the in-flight callback and retains its existing credential.
// Why: Owner changes during code exchange must win over a delayed provider response.
// Risk: A late callback could otherwise replace credentials after the source was stopped.
func TestSourceStopDuringHTTPCodeExchangeRejectsCallbackWithoutCredentialRestore(t *testing.T) {
	h := newSourceWebHarness(t)
	closeBody(t, h.login(t).Body)
	source, initialAuthorization := h.addSource(t)
	connected, err := h.client.Get(callbackURL(h.app.URL, url.Values{"state": {initialAuthorization.Get("state")}, "code": {"synthetic-code"}}))
	if err != nil {
		t.Fatal("complete initial synthetic Google connection")
	}
	closeBody(t, connected.Body)
	if connected.StatusCode != http.StatusSeeOther {
		t.Fatalf("initial callback status = %d, want redirect", connected.StatusCode)
	}
	path := "/settings/sources/" + uuid.UUID(source.ID).String()
	reconnect := h.post(t, path+"/connect", url.Values{"revision": {"2"}, csrfFormField: {h.sourceCSRF(t)}})
	if reconnect.StatusCode != http.StatusSeeOther {
		closeBody(t, reconnect.Body)
		t.Fatalf("reconnect status = %d, want redirect", reconnect.StatusCode)
	}
	authorization, err := url.Parse(reconnect.Header.Get("Location"))
	if err != nil {
		closeBody(t, reconnect.Body)
		t.Fatal("parse synthetic authorization URL")
	}
	closeBody(t, reconnect.Body)
	csrf := h.sourceCSRF(t)

	h.oauth.mu.Lock()
	h.oauth.exchangeStarted = make(chan struct{}, 1)
	h.oauth.exchangeRelease = make(chan struct{})
	exchangeStarted, exchangeRelease := h.oauth.exchangeStarted, h.oauth.exchangeRelease
	h.oauth.mu.Unlock()
	callbackResult := make(chan *http.Response, 1)
	callbackError := make(chan error, 1)
	go func() {
		response, err := h.client.Get(callbackURL(h.app.URL, url.Values{
			"state": {authorization.Query().Get("state")}, "code": {"synthetic-reauth-code"},
		}))
		if err != nil {
			callbackError <- err
			return
		}
		callbackResult <- response
	}()
	select {
	case <-exchangeStarted:
	case <-time.After(5 * time.Second):
		close(exchangeRelease)
		t.Fatal("reauthorization callback did not reach the synthetic exchange")
	}

	paused := h.post(t, path+"/pause", url.Values{"revision": {"2"}, csrfFormField: {csrf}})
	closeBody(t, paused.Body)
	if paused.StatusCode != http.StatusSeeOther {
		close(exchangeRelease)
		t.Fatalf("pause during exchange status = %d, want redirect", paused.StatusCode)
	}
	close(exchangeRelease)
	select {
	case err := <-callbackError:
		t.Fatalf("complete callback after stop: %v", err)
	case callback := <-callbackResult:
		closeBody(t, callback.Body)
		if callback.StatusCode != http.StatusConflict {
			t.Fatalf("callback after stop status = %d, want 409", callback.StatusCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reauthorization callback did not finish after exchange resumed")
	}
	stored, err := h.sourceRepo.GetSource(context.Background(), source.ID)
	if err != nil || stored.Connection != sourcedomain.ConnectionConnected || stored.Enabled || stored.Revision != 3 {
		t.Fatal("late callback changed the stopped source state")
	}
	credential, err := h.sourceRepo.GetCredential(context.Background(), source.ID)
	if err != nil {
		t.Fatal("stop during exchange lost the existing credential")
	}
	keyring, err := sourcedomain.NewKeyring("calendar-test", map[string][32]byte{"calendar-test": {1}})
	if err != nil {
		t.Fatal("recreate synthetic token keyring")
	}
	refreshToken, err := keyring.DecryptRefreshToken(credential)
	if err != nil || refreshToken != "synthetic-refresh-token" {
		t.Fatal("late callback replaced the existing credential")
	}
}

var _ sourceapplication.ConnectionRepository = (*sourceWebRepository)(nil)
