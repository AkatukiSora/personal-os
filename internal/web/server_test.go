package web

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/domain"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/alexedwards/scs/v2"
	"github.com/alexedwards/scs/v2/memstore"
)

const testRedirectURL = "https://personal-os.example.test/auth/callback"
const csrfFormField = "gorilla.csrf.Token"

func closeBody(t *testing.T, body io.Closer) {
	t.Helper()
	if err := body.Close(); err != nil {
		t.Errorf("close response body: %v", err)
	}
}

var (
	testKeyOnce sync.Once
	testKey     *rsa.PrivateKey
)

type fakeIDP struct {
	server           *httptest.Server
	privateKey       *rsa.PrivateKey
	signingKey       *rsa.PrivateKey
	expectedRedirect string
	claims           func(map[string]any)
	mu               sync.Mutex
	authorization    url.Values
	tokenRequests    int
	pkceVerified     bool
	// codeVerifier and idToken are what the token endpoint last received and
	// issued, so a test can look for them in the log. exchangeError, when set,
	// makes the endpoint refuse the code with that text as the OAuth error
	// description.
	codeVerifier  string
	idToken       string
	exchangeError string
}

func newFakeIDP(t *testing.T, redirect string, alter func(map[string]any)) *fakeIDP {
	t.Helper()
	testKeyOnce.Do(func() {
		var err error
		testKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
	})
	idp := &fakeIDP{privateKey: testKey, signingKey: testKey, expectedRedirect: redirect, claims: alter}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer": idp.server.URL, "authorization_endpoint": idp.server.URL + "/authorize",
			"token_endpoint": idp.server.URL + "/token", "jwks_uri": idp.server.URL + "/jwks",
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}); err != nil {
			t.Errorf("encode discovery response: %v", err)
		}
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		modulus := base64.RawURLEncoding.EncodeToString(idp.privateKey.N.Bytes())
		exponent := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(idp.privateKey.E)).Bytes())
		if err := json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "test-key", "n": modulus, "e": exponent,
		}}}); err != nil {
			t.Errorf("encode JWKS response: %v", err)
		}
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		authorization := idp.authorization
		idp.tokenRequests++
		challenge := authorization.Get("code_challenge")
		method := authorization.Get("code_challenge_method")
		idp.codeVerifier = r.Form.Get("code_verifier")
		exchangeError := idp.exchangeError
		idp.mu.Unlock()
		if exchangeError != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": exchangeError}); err != nil {
				t.Errorf("encode token error response: %v", err)
			}
			return
		}
		verifierHash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		verified := method == "S256" && challenge != "" && challenge == base64.RawURLEncoding.EncodeToString(verifierHash[:]) &&
			r.Form.Get("redirect_uri") == idp.expectedRedirect && r.Form.Get("grant_type") == "authorization_code"
		idp.mu.Lock()
		idp.pkceVerified = verified
		idp.mu.Unlock()
		if !verified {
			http.Error(w, "invalid code exchange", http.StatusBadRequest)
			return
		}
		claims := map[string]any{
			"iss": idp.server.URL, "sub": "owner-subject", "aud": "personal-os-web",
			"exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Unix(), "nonce": authorization.Get("nonce"),
		}
		if idp.claims != nil {
			idp.claims(claims)
		}
		token, err := idp.sign(claims)
		if err != nil {
			http.Error(w, "token signing failed", http.StatusInternalServerError)
			return
		}
		idp.mu.Lock()
		idp.idToken = token
		idp.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "test-access-token", "token_type": "Bearer", "expires_in": 3600, "id_token": token,
		}); err != nil {
			t.Errorf("encode token response: %v", err)
		}
	})
	idp.server = httptest.NewTLSServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (f *fakeIDP) sign(claims map[string]any) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": "RS256", "kid": "test-key", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(unsigned))
	f.mu.Lock()
	signingKey := f.signingKey
	f.mu.Unlock()
	signature, err := rsa.SignPKCS1v15(rand.Reader, signingKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func (f *fakeIDP) recordAuthorization(authURL string) error {
	parsed, err := url.Parse(authURL)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authorization = parsed.Query()
	return nil
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock { return &testClock{now: time.Now()} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(duration time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(duration)
}

type expiringTestStore struct {
	store   scs.Store
	clock   *testClock
	mu      sync.Mutex
	expires map[string]time.Time
}

func newExpiringTestStore(clock *testClock) *expiringTestStore {
	return &expiringTestStore{store: memstore.New(), clock: clock, expires: make(map[string]time.Time)}
}

func (s *expiringTestStore) Commit(token string, data []byte, expiry time.Time) error {
	s.mu.Lock()
	s.expires[token] = expiry
	s.mu.Unlock()
	return s.store.Commit(token, data, expiry)
}

func (s *expiringTestStore) Find(token string) ([]byte, bool, error) {
	s.mu.Lock()
	expiry := s.expires[token]
	s.mu.Unlock()
	if expiry.IsZero() || !s.clock.Now().Before(expiry) {
		return nil, false, nil
	}
	return s.store.Find(token)
}

func (s *expiringTestStore) Delete(token string) error {
	s.mu.Lock()
	delete(s.expires, token)
	s.mu.Unlock()
	return s.store.Delete(token)
}

type memoryRepository struct {
	mu          sync.Mutex
	items       map[domain.ID]domain.Capture
	failure     error
	listFailure error
}

func newMemoryRepository() *memoryRepository {
	return &memoryRepository{items: make(map[domain.ID]domain.Capture)}
}

func (r *memoryRepository) Save(_ context.Context, capture domain.Capture) (domain.Capture, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil {
		return domain.Capture{}, r.failure
	}
	if existing, ok := r.items[capture.ID]; ok {
		if existing.Body != capture.Body {
			return domain.Capture{}, domain.ErrConflict
		}
		return existing, nil
	}
	capture.CreatedAt = time.Now().UTC()
	r.items[capture.ID] = capture
	return capture, nil
}

func (r *memoryRepository) List(_ context.Context) ([]domain.Capture, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listFailure != nil {
		return nil, r.listFailure
	}
	items := make([]domain.Capture, 0, len(r.items))
	for _, capture := range r.items {
		items = append(items, capture)
	}
	return items, nil
}

type webHarness struct {
	app    *httptest.Server
	idp    *fakeIDP
	client *http.Client
	clock  *testClock
	repo   *memoryRepository
	logs   *logBuffer
}

func newWebHarness(t *testing.T, alter func(map[string]any), store scs.Store) *webHarness {
	return newWebHarnessWithAssetHandler(t, alter, store, nil)
}

func newWebHarnessWithAssetHandler(t *testing.T, alter func(map[string]any), store scs.Store, assetHandler http.Handler, notificationServices ...NotificationService) *webHarness {
	t.Helper()
	idp := newFakeIDP(t, testRedirectURL, alter)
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
	if store == nil {
		store = memstore.New()
	}
	repo := newMemoryRepository()
	logs := &logBuffer{}
	handler := newHandlerWithAssetHandler(diagnostics.New(logs, diagnostics.LevelDebug), cfg, repo, provider, newSessionManager(store), clock, nil, nil, nil, nil, assetHandler, notificationServices...)
	app := httptest.NewTLSServer(handler)
	t.Cleanup(app.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := app.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &webHarness{app: app, idp: idp, client: client, clock: clock, repo: repo, logs: logs}
}

func (h *webHarness) beginLogin(t *testing.T) (url.Values, *http.Response) {
	t.Helper()
	response, err := h.client.Get(h.app.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusFound {
		closeBody(t, response.Body)
		t.Fatalf("login status = %d, want redirect", response.StatusCode)
	}
	if err := h.idp.recordAuthorization(response.Header.Get("Location")); err != nil {
		closeBody(t, response.Body)
		t.Fatal(err)
	}
	return h.idp.authorization, response
}

func (h *webHarness) finishLogin(t *testing.T, state string) *http.Response {
	t.Helper()
	callback := h.app.URL + "/auth/callback?" + url.Values{"state": []string{state}, "code": []string{"test-code"}}.Encode()
	response, err := h.client.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func (h *webHarness) login(t *testing.T) *http.Response {
	t.Helper()
	authorization, start := h.beginLogin(t)
	startCookies := start.Cookies()
	closeBody(t, start.Body)
	response := h.finishLogin(t, authorization.Get("state"))
	if response.StatusCode != http.StatusSeeOther {
		closeBody(t, response.Body)
		t.Fatalf("callback status = %d, want successful login", response.StatusCode)
	}
	for _, cookie := range startCookies {
		if cookie.Name == "__Host-personal_os_session" {
			for _, refreshed := range response.Cookies() {
				if refreshed.Name == cookie.Name && refreshed.Value != cookie.Value {
					return response
				}
			}
		}
	}
	closeBody(t, response.Body)
	t.Fatal("successful login did not renew the session cookie")
	return nil
}

func (h *webHarness) capturesPage(t *testing.T) (string, string) {
	t.Helper()
	response, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("capture page status = %d, want 200", response.StatusCode)
	}
	return captureFormFields(t, readResponse(t, response))
}

func captureFormFields(t *testing.T, body string) (string, string) {
	t.Helper()
	id := regexp.MustCompile(`name="id" value="([^"]+)"`).FindStringSubmatch(body)
	token := regexp.MustCompile(`name="gorilla\.csrf\.Token" value="([^"]+)"`).FindStringSubmatch(body)
	if len(id) != 2 || len(token) != 2 {
		t.Fatalf("capture form did not contain its send key and CSRF token")
	}
	return id[1], token[1]
}

func (h *webHarness) postForm(t *testing.T, values url.Values) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, h.app.URL+"/captures", strings.NewReader(values.Encode()))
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

func readResponse(t *testing.T, response *http.Response) string {
	t.Helper()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Contract: OIDC Authorization Code + PKCE, fixed callback, owner issuer/subject, nonce and audience.
// Why: Only the configured OIDC identity may establish a browser session, and intercepted codes must not be redeemable.
// Risk: Missing state, PKCE, token validation, or session rotation permits login CSRF, code replay, or account takeover.
func TestAuthorizationCodeFlowValidatesPKCEClaimsAndRenewsSession(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	authorization, start := h.beginLogin(t)
	defer closeBody(t, start.Body)
	if authorization.Get("state") == "" || authorization.Get("nonce") == "" || authorization.Get("code_challenge") == "" || authorization.Get("code_challenge_method") != "S256" {
		t.Fatal("authorization request omitted a required OIDC or PKCE value")
	}
	startCookies := start.Cookies()
	response := h.finishLogin(t, authorization.Get("state"))
	defer closeBody(t, response.Body)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback status = %d, want successful login", response.StatusCode)
	}
	h.idp.mu.Lock()
	pkceVerified := h.idp.pkceVerified
	h.idp.mu.Unlock()
	if !pkceVerified {
		t.Fatal("token endpoint did not receive the matching PKCE verifier and fixed redirect")
	}
	for _, cookie := range startCookies {
		if cookie.Name != "__Host-personal_os_session" {
			continue
		}
		for _, renewed := range response.Cookies() {
			if renewed.Name == cookie.Name && renewed.Value != cookie.Value && renewed.Secure && renewed.HttpOnly && renewed.Path == "/" && renewed.Domain == "" && renewed.SameSite == http.SameSiteLaxMode {
				page, err := h.client.Get(h.app.URL + "/captures")
				if err != nil {
					t.Fatal(err)
				}
				defer closeBody(t, page.Body)
				if page.StatusCode != http.StatusOK {
					t.Fatalf("owner capture page status = %d, want 200", page.StatusCode)
				}
				return
			}
		}
	}
	t.Fatal("login did not rotate to a protected __Host session cookie")
}

// Contract: OIDC callback requires the one-time state bound to the initiating browser session.
// Why: A forged callback must not exchange a code or create an authenticated session.
// Risk: Accepting an unbound callback enables login CSRF and account confusion.
func TestCallbackRejectsMismatchedStateBeforeTokenExchange(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	authorization, start := h.beginLogin(t)
	closeBody(t, start.Body)
	response := h.finishLogin(t, authorization.Get("state")+"-wrong")
	defer closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback status = %d, want 400", response.StatusCode)
	}
	h.idp.mu.Lock()
	requests := h.idp.tokenRequests
	h.idp.mu.Unlock()
	if requests != 0 {
		t.Fatalf("token endpoint requests = %d, want none for mismatched state", requests)
	}
}

// Contract: OIDC issuer, audience, expiry, nonce and configured subject are checked before session creation.
// Why: A valid signature from an unexpected identity or for another client is not owner authentication.
// Risk: Claim confusion can expose every saved capture to a different principal.
func TestCallbackRejectsInvalidOwnerClaims(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "subject", mutate: func(claims map[string]any) { claims["sub"] = "different-subject" }},
		{name: "issuer", mutate: func(claims map[string]any) { claims["iss"] = "https://unexpected.example.test" }},
		{name: "audience", mutate: func(claims map[string]any) { claims["aud"] = "another-client" }},
		{name: "nonce", mutate: func(claims map[string]any) { claims["nonce"] = "unexpected-nonce" }},
		{name: "expiry", mutate: func(claims map[string]any) { claims["exp"] = time.Now().Add(-time.Hour).Unix() }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h := newWebHarness(t, testCase.mutate, nil)
			authorization, start := h.beginLogin(t)
			closeBody(t, start.Body)
			response := h.finishLogin(t, authorization.Get("state"))
			closeBody(t, response.Body)
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("callback status = %d, want 401", response.StatusCode)
			}
			protected, err := h.client.Get(h.app.URL + "/captures")
			if err != nil {
				t.Fatal(err)
			}
			defer closeBody(t, protected.Body)
			if protected.StatusCode != http.StatusUnauthorized {
				t.Fatalf("protected page status = %d, want 401", protected.StatusCode)
			}
		})
	}
}

// Contract: HTTP request bodies over 64 KiB cannot create a Capture.
// Why: CSRF parses form bodies before the handler validates the request.
// Risk: Oversized forms can consume memory or temporary storage before application limits run.
func TestCaptureRejectsRequestBodyOverLimitBeforeSaving(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	closeBody(t, h.login(t).Body)
	id, token := h.capturesPage(t)
	response := h.postForm(t, url.Values{
		"id": []string{id}, "body": []string{"small thought"}, csrfFormField: []string{token},
		"padding": []string{strings.Repeat("x", 70*1024)},
	})
	closeBody(t, response.Body)
	if response.StatusCode == http.StatusSeeOther {
		t.Fatal("oversized request was reported as saved")
	}
	captures, err := h.repo.List(context.Background())
	if err != nil || len(captures) != 0 {
		t.Fatalf("captures after oversized request = %d, error = %v; want none", len(captures), err)
	}
}

// Contract: OIDC ID tokens must have a signature matching the provider's published key.
// Why: Valid claims signed by an untrusted key must not establish an owner session.
// Risk: Accepting an untrusted signature exposes every saved Capture.
func TestCallbackRejectsIDTokenSignedByUnpublishedKey(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	h.idp.mu.Lock()
	h.idp.signingKey = otherKey
	h.idp.mu.Unlock()
	authorization, start := h.beginLogin(t)
	closeBody(t, start.Body)
	response := h.finishLogin(t, authorization.Get("state"))
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("callback status = %d, want 401 for an untrusted ID token signature", response.StatusCode)
	}
	protected, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, protected.Body)
	if protected.StatusCode != http.StatusUnauthorized {
		t.Fatalf("protected page status = %d, want 401 after signature rejection", protected.StatusCode)
	}
}

// Contract: the public root exposes only login and authenticated root remains the Capture destination.
// Why: the Capture screen is the intended entry point, not a dashboard with protected links.
// Risk: stale navigation can reveal protected routes before authentication or redirect users elsewhere.
func TestCaptureEntryKeepsProtectedNavigationScopedAndRootOnCapture(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	response, err := h.client.Get(h.app.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	entry := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(entry, `href="/login"`) {
		t.Fatalf("unauthenticated root status=%d or login link missing", response.StatusCode)
	}
	for _, protected := range []string{`href="/calendar"`, `href="/settings/planning"`, `href="/settings/sources"`} {
		if strings.Contains(entry, protected) {
			t.Fatalf("unauthenticated root exposed protected navigation %s", protected)
		}
	}
	if strings.Contains(entry, `id="navigation-end"`) {
		t.Fatal("unauthenticated root rendered the protected footer navigation")
	}

	login := h.login(t)
	if login.Header.Get("Location") != "/captures" {
		closeBody(t, login.Body)
		t.Fatalf("login destination = %q, want /captures", login.Header.Get("Location"))
	}
	closeBody(t, login.Body)
	response, err = h.client.Get(h.app.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	root := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(root, `<textarea class="textarea" id="capture-body"`) || !strings.Contains(root, "まだ保存した内容はありません。") {
		t.Fatalf("authenticated root did not show the Capture form and truthful empty inbox (status=%d)", response.StatusCode)
	}
}

// Contract: Capture read failures are distinct from a successfully empty inbox.
// Why: A storage outage must not imply that saved personal content does not exist.
// Risk: A false empty state can cause the owner to lose trust or repeat a save.
func TestCaptureListFailureIsNotPresentedAsEmptyInbox(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	closeBody(t, h.login(t).Body)
	h.repo.mu.Lock()
	h.repo.listFailure = errors.New("synthetic list failure")
	h.repo.mu.Unlock()
	response, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal(err)
	}
	page := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(page, `ui-alert-error" role="alert"`) || !strings.Contains(page, "受信箱を読み込めませんでした") {
		t.Fatalf("list failure status=%d was not rendered as a typed unavailable alert", response.StatusCode)
	}
	if strings.Contains(page, "まだ保存した内容はありません。") {
		t.Fatal("list failure was presented as an empty inbox")
	}
}

// Contract: only an authenticated owner with a valid CSRF token can submit a Capture.
// Why: Saved thoughts are private and cross-site forms must not write to the owner's inbox.
// Risk: Missing either boundary permits unauthorized reads or forged writes.
func TestCapturePageRejectsUnauthenticatedAndCSRFRequests(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	unauthenticated, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, unauthenticated.Body)
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated page status = %d, want 401", unauthenticated.StatusCode)
	}
	closeBody(t, h.login(t).Body)
	id, _ := h.capturesPage(t)
	response := h.postForm(t, url.Values{"id": []string{id}, "body": []string{"thought"}})
	defer closeBody(t, response.Body)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("request without a CSRF token status = %d, want 403", response.StatusCode)
	}
}

// Contract: a failed save preserves the original text and send key so the user can retry without data loss.
// Why: A database outage must not erase a thought already typed into the form.
// Risk: Clearing the form on failure loses unsaved personal content and can create avoidable duplicates.
func TestCaptureSaveFailureRetainsInputAndRetryCommits(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	closeBody(t, h.login(t).Body)
	id, token := h.capturesPage(t)
	body := `resume <this & that>`
	h.repo.mu.Lock()
	h.repo.failure = errors.New("synthetic storage failure")
	h.repo.mu.Unlock()
	response := h.postForm(t, url.Values{
		"id": []string{id}, "body": []string{body}, csrfFormField: []string{token},
	})
	page := readResponse(t, response)
	closeBody(t, response.Body)
	retained := strings.Contains(page, `resume &lt;this &amp; that&gt;</textarea>`)
	if response.StatusCode != http.StatusServiceUnavailable || !retained {
		t.Fatalf("failed save response status=%d retained_text=%t", response.StatusCode, retained)
	}
	if !strings.Contains(page, "入力は保持されています") {
		t.Fatal("failed save response did not explain that the input remains available")
	}
	if !strings.Contains(page, `ui-alert-error" role="alert"`) {
		t.Fatal("failed save response did not render its message as an error alert")
	}
	h.repo.mu.Lock()
	h.repo.failure = nil
	h.repo.mu.Unlock()
	retryID, retryToken := captureFormFields(t, page)
	if retryID != id {
		t.Fatalf("retry send key = %q, want unchanged key", retryID)
	}
	retry := h.postForm(t, url.Values{
		"id": []string{retryID}, "body": []string{body}, csrfFormField: []string{retryToken},
	})
	closeBody(t, retry.Body)
	if retry.StatusCode != http.StatusSeeOther {
		t.Fatalf("successful retry status = %d, want redirect after commit", retry.StatusCode)
	}
	captures, err := h.repo.List(context.Background())
	if err != nil || len(captures) != 1 || captures[0].Body != body {
		t.Fatalf("saved captures = %d, error = %v; want exactly the original thought", len(captures), err)
	}
}

// Contract: UC-09 / capture-persistence-idempotency-runtime-role.
// Why: Reusing a saved Capture key for different text must surface as an HTTP conflict.
// Risk: A missing status mapping can make a rejected write look successful or overwrite the original thought.
func TestCaptureConflictReturnsHTTP409WithoutReplacingSavedText(t *testing.T) {
	h := newWebHarness(t, nil, nil)
	closeBody(t, h.login(t).Body)
	id, token := h.capturesPage(t)
	first := h.postForm(t, url.Values{"id": []string{id}, "body": []string{"original thought"}, csrfFormField: []string{token}})
	closeBody(t, first.Body)
	if first.StatusCode != http.StatusSeeOther {
		t.Fatalf("initial save status = %d, want redirect after commit", first.StatusCode)
	}

	_, retryToken := h.capturesPage(t)
	conflict := h.postForm(t, url.Values{"id": []string{id}, "body": []string{"different thought"}, csrfFormField: []string{retryToken}})
	conflictBody := readResponse(t, conflict)
	closeBody(t, conflict.Body)
	if conflict.StatusCode != http.StatusConflict {
		t.Fatalf("different text with same send key status = %d, want 409", conflict.StatusCode)
	}
	if !strings.Contains(conflictBody, `ui-alert-warning" role="alert"`) || !strings.Contains(conflictBody, "この送信キーは別の内容") || !strings.Contains(conflictBody, `different thought</textarea>`) {
		t.Fatal("conflicting save did not retain its text and render its message as a warning alert")
	}
	captures, err := h.repo.List(context.Background())
	if err != nil || len(captures) != 1 || captures[0].Body != "original thought" {
		t.Fatalf("captures after conflicting save = %v, error = %v; want original text only", captures, err)
	}
}

// Contract: a session store that reports an expired session cannot access the private Capture page.
// Why: Idle or absolute expiry must remove the browser's authorization, even while its cookie remains present.
// Risk: A stale browser session can expose saved thoughts after its configured lifetime.
func TestExpiredSessionCannotAccessCaptures(t *testing.T) {
	clock := newTestClock()
	store := newExpiringTestStore(clock)
	h := newWebHarness(t, nil, store)
	closeBody(t, h.login(t).Body)
	clock.Advance(13 * time.Hour)
	response, err := h.client.Get(h.app.URL + "/captures")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, response.Body)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired session page status = %d, want 401", response.StatusCode)
	}
}
