//go:build realidp

package identity

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	realIDPIssuer   = "https://localhost:1411"
	realIDPRPOrigin = "https://localhost:8443"
	realIDPRedirect = realIDPRPOrigin + "/callback"
	realIDPListen   = "127.0.0.1:8443"
	// The orchestrator gives the whole process 10 minutes; the trials stop starting new work after this budget.
	realIDPBudget = 9 * time.Minute
)

// Fixed, secret-free reason codes. The orchestrator accepts nothing else.
const (
	reasonStatus    = "unexpected_status"
	reasonResponse  = "unexpected_response"
	reasonOAuth     = "oauth_error_mismatch"
	reasonClaims    = "claims_invalid"
	reasonTransport = "transport_failed"
	reasonUI        = "ui_step_failed"
	reasonTimeout   = "timeout"
	reasonHandshake = "handshake_rejected"
)

type realIDPItem struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	HTTPStatus *int   `json:"http_status"`
	ElapsedMS  int64  `json:"elapsed_ms"`
}

// realIDPReply is the union of the browser driver's replies; each command fills only its own fields.
type realIDPReply struct {
	Status       int    `json:"status"`
	Statuses     []int  `json:"statuses"`
	CallbackURL  string `json:"callback_url"`
	SigninPrompt bool   `json:"signin_prompt"`
	Responses    []struct {
		Path   string `json:"path"`
		Status int    `json:"status"`
	} `json:"responses"`
}

type realIDPBrowser struct {
	in  *bufio.Scanner
	out *json.Encoder
	seq int
}

// call sends one command to the Node driver over the private pipe and waits for its reply.
func (b *realIDPBrowser) call(command string, args any) (realIDPReply, error) {
	b.seq++
	var reply realIDPReply
	if err := b.out.Encode(map[string]any{"rpc": b.seq, "cmd": command, "args": args}); err != nil || !b.in.Scan() {
		return reply, errors.New("browser driver unreachable")
	}
	var envelope struct {
		RPC    int             `json:"rpc"`
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(b.in.Bytes(), &envelope); err != nil || envelope.RPC != b.seq || !envelope.OK {
		return reply, errors.New("browser driver step failed")
	}
	if len(envelope.Result) > 0 {
		if err := json.Unmarshal(envelope.Result, &reply); err != nil {
			return reply, errors.New("browser driver reply malformed")
		}
	}
	return reply, nil
}

type realIDPClock struct{}

func (realIDPClock) Now() time.Time { return time.Now() }

type realIDPHarness struct {
	browser *realIDPBrowser
	items   []realIDPItem

	oauthConfig oauth2.Config
	verifier    *oidc.IDTokenVerifier
	exchangeCtx context.Context

	mu            sync.Mutex
	loginArrivals []time.Time
}

func (h *realIDPHarness) record(id string, since time.Time, httpStatus int, reason string) {
	item := realIDPItem{ID: id, Status: "pass", Reason: "ok", ElapsedMS: time.Since(since).Milliseconds()}
	if reason != "" {
		item.Status, item.Reason = "fail", reason
	}
	if httpStatus != 0 {
		item.HTTPStatus = &httpStatus
	}
	h.items = append(h.items, item)
}

func (h *realIDPHarness) failed() bool {
	for _, item := range h.items {
		if item.Status != "pass" {
			return true
		}
	}
	return false
}

// loginReached reports whether the browser followed callback 303 to a 200 /protected.
func realIDPLoginReached(reply realIDPReply) bool {
	callback303, protected200 := false, false
	for _, response := range reply.Responses {
		callback303 = callback303 || (response.Path == "/callback" && response.Status == http.StatusSeeOther)
		protected200 = protected200 || (response.Path == "/protected" && response.Status == http.StatusOK)
	}
	return callback303 && protected200
}

// authorize starts a separate OAuth transaction at the IdP and returns the code the browser captured before it reached the RP.
func (h *realIDPHarness) authorize(verifier string) (code, nonce, reason string) {
	state, err := randomValue()
	if err != nil {
		return "", "", reasonTransport
	}
	nonce, err = randomValue()
	if err != nil {
		return "", "", reasonTransport
	}
	reply, err := h.browser.call("capture_callback", map[string]string{
		"url": h.oauthConfig.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)),
	})
	if err != nil {
		return "", "", reasonUI
	}
	callback, err := url.Parse(reply.CallbackURL)
	if err != nil || callback.Query().Get("state") != state || callback.Query().Get("code") == "" || callback.Query().Get("error") != "" {
		return "", "", reasonResponse
	}
	return callback.Query().Get("code"), nonce, ""
}

// exchangeRejected reports whether the token endpoint refused the exchange with the OAuth error invalid_grant.
func (h *realIDPHarness) exchangeRejected(code, verifier string) (status int, reason string) {
	_, err := h.oauthConfig.Exchange(h.exchangeCtx, code, oauth2.VerifierOption(verifier))
	var retrieve *oauth2.RetrieveError
	switch {
	case err == nil:
		return 0, reasonOAuth
	case !errors.As(err, &retrieve):
		return 0, reasonTransport
	case retrieve.ErrorCode != "invalid_grant" || retrieve.Response.StatusCode != http.StatusBadRequest:
		return retrieve.Response.StatusCode, reasonOAuth
	}
	return retrieve.Response.StatusCode, ""
}

// exchangeAccepted performs the normal exchange and checks the ID token the IdP signed.
// exchange is non-empty when the token endpoint refused; claims is non-empty when the accepted ID token fails verification.
func (h *realIDPHarness) exchangeAccepted(code, verifier, nonce string) (exchange, claims string) {
	token, err := h.oauthConfig.Exchange(h.exchangeCtx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return reasonOAuth, reasonOAuth
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return "", reasonClaims
	}
	idToken, err := h.verifier.Verify(h.exchangeCtx, raw)
	if err != nil || idToken.Issuer != realIDPIssuer || idToken.Nonce != nonce || idToken.Subject == "" || len(idToken.Audience) != 1 || idToken.Audience[0] != h.oauthConfig.ClientID {
		return "", reasonClaims
	}
	return "", ""
}

func (h *realIDPHarness) status(command string, args any) (int, error) {
	reply, err := h.browser.call(command, args)
	return reply.Status, err
}

func realIDPEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("harness input %s is missing", name)
	}
	return value
}

func sleepUntil(moment time.Time) {
	if wait := time.Until(moment); wait > 0 {
		time.Sleep(wait)
	}
}

// Why: Pocket IDと既存Go RPの間で、利用するOIDC code+PKCEプロファイルが実際の通信でも成立することを確かめる。合成fakeだけではIdP固有の応答差で壊れる。
// Risk: Discovery/JWKS/token応答の差、PKCE・code再利用の拒否漏れ、ID Token検証やsession失効の配線漏れを、fake IdPの合格で見逃す。
// Contract: POC-013 / oidc_profile_interop。実HTTPS discoveryのissuer完全一致・固定origin・code/S256/RS256対応と実JWKSを確認する。既存NewRPの/login→Passkey→code交換→callback 303→/protected 200を観測する。別の新規codeの誤verifier交換と正常交換後のcode再利用はtoken endpointのOAuth error invalid_grantで拒否され、各負例に独立した正常交換を置く。別browserのcallbackとstate改変は400で保護routeは401。有効CSRFのRP logout後にコピーした旧cookieは401。IdP正規logout後もRP cookieは/login開始から300秒まで200で、期限到達後に開始した要求は401。IdPの再認証要求とRP期限切れは別項目で記録し、即時連動や普遍的な最大遅延は主張しない。
func TestRealIDPDriver(t *testing.T) {
	began := time.Now()
	clientID := realIDPEnv(t, "IDENTITY_REALIDP_CLIENT_ID")
	secretFile := realIDPEnv(t, "IDENTITY_REALIDP_CLIENT_SECRET_FILE")
	csrfFile := realIDPEnv(t, "IDENTITY_REALIDP_CSRF_KEY_FILE")
	certFile := realIDPEnv(t, "IDENTITY_REALIDP_TLS_CERT_FILE")
	keyFile := realIDPEnv(t, "IDENTITY_REALIDP_TLS_KEY_FILE")
	caPEM, err := os.ReadFile(realIDPEnv(t, "IDENTITY_REALIDP_CA_FILE"))
	if err != nil {
		t.Fatal("harness CA is unreadable")
	}
	secret, err := readClientSecret(secretFile)
	if err != nil {
		t.Fatal("harness client secret is unreadable")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("harness CA is not PEM")
	}
	httpClient, err := newOwnedHTTPClient(pool)
	if err != nil {
		t.Fatal("harness HTTP client is not constructible")
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	h := &realIDPHarness{browser: &realIDPBrowser{in: scanner, out: json.NewEncoder(os.Stdout)}}
	defer func() {
		_, _ = h.browser.call("result", map[string]any{"items": h.items})
	}()
	h.exchangeCtx = context.WithValue(context.Background(), oauth2.HTTPClient, httpClient)

	// Discovery and JWKS over the real HTTPS endpoints; nothing below runs if the IdP does not publish what the RP assumes.
	started := time.Now()
	var discovery struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		JWKSURI               string   `json:"jwks_uri"`
		ResponseTypes         []string `json:"response_types_supported"`
		CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
		IDTokenAlgs           []string `json:"id_token_signing_alg_values_supported"`
	}
	getJSON := func(target string, into any) (int, error) {
		response, err := httpClient.Get(target)
		if err != nil {
			return 0, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return response.StatusCode, errors.New("status")
		}
		return response.StatusCode, json.NewDecoder(response.Body).Decode(into)
	}
	status, err := getJSON(realIDPIssuer+"/.well-known/openid-configuration", &discovery)
	switch {
	case err != nil && status == 0:
		h.record("discovery_issuer_exact", started, 0, reasonTransport)
	case err != nil:
		h.record("discovery_issuer_exact", started, status, reasonStatus)
	case discovery.Issuer != realIDPIssuer:
		h.record("discovery_issuer_exact", started, status, reasonResponse)
	default:
		h.record("discovery_issuer_exact", started, status, "")
	}
	atPocketOrigin := func(raw string) bool {
		parsed, err := url.Parse(raw)
		return err == nil && parsed.Scheme == "https" && parsed.Host == "localhost:1411"
	}
	contains := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	reason := ""
	if !atPocketOrigin(discovery.AuthorizationEndpoint) || !atPocketOrigin(discovery.TokenEndpoint) || !atPocketOrigin(discovery.JWKSURI) {
		reason = reasonResponse
	}
	h.record("discovery_endpoints_origin", started, 0, reason)
	reason = ""
	if !contains(discovery.ResponseTypes, "code") || !contains(discovery.CodeChallengeMethods, "S256") || !contains(discovery.IDTokenAlgs, "RS256") {
		reason = reasonResponse
	}
	h.record("discovery_capabilities", started, 0, reason)
	var jwks struct {
		Keys []struct {
			Kty string `json:"kty"`
			Alg string `json:"alg"`
		} `json:"keys"`
	}
	reason = reasonResponse
	if atPocketOrigin(discovery.JWKSURI) {
		if status, err = getJSON(discovery.JWKSURI, &jwks); err != nil {
			reason = reasonTransport
		} else {
			for _, key := range jwks.Keys {
				if key.Kty == "RSA" && key.Alg == "RS256" {
					reason = ""
				}
			}
		}
	}
	h.record("jwks_rs256_key", started, 0, reason)
	if h.failed() {
		return
	}

	// The unmodified RP, served over TLS with the CI localhost certificate. A wrapper only notes when /login arrives.
	started = time.Now()
	rp, err := NewRP(h.exchangeCtx, RPConfig{
		Issuer: realIDPIssuer, ClientID: clientID, RedirectURL: realIDPRedirect,
		ClientSecretFile: secretFile, CSRFKeyFile: csrfFile, RootCAPEM: caPEM, Sessions: scs.New(),
	}, realIDPClock{})
	if err != nil {
		h.record("rp_start", started, 0, reasonTransport)
		return
	}
	listener, err := net.Listen("tcp4", realIDPListen)
	if err != nil {
		h.record("rp_start", started, 0, reasonTransport)
		return
	}
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/login" {
				h.mu.Lock()
				h.loginArrivals = append(h.loginArrivals, time.Now())
				h.mu.Unlock()
			}
			rp.ServeHTTP(w, r)
		}),
	}
	defer server.Close()
	go func() { _ = server.ServeTLS(listener, certFile, keyFile) }()
	if _, err := h.browser.call("rp_ready", nil); err != nil {
		h.record("rp_start", started, 0, reasonHandshake)
		return
	}
	h.record("rp_start", started, 0, "")

	provider, err := oidc.NewProvider(oidc.ClientContext(h.exchangeCtx, httpClient), realIDPIssuer)
	if err != nil {
		t.Fatal("harness provider is not constructible")
	}
	h.oauthConfig = oauth2.Config{
		ClientID: clientID, ClientSecret: string(secret), Endpoint: provider.Endpoint(),
		RedirectURL: realIDPRedirect, Scopes: []string{oidc.ScopeOpenID},
	}
	h.verifier = provider.Verifier(&oidc.Config{ClientID: clientID, SupportedSigningAlgs: []string{"RS256"}})

	// Trial 1: log in, then sign out at the IdP only. The RP cookie must keep working until its own deadline.
	started = time.Now()
	reply, err := h.browser.call("login_rp", nil)
	reason = ""
	if err != nil {
		reason = reasonUI
	} else if !realIDPLoginReached(reply) {
		reason = reasonStatus
	}
	h.mu.Lock()
	var loginStarted time.Time
	if len(h.loginArrivals) > 0 {
		loginStarted = h.loginArrivals[0]
	}
	h.mu.Unlock()
	ttlTrial := reason == "" && !loginStarted.IsZero()
	if ttlTrial {
		_, err = h.browser.call("snapshot_cookie", map[string]string{"name": "ttl"})
		ttlTrial = err == nil
		if ttlTrial {
			_, err = h.browser.call("idp_logout", nil)
			ttlTrial = err == nil
		}
	}
	if ttlTrial {
		started = time.Now()
		status, err = h.status("get_with_snapshot", map[string]string{"name": "ttl", "path": "/protected"})
		reason = ""
		if err != nil {
			reason = reasonUI
		} else if status != http.StatusOK {
			reason = reasonStatus
		}
		h.record("idp_logout_rp_cookie_persists", started, status, reason)
		started = time.Now()
		reply, err = h.browser.call("idp_reauth_probe", nil)
		reason = ""
		if err != nil {
			reason = reasonUI
		} else if !reply.SigninPrompt {
			reason = reasonResponse
		}
		h.record("idp_reauth_required_after_logout", started, 0, reason)
	}

	// Trial 2: a fresh RP login through the IdP's passkey sign-in, then RP logout.
	started = time.Now()
	reply, err = h.browser.call("reset_rp_session", nil)
	if err == nil {
		reply, err = h.browser.call("login_rp", nil)
	}
	reason = ""
	if err != nil {
		reason = reasonUI
	} else if !realIDPLoginReached(reply) {
		reason = reasonStatus
	}
	status = 0
	if err == nil {
		for _, response := range reply.Responses {
			if response.Path == "/protected" {
				status = response.Status
			}
		}
	}
	h.record("rp_login_code_pkce_session", started, status, reason)
	loggedIn := reason == ""
	if loggedIn {
		started = time.Now()
		_, err = h.browser.call("snapshot_cookie", map[string]string{"name": "pre-logout"})
		reason = reasonUI
		if err == nil {
			if status, err = h.status("rp_logout", nil); err == nil && status == http.StatusNoContent {
				if status, err = h.status("get_with_snapshot", map[string]string{"name": "pre-logout", "path": "/protected"}); err == nil {
					reason = reasonStatus
					if status == http.StatusUnauthorized {
						reason = ""
					}
				}
			}
		}
		h.record("rp_logout_old_cookie_rejected", started, status, reason)
	}

	// Trial 3: separate transactions that never reach the RP, so their codes can be exchanged directly.
	if loggedIn && time.Since(began) < realIDPBudget {
		started = time.Now()
		wrongCode, _, reason := h.authorize(oauth2.GenerateVerifier())
		status = 0
		if reason == "" {
			status, reason = h.exchangeRejected(wrongCode, oauth2.GenerateVerifier())
		}
		h.record("pkce_wrong_verifier_rejected", started, status, reason)

		started = time.Now()
		verifier := oauth2.GenerateVerifier()
		code, nonce, reason := h.authorize(verifier)
		claims := reason
		if reason == "" {
			reason, claims = h.exchangeAccepted(code, verifier, nonce)
		}
		h.record("pkce_wrong_verifier_control", started, 0, reason)
		h.record("id_token_claims_verified", started, 0, claims)

		started = time.Now()
		verifier = oauth2.GenerateVerifier()
		code, nonce, reason = h.authorize(verifier)
		if reason == "" {
			reason, _ = h.exchangeAccepted(code, verifier, nonce)
		}
		h.record("code_reuse_control", started, 0, reason)
		if reason == "" {
			started = time.Now()
			status, reason = h.exchangeRejected(code, verifier)
			h.record("code_reuse_rejected", started, status, reason)
		}
	}

	// Trial 4: a callback delivered to another browser, and one whose state was altered, must create no session.
	if loggedIn && time.Since(began) < realIDPBudget {
		started = time.Now()
		_, err = h.browser.call("reset_rp_session", nil)
		var callback *url.URL
		if err == nil {
			reply, err = h.browser.call("capture_callback", map[string]string{"url": realIDPRPOrigin + "/login"})
			if err == nil {
				callback, err = url.Parse(reply.CallbackURL)
			}
		}
		if err != nil {
			h.record("callback_other_browser_rejected", started, 0, reasonUI)
		} else {
			reply, err = h.browser.call("fresh_get", map[string][]string{"urls": {callback.String(), realIDPRPOrigin + "/protected"}})
			reason = reasonStatus
			status = 0
			if err != nil {
				reason = reasonUI
			} else {
				if len(reply.Statuses) > 0 {
					status = reply.Statuses[0]
				}
				if len(reply.Statuses) == 2 && reply.Statuses[0] == http.StatusBadRequest && reply.Statuses[1] == http.StatusUnauthorized {
					reason = ""
				}
			}
			h.record("callback_other_browser_rejected", started, status, reason)

			started = time.Now()
			query := callback.Query()
			query.Set("state", query.Get("state")+"x")
			callback.RawQuery = query.Encode()
			status, err = h.status("goto_main", map[string]string{"url": callback.String()})
			reason = reasonUI
			if err == nil && status == http.StatusBadRequest {
				if status, err = h.status("get_main", map[string]string{"path": "/protected"}); err == nil {
					reason = reasonStatus
					if status == http.StatusUnauthorized {
						reason = ""
					}
				}
			}
			h.record("callback_state_tamper_rejected", started, status, reason)
		}
	}

	// Trial 1 again: the RP deadline is 300 seconds after /login arrived. Observe 200 just before and 401 just after.
	if ttlTrial {
		deadline := loginStarted.Add(transactionTTL)
		sleepUntil(deadline.Add(-5 * time.Second))
		reason = reasonTimeout
		if time.Now().Before(deadline) {
			status, err = h.status("get_with_snapshot", map[string]string{"name": "ttl", "path": "/protected"})
			if err == nil && status == http.StatusOK {
				reason = ""
			} else {
				reason = reasonStatus
			}
		}
		sleepUntil(deadline.Add(3 * time.Second))
		status, err = h.status("get_with_snapshot", map[string]string{"name": "ttl", "path": "/protected"})
		if reason == "" && (err != nil || status != http.StatusUnauthorized) {
			reason = reasonStatus
		}
		h.record("rp_cookie_expires_at_deadline", loginStarted, status, reason)
	}

	if h.failed() {
		t.Fatal("harness observations did not all pass")
	}
}
