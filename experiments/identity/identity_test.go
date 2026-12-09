package identity

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Why: 誤設定や認証adapterの失敗からHuman sessionを発行する配線ミスを防ぐ。
// Risk: 未設定client、検証disable、または失敗を無視したcallbackが認証済みになる。
// Contract: 空Issuer/ClientID、非HTTPS Issuer/Redirect、userinfo付きURL、CSRFKeyFile欠落/読取不能/非regular/他者permission/実読込長!=32、RootCAPEM空/解析不可と未知設定fieldはhandler無し・外部通信0で拒否する。32 raw bytesのprivate鍵と明示CAのTLS httptestは起動する。別CA trust、metadataのHTTP authorize/token、HTTP JWKS要求、redirectは成功扱いせずsession発行0。公開RPConfigにはHTTPClient/Transport/TLSConfig/検証disable/callback/dial overrideを持たせず、直列化入力の同名fieldも拒否する。実go-oidc adapterへ不透明なmalformed ID Tokenを1件渡したcallbackは400かつsession発行0、次の/protectedは401。交換通信失敗は502/503かつsession発行0。
func TestRPConfiguration(t *testing.T) {
	var discoveryRequests atomic.Int32
	var authorizationHTTPMetadata atomic.Int32
	var tokenHTTPMetadata atomic.Int32
	var httpTokenMetadataResponses atomic.Int32
	var tokenEndpointRequests atomic.Int32
	var tokenMode atomic.Int32
	var provider *httptest.Server
	provider = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			discoveryRequests.Add(1)
			authorize := provider.URL + "/authorize"
			if authorizationHTTPMetadata.Load() == 1 {
				authorize = "http://provider.invalid/authorize"
			}
			tokenEndpoint := provider.URL + "/token"
			if tokenHTTPMetadata.Load() == 1 {
				tokenEndpoint = "http://provider.invalid/token"
				httpTokenMetadataResponses.Add(1)
			}
			json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 provider.URL,
				"authorization_endpoint": authorize,
				"token_endpoint":         tokenEndpoint,
				"jwks_uri":               provider.URL + "/jwks",
			})
		case "/token":
			tokenEndpointRequests.Add(1)
			if tokenMode.Load() == 1 {
				http.Error(w, "upstream failure", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"opaque-access","token_type":"Bearer","id_token":"malformed"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	rootCAPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw})

	fieldNames := make([]string, 0, 7)
	fieldType := reflect.TypeOf(RPConfig{})
	for i := 0; i < fieldType.NumField(); i++ {
		fieldNames = append(fieldNames, fieldType.Field(i).Name)
	}
	if want := []string{"Issuer", "ClientID", "RedirectURL", "ClientSecretFile", "CSRFKeyFile", "RootCAPEM", "Sessions"}; !reflect.DeepEqual(fieldNames, want) {
		t.Fatalf("RPConfig fields = %v, want exactly %v", fieldNames, want)
	}

	keyPath := writePrivateFile(t, "csrf-key", make([]byte, 32), 0o600)
	secretPath := writePrivateFile(t, "client-secret", []byte("synthetic-client-secret"), 0o600)
	cfg := RPConfig{
		Issuer: provider.URL, ClientID: "synthetic-client",
		RedirectURL: "https://rp.invalid/callback", ClientSecretFile: secretPath,
		CSRFKeyFile: keyPath, RootCAPEM: rootCAPEM, Sessions: scs.New(),
	}
	handler, err := NewRP(context.Background(), cfg, &testClock{})
	if err != nil || handler == nil {
		t.Fatalf("valid explicit-CA configuration: handler=%v err=%v", handler != nil, err)
	}
	if got := discoveryRequests.Load(); got != 1 {
		t.Fatalf("valid configuration discovery requests = %d, want 1", got)
	}

	otherIssuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherIssuerTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "synthetic-other-issuer"},
		NotBefore:             time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	otherIssuerDER, err := x509.CreateCertificate(rand.Reader, otherIssuerTemplate, otherIssuerTemplate, &otherIssuerKey.PublicKey, otherIssuerKey)
	if err != nil {
		t.Fatal(err)
	}
	wrongIssuerCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: otherIssuerDER})
	wrongCAConfig := cfg
	wrongCAConfig.RootCAPEM = wrongIssuerCA
	wrongCAConfig.Sessions = scs.New()
	if h, err := NewRP(context.Background(), wrongCAConfig, &testClock{}); err == nil || h != nil {
		t.Fatalf("valid CA from a different TLS issuer was accepted: handler=%v err=%v", h != nil, err)
	}
	if got := discoveryRequests.Load(); got != 1 {
		t.Fatalf("wrong-CA configuration reached discovery: requests=%d, want 1", got)
	}

	app := httptest.NewTLSServer(handler)
	defer app.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	appClient := app.Client()
	appClient.Jar = jar
	appClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	loginResponse, err := appClient.Get(app.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	if loginResponse.StatusCode != http.StatusFound {
		t.Fatalf("login status = %d, want 302", loginResponse.StatusCode)
	}
	loginURL, err := url.Parse(loginResponse.Header.Get("Location"))
	loginResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	query := loginURL.Query()
	if query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" || query.Get("nonce") == "" {
		t.Fatalf("authorization request omitted required OIDC/PKCE fields: %v", query)
	}
	callback := func(state string) *http.Response {
		t.Helper()
		values := url.Values{"code": {"synthetic-code"}, "state": {state}}
		response, err := appClient.Get(app.URL + "/callback?" + values.Encode())
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	malformedResponse := callback(query.Get("state"))
	if malformedResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed ID Token callback status = %d, want 400", malformedResponse.StatusCode)
	}
	malformedResponse.Body.Close()
	protectedResponse, err := appClient.Get(app.URL + "/protected")
	if err != nil {
		t.Fatal(err)
	}
	if protectedResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("malformed ID Token created a session: /protected status=%d", protectedResponse.StatusCode)
	}
	protectedResponse.Body.Close()

	loginResponse, err = appClient.Get(app.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	loginURL, err = url.Parse(loginResponse.Header.Get("Location"))
	loginResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	tokenMode.Store(1)
	upstreamResponse := callback(loginURL.Query().Get("state"))
	if upstreamResponse.StatusCode != http.StatusBadGateway {
		t.Fatalf("token endpoint failure status = %d, want 502", upstreamResponse.StatusCode)
	}
	upstreamResponse.Body.Close()
	tokenMode.Store(0)

	badKeyLength := writePrivateFile(t, "short-key", make([]byte, 31), 0o600)
	badPermission := writePrivateFile(t, "shared-key", make([]byte, 32), 0o640)
	badCA := []byte("not a certificate")
	invalid := []RPConfig{
		{ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: "http://issuer.invalid", ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: "https://user:pass@issuer.invalid", ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: "", RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: "http://rp.invalid/callback", ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: filepath.Join(t.TempDir(), "missing"), RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: t.TempDir(), RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: badPermission, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: badKeyLength, RootCAPEM: rootCAPEM, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: nil, Sessions: scs.New()},
		{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL, ClientSecretFile: secretPath, CSRFKeyFile: keyPath, RootCAPEM: badCA, Sessions: scs.New()},
	}
	for i, bad := range invalid {
		h, err := NewRP(context.Background(), bad, &testClock{})
		if err == nil || h != nil {
			t.Fatalf("invalid configuration %d returned handler=%v err=%v", i, h != nil, err)
		}
	}
	if got := discoveryRequests.Load(); got != 1 {
		t.Fatalf("invalid local configuration contacted discovery: requests=%d", got)
	}

	decoded, err := decodeRPConfig([]byte(`{"Issuer":"https://issuer.invalid","HTTPClient":{}}`))
	if err == nil || !reflect.DeepEqual(decoded, RPConfig{}) {
		t.Fatalf("unknown transport field was accepted: cfg=%+v err=%v", decoded, err)
	}

	authorizationHTTPMetadata.Store(1)
	discoveryBefore := discoveryRequests.Load()
	if h, err := NewRP(context.Background(), cfg, &testClock{}); err == nil || h != nil {
		t.Fatalf("HTTP discovery authorize endpoint accepted: handler=%v err=%v", h != nil, err)
	}
	if got := discoveryRequests.Load(); got != discoveryBefore+1 {
		t.Fatalf("HTTP authorization metadata fixture was not reached: discovery requests=%d, want %d", got, discoveryBefore+1)
	}
	authorizationHTTPMetadata.Store(0)

	tokenHTTPMetadata.Store(1)
	discoveryBefore = discoveryRequests.Load()
	httpTokenMetadataBefore := httpTokenMetadataResponses.Load()
	tokenRequestsBefore := tokenEndpointRequests.Load()
	tokenConfig := cfg
	tokenConfig.Sessions = scs.New()
	if h, err := NewRP(context.Background(), tokenConfig, &testClock{}); err == nil || h != nil {
		t.Fatalf("HTTPS authorization with HTTP token metadata accepted: handler=%v err=%v", h != nil, err)
	}
	if got := discoveryRequests.Load(); got != discoveryBefore+1 {
		t.Fatalf("HTTP token metadata fixture never reached discovery: requests=%d, want %d", got, discoveryBefore+1)
	}
	if got := httpTokenMetadataResponses.Load(); got != httpTokenMetadataBefore+1 {
		t.Fatalf("HTTP token endpoint metadata was not served: responses=%d, want %d", got, httpTokenMetadataBefore+1)
	}
	if got := tokenEndpointRequests.Load(); got != tokenRequestsBefore {
		t.Fatalf("invalid HTTP token endpoint was contacted: requests=%d, want %d", got, tokenRequestsBefore)
	}
	tokenHTTPMetadata.Store(0)

	var sent atomic.Int32
	guard := httpsOnlyRoundTripper{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
	})}
	request := httptest.NewRequest(http.MethodGet, "http://provider.invalid/jwks", nil)
	if _, err := guard.RoundTrip(request); err == nil || sent.Load() != 0 {
		t.Fatalf("HTTP JWKS guard: err=%v base requests=%d, want reject before send", err, sent.Load())
	}

	var redirectRequests atomic.Int32
	redirectServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectRequests.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/target", http.StatusFound)
		}
	}))
	defer redirectServer.Close()
	redirectRoots := x509.NewCertPool()
	redirectRoots.AddCert(redirectServer.Certificate())
	client, err := newOwnedHTTPClient(redirectRoots)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Get(redirectServer.URL + "/redirect")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusFound || redirectRequests.Load() != 1 {
		t.Fatalf("redirect followed: status=%d requests=%d", response.StatusCode, redirectRequests.Load())
	}
}

type fakeAuthenticator struct {
	identity      loginIdentity
	identities    map[string]loginIdentity
	err           error
	preserveNonce bool
	lastNonce     string
	lastVerifier  string
	lastCode      string
	lastRedirect  string
	calls         int
}

func (f *fakeAuthenticator) AuthorizationURL(state, nonce, verifier string) string {
	f.lastNonce = nonce
	f.lastVerifier = verifier
	config := oauth2.Config{
		ClientID:    "client-1",
		RedirectURL: "https://rp.invalid/callback",
		Endpoint:    oauth2.Endpoint{AuthURL: "https://provider.invalid/authorize"},
		Scopes:      []string{oidc.ScopeOpenID},
	}
	return config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
}

func (f *fakeAuthenticator) Exchange(_ context.Context, code, verifier, redirect string) (loginIdentity, error) {
	f.calls++
	f.lastCode = code
	f.lastVerifier = verifier
	f.lastRedirect = redirect
	identity := f.identity
	if alternate, ok := f.identities[code]; ok {
		identity = alternate
	}
	if !f.preserveNonce && identity.Nonce == "" {
		identity.Nonce = f.lastNonce
	}
	return identity, f.err
}

// Why: 別browserや別providerの取引と正常な認証結果を誤って結合しない。
// Risk: state/nonce/PKCEの呼出し配線または取引消費を省略して他人のsessionを作る。
// Contract: GET /loginはoauth2のGenerateVerifier/S256ChallengeOptionとoidc.Nonceを使用しcode/openid/S256を送る。交換へ同じ取引のverifierとredirectを渡す。stateはbrowser/providerへ固定し単回消費、300秒で失効する。missing/other-browser/provider変更/replay/期限到達は交換0かつ400。検証済み結果のnonce欠落/不一致、空subject、または複数audienceは400かつsession発行0。single-audienceの正常な別取引だけ303後200。
func TestLoginTransaction(t *testing.T) {
	initial := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	clock := &testClock{current: initial}
	auth := &fakeAuthenticator{identity: loginIdentity{
		Issuer: "https://issuer.invalid", Subject: "person-1",
		Audiences: []string{"client-1"}, ExpiresAt: initial.Add(time.Hour),
	}}
	server, client, sessions, _ := newFakeRP(t, clock, auth)

	loginURL := startFakeLogin(t, server, client)
	query := loginURL.Query()
	if query.Get("response_type") != "code" || query.Get("scope") != "openid" || query.Get("code_challenge_method") != "S256" || query.Get("state") == "" || query.Get("nonce") == "" {
		t.Fatalf("login omitted OIDC/PKCE parameters: %v", query)
	}
	hash := sha256.Sum256([]byte(auth.lastVerifier))
	if want := base64.RawURLEncoding.EncodeToString(hash[:]); query.Get("code_challenge") != want {
		t.Fatalf("code challenge = %q, want S256 verifier challenge", query.Get("code_challenge"))
	}

	missingState := callbackRequest(t, server, client, "", "authorization-code")
	if missingState.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing state status = %d, want 400", missingState.StatusCode)
	}
	missingState.Body.Close()
	wrongState := callbackRequest(t, server, client, "wrong-state", "authorization-code")
	if wrongState.StatusCode != http.StatusBadRequest || auth.calls != 0 {
		t.Fatalf("wrong state: status=%d exchange_calls=%d", wrongState.StatusCode, auth.calls)
	}
	wrongState.Body.Close()
	otherBrowser, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	otherClientCopy := *server.Client()
	otherClientCopy.Jar = otherBrowser
	otherClient := &otherClientCopy
	foreignState := callbackRequest(t, server, otherClient, query.Get("state"), "authorization-code")
	if foreignState.StatusCode != http.StatusBadRequest {
		t.Fatalf("other-browser state status = %d, want 400", foreignState.StatusCode)
	}
	foreignState.Body.Close()
	if auth.calls != 0 {
		t.Fatalf("invalid state reached exchange %d times", auth.calls)
	}

	sessionCookie := getSessionCookie(t, server, client)
	ctx, err := sessions.Load(context.Background(), sessionCookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	transaction, ok := sessions.Get(ctx, transactionKey).(loginTransaction)
	if !ok {
		t.Fatal("login transaction missing from browser session")
	}
	transaction.Provider = "https://different-issuer.invalid"
	sessions.Put(ctx, transactionKey, transaction)
	if _, _, err := sessions.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	providerChanged := callbackRequest(t, server, client, query.Get("state"), "authorization-code")
	if providerChanged.StatusCode != http.StatusBadRequest || auth.calls != 0 {
		t.Fatalf("provider-changed transaction: status=%d exchange_calls=%d", providerChanged.StatusCode, auth.calls)
	}
	providerChanged.Body.Close()

	clock.current = initial.Add(transactionTTL)
	expiredURL := startFakeLogin(t, server, client)
	clock.current = clock.current.Add(transactionTTL)
	expired := callbackRequest(t, server, client, expiredURL.Query().Get("state"), "authorization-code")
	if expired.StatusCode != http.StatusBadRequest || auth.calls != 0 {
		t.Fatalf("expired transaction: status=%d exchange_calls=%d", expired.StatusCode, auth.calls)
	}
	expired.Body.Close()

	clock.current = initial.Add(2 * transactionTTL)
	validURL := startFakeLogin(t, server, client)
	validVerifier := auth.lastVerifier
	valid := callbackRequest(t, server, client, validURL.Query().Get("state"), "authorization-code")
	if valid.StatusCode != http.StatusSeeOther || auth.calls != 1 {
		t.Fatalf("valid callback: status=%d exchange_calls=%d", valid.StatusCode, auth.calls)
	}
	valid.Body.Close()
	if auth.lastCode != "authorization-code" || auth.lastRedirect != "https://rp.invalid/callback" || auth.lastVerifier != validVerifier {
		t.Fatalf("exchange did not receive the original transaction values: code=%q redirect=%q", auth.lastCode, auth.lastRedirect)
	}
	protected, err := client.Get(server.URL + "/protected")
	if err != nil {
		t.Fatal(err)
	}
	if protected.StatusCode != http.StatusOK {
		t.Fatalf("valid single-audience login /protected status=%d, want 200", protected.StatusCode)
	}
	protected.Body.Close()
	replay := callbackRequest(t, server, client, validURL.Query().Get("state"), "authorization-code")
	if replay.StatusCode != http.StatusBadRequest || auth.calls != 1 {
		t.Fatalf("replayed transaction: status=%d exchange_calls=%d", replay.StatusCode, auth.calls)
	}
	replay.Body.Close()

	invalidResults := []struct {
		name     string
		identity loginIdentity
	}{
		{name: "nonce missing", identity: loginIdentity{Issuer: "https://issuer.invalid", Subject: "person-1", Audiences: []string{"client-1"}, ExpiresAt: clock.Now().Add(time.Hour)}},
		{name: "nonce mismatch", identity: loginIdentity{Issuer: "https://issuer.invalid", Subject: "person-1", Nonce: "wrong-nonce", Audiences: []string{"client-1"}, ExpiresAt: clock.Now().Add(time.Hour)}},
		{name: "empty subject", identity: loginIdentity{Issuer: "https://issuer.invalid", Audiences: []string{"client-1"}, ExpiresAt: clock.Now().Add(time.Hour)}},
		{name: "multiple audiences", identity: loginIdentity{Issuer: "https://issuer.invalid", Subject: "person-1", Audiences: []string{"client-1", "other-client"}, ExpiresAt: clock.Now().Add(time.Hour)}},
	}
	for _, test := range invalidResults {
		t.Run(test.name, func(t *testing.T) {
			badAuth := &fakeAuthenticator{identity: test.identity, preserveNonce: true}
			badServer, badClient, _, _ := newFakeRP(t, clock, badAuth)
			badLogin := startFakeLogin(t, badServer, badClient)
			response := callbackRequest(t, badServer, badClient, badLogin.Query().Get("state"), "authorization-code")
			if response.StatusCode != http.StatusBadRequest || badAuth.calls != 1 {
				t.Fatalf("invalid identity: status=%d exchange_calls=%d", response.StatusCode, badAuth.calls)
			}
			response.Body.Close()
			protected, err := badClient.Get(badServer.URL + "/protected")
			if err != nil {
				t.Fatal(err)
			}
			defer protected.Body.Close()
			if protected.StatusCode != http.StatusUnauthorized {
				t.Fatalf("invalid identity created a session: /protected=%d", protected.StatusCode)
			}
		})
	}
}

// Why: アプリのsession設定と失効storeの接続が欠けたままブラウザ権限を残さない。
// Risk: ログイン前cookieの固定、cookieだけのlogout、期限延長で失効が効かない。
// Contract: __Host-personal_os_sessionはSecure/HttpOnly/Path=/、Domain無し、SameSite=LaxでTokenを格納しない。ログインでscs.RenewTokenを呼び旧cookie401、新cookie200。有効CSRF付きlogoutのstore削除commit後はコピーcookieも次要求401、別session200。deadline=min(login+300s,verified expiry)の直前のみ200、到達/直後401。IdP不達でdeadlineを延長せず、refreshしない。
func TestSessionLifecycle(t *testing.T) {
	initial := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	clock := &testClock{current: initial}
	auth := &fakeAuthenticator{identity: loginIdentity{
		Issuer: "https://issuer.invalid", Subject: "person-1",
		Audiences: []string{"client-1"}, ExpiresAt: initial.Add(time.Hour),
	}}
	server, client, _, _ := newFakeRP(t, clock, auth)

	loginURL := startFakeLogin(t, server, client)
	oldCookie := getSessionCookie(t, server, client)
	loginResponse := callbackRequest(t, server, client, loginURL.Query().Get("state"), "code-main")
	if loginResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("login callback status = %d, want 303", loginResponse.StatusCode)
	}
	newCookie := responseCookie(t, loginResponse, sessionCookieName)
	if !newCookie.Secure || !newCookie.HttpOnly || newCookie.Path != "/" || newCookie.Domain != "" || newCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie policy mismatch: secure=%v httponly=%v path=%q domain=%q samesite=%v", newCookie.Secure, newCookie.HttpOnly, newCookie.Path, newCookie.Domain, newCookie.SameSite)
	}
	loginResponse.Body.Close()
	if oldCookie.Value == newCookie.Value {
		t.Fatal("successful login did not renew the pre-login session token")
	}
	if strings.Contains(newCookie.Value, auth.lastCode) || strings.Contains(newCookie.Value, auth.lastVerifier) {
		t.Fatal("session cookie contains an authorization code or PKCE verifier")
	}
	oldClient := clientWithSessionCookie(t, client, server.URL, oldCookie)
	if status := protectedStatus(t, oldClient, server.URL); status != http.StatusUnauthorized {
		t.Fatalf("pre-login cookie status=%d, want 401", status)
	}
	if status := protectedStatus(t, client, server.URL); status != http.StatusOK {
		t.Fatalf("renewed session status=%d, want 200", status)
	}
	copyClient := clientWithSessionCookie(t, client, server.URL, newCookie)

	csrfValue := fetchCSRFToken(t, client, server.URL)
	getLogout, err := client.Get(server.URL + "/logout")
	if err != nil {
		t.Fatal(err)
	}
	if getLogout.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /logout status=%d, want 405", getLogout.StatusCode)
	}
	getLogout.Body.Close()
	if status := protectedStatus(t, client, server.URL); status != http.StatusOK {
		t.Fatalf("GET /logout invalidated session: /protected=%d", status)
	}

	auth.err = errProvider
	failedLogin := startFakeLogin(t, server, client)
	failedResponse := callbackRequest(t, server, client, failedLogin.Query().Get("state"), "code-outage")
	if failedResponse.StatusCode != http.StatusBadGateway {
		t.Fatalf("upstream login failure status=%d, want 502", failedResponse.StatusCode)
	}
	failedResponse.Body.Close()
	auth.err = nil
	if status := protectedStatus(t, client, server.URL); status != http.StatusOK {
		t.Fatalf("failed reauthentication extended or destroyed the existing session: /protected=%d", status)
	}

	otherClient := emptyClientWithJar(t, client)
	otherLogin := startFakeLogin(t, server, otherClient)
	otherLoginResponse := callbackRequest(t, server, otherClient, otherLogin.Query().Get("state"), "code-other-session")
	if otherLoginResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("second session callback status=%d, want 303", otherLoginResponse.StatusCode)
	}
	otherLoginResponse.Body.Close()
	if status := protectedStatus(t, otherClient, server.URL); status != http.StatusOK {
		t.Fatalf("second session status=%d, want 200", status)
	}

	logout := csrfRequest(t, client, server.URL, http.MethodPost, "/logout", csrfValue, server.URL)
	if logout.StatusCode != http.StatusNoContent {
		t.Fatalf("CSRF-authorized POST /logout status=%d, want 204", logout.StatusCode)
	}
	logout.Body.Close()
	if status := protectedStatus(t, copyClient, server.URL); status != http.StatusUnauthorized {
		t.Fatalf("copied cookie after store revoke status=%d, want 401", status)
	}
	if status := protectedStatus(t, otherClient, server.URL); status != http.StatusOK {
		t.Fatalf("revoking one session affected a separate session: status=%d", status)
	}

	deadlineCase := func(t *testing.T, name string, tokenExpiry, lastValid, firstInvalid time.Duration) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			caseClock := &testClock{current: initial}
			caseAuth := &fakeAuthenticator{identity: loginIdentity{
				Issuer: "https://issuer.invalid", Subject: "person-1",
				Audiences: []string{"client-1"}, ExpiresAt: initial.Add(tokenExpiry),
			}}
			caseServer, caseClient, _, _ := newFakeRP(t, caseClock, caseAuth)
			caseLogin := startFakeLogin(t, caseServer, caseClient)
			caseResponse := callbackRequest(t, caseServer, caseClient, caseLogin.Query().Get("state"), "code-deadline")
			if caseResponse.StatusCode != http.StatusSeeOther {
				t.Fatalf("deadline setup callback status=%d", caseResponse.StatusCode)
			}
			caseResponse.Body.Close()
			caseClock.current = initial.Add(lastValid)
			if status := protectedStatus(t, caseClient, caseServer.URL); status != http.StatusOK {
				t.Fatalf("before deadline status=%d, want 200", status)
			}
			caseClock.current = initial.Add(firstInvalid)
			if status := protectedStatus(t, caseClient, caseServer.URL); status != http.StatusUnauthorized {
				t.Fatalf("at/after deadline status=%d, want 401", status)
			}
		})
	}
	deadlineCase(t, "RP 300-second absolute limit", time.Hour, 299*time.Second, 300*time.Second)
	deadlineCase(t, "verified token expiry wins", 120*time.Second, 119*time.Second, 120*time.Second)
}

func responseCookie(t *testing.T, response *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range response.Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("response did not set cookie %q", name)
	return nil
}

func clientWithSessionCookie(t *testing.T, base *http.Client, serverURL string, cookie *http.Cookie) *http.Client {
	t.Helper()
	client := emptyClientWithJar(t, base)
	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	cookieCopy := *cookie
	client.Jar.SetCookies(parsed, []*http.Cookie{&cookieCopy})
	return client
}

func emptyClientWithJar(t *testing.T, base *http.Client) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := *base
	client.Jar = jar
	return &client
}

func fetchCSRFToken(t *testing.T, client *http.Client, serverURL string) string {
	t.Helper()
	response, err := client.Get(serverURL + "/csrf")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /csrf status=%d, want 200", response.StatusCode)
	}
	value, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func csrfRequest(t *testing.T, client *http.Client, serverURL, method, path, token, origin string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, serverURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("X-CSRF-Token", token)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func protectedStatus(t *testing.T, client *http.Client, serverURL string) int {
	t.Helper()
	response, err := client.Get(serverURL + "/protected")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	return response.StatusCode
}

// Why: 状態変更routeへCSRF middlewareを接続し忘れる回帰を防ぐ。
// Risk: 保護されたつもりのmutation/logoutが外部originから状態変更される。
// Contract: 実gorilla/csrfを通るPOST /mutationとPOST /logoutで、同一originの正規tokenのみ204。token無しとcross-originは403、副作用0、既存session不変。GET /logoutは405で失効しない。CSRFを通過したPOSTだけ変更またはstore失効する。
func TestMutationBoundary(t *testing.T) {
	initial := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	clock := &testClock{current: initial}
	auth := &fakeAuthenticator{identity: loginIdentity{
		Issuer: "https://issuer.invalid", Subject: "person-1",
		Audiences: []string{"client-1"}, ExpiresAt: initial.Add(time.Hour),
	}}
	server, client, _, state := newFakeRP(t, clock, auth)
	loginURL := startFakeLogin(t, server, client)
	loginResponse := callbackRequest(t, server, client, loginURL.Query().Get("state"), "code-mutation")
	if loginResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("login callback status=%d, want 303", loginResponse.StatusCode)
	}
	loginResponse.Body.Close()
	token := fetchCSRFToken(t, client, server.URL)

	missingToken := csrfRequest(t, client, server.URL, http.MethodPost, "/mutation", "", server.URL)
	if missingToken.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /mutation without token status=%d, want 403", missingToken.StatusCode)
	}
	missingToken.Body.Close()
	crossOrigin := csrfRequest(t, client, server.URL, http.MethodPost, "/mutation", token, "https://attacker.invalid")
	if crossOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin POST /mutation status=%d, want 403", crossOrigin.StatusCode)
	}
	crossOrigin.Body.Close()
	if got := mutationCount(state); got != 0 {
		t.Fatalf("rejected mutation side effects=%d, want 0", got)
	}
	if status := protectedStatus(t, client, server.URL); status != http.StatusOK {
		t.Fatalf("rejected mutation changed existing session: /protected=%d", status)
	}

	acceptedMutation := csrfRequest(t, client, server.URL, http.MethodPost, "/mutation", token, server.URL)
	if acceptedMutation.StatusCode != http.StatusNoContent {
		t.Fatalf("same-origin POST /mutation status=%d, want 204", acceptedMutation.StatusCode)
	}
	acceptedMutation.Body.Close()
	if got := mutationCount(state); got != 1 {
		t.Fatalf("accepted mutation side effects=%d, want 1", got)
	}

	for _, route := range []string{"/mutation", "/approval"} {
		t.Run("expired session "+route, func(t *testing.T) {
			caseClock := &testClock{current: initial}
			caseAuth := &fakeAuthenticator{identity: loginIdentity{
				Issuer: "https://issuer.invalid", Subject: "expired-route-subject",
				Audiences: []string{"client-1"}, ExpiresAt: initial.Add(time.Hour),
			}}
			caseServer, caseClient, _, caseState := newFakeRP(t, caseClock, caseAuth)
			caseLogin := startFakeLogin(t, caseServer, caseClient)
			caseCallback := callbackRequest(t, caseServer, caseClient, caseLogin.Query().Get("state"), "expired-route-code")
			if caseCallback.StatusCode != http.StatusSeeOther {
				t.Fatalf("setup login status=%d, want 303", caseCallback.StatusCode)
			}
			caseCallback.Body.Close()
			csrfToken := fetchCSRFToken(t, caseClient, caseServer.URL)
			if status := protectedStatus(t, caseClient, caseServer.URL); status != http.StatusOK {
				t.Fatalf("active-session control /protected status=%d, want 200", status)
			}

			caseClock.current = initial.Add(transactionTTL)
			response := csrfRequest(t, caseClient, caseServer.URL, http.MethodPost, route, csrfToken, caseServer.URL)
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("expired-session POST %s status=%d, want 401", route, response.StatusCode)
			}
			response.Body.Close()
			if got := mutationCount(caseState); got != 0 {
				t.Fatalf("expired-session POST %s mutation side effects=%d, want 0", route, got)
			}
			caseState.mu.Lock()
			approved := caseState.approvals["https://issuer.invalid\x00expired-route-subject"]
			caseState.mu.Unlock()
			if approved {
				t.Fatalf("expired-session POST %s recorded approval", route)
			}
			if status := protectedStatus(t, caseClient, caseServer.URL); status != http.StatusUnauthorized {
				t.Fatalf("expired-session POST %s did not revoke the session: /protected status=%d", route, status)
			}
		})
	}

	getLogout, err := client.Get(server.URL + "/logout")
	if err != nil {
		t.Fatal(err)
	}
	if getLogout.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /logout status=%d, want 405", getLogout.StatusCode)
	}
	getLogout.Body.Close()
	noTokenLogout := csrfRequest(t, client, server.URL, http.MethodPost, "/logout", "", server.URL)
	if noTokenLogout.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /logout without token status=%d, want 403", noTokenLogout.StatusCode)
	}
	noTokenLogout.Body.Close()
	crossOriginLogout := csrfRequest(t, client, server.URL, http.MethodPost, "/logout", token, "https://attacker.invalid")
	if crossOriginLogout.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin POST /logout status=%d, want 403", crossOriginLogout.StatusCode)
	}
	crossOriginLogout.Body.Close()
	if status := protectedStatus(t, client, server.URL); status != http.StatusOK {
		t.Fatalf("rejected logout invalidated existing session: /protected=%d", status)
	}
	acceptedLogout := csrfRequest(t, client, server.URL, http.MethodPost, "/logout", token, server.URL)
	if acceptedLogout.StatusCode != http.StatusNoContent {
		t.Fatalf("same-origin POST /logout status=%d, want 204", acceptedLogout.StatusCode)
	}
	acceptedLogout.Body.Close()
	if status := protectedStatus(t, client, server.URL); status != http.StatusUnauthorized {
		t.Fatalf("accepted logout left session active: /protected=%d", status)
	}
	if got := mutationCount(state); got != 1 {
		t.Fatalf("logout changed mutation count to %d, want 1", got)
	}
}

func mutationCount(state *rpState) int {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.mutations
}

// Why: 認証結果のPerson写像と本人承認の認可を別に保つ。
// Risk: email/subだけで別issuerを結合し、Agentの自己申告でHuman承認が行われる。
// Contract: 検証済みHumanは(issuer,sub)で別principalへ写像し同一emailでも自動結合しない。承認routeはHuman sessionだけが変更可能で、Agent/Workloadは403、Provider credentialと自己申告headerだけの要求は401、副作用0。認証成功だけではCapability Grantを生成しない。
func TestPrincipalBoundary(t *testing.T) {
	initial := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	clock := &testClock{current: initial}
	auth := &fakeAuthenticator{identities: map[string]loginIdentity{
		"person-one": {Issuer: "https://issuer.invalid", Subject: "subject-one", Email: "shared@example.invalid", Audiences: []string{"client-1"}, ExpiresAt: initial.Add(time.Hour)},
		"person-two": {Issuer: "https://issuer.invalid", Subject: "subject-two", Email: "shared@example.invalid", Audiences: []string{"client-1"}, ExpiresAt: initial.Add(time.Hour)},
	}}
	server, humanClient, sessions, state := newFakeRP(t, clock, auth)
	for _, code := range []string{"person-one", "person-two"} {
		loginURL := startFakeLogin(t, server, humanClient)
		response := callbackRequest(t, server, humanClient, loginURL.Query().Get("state"), code)
		if response.StatusCode != http.StatusSeeOther {
			t.Fatalf("Human login %q status=%d, want 303", code, response.StatusCode)
		}
		response.Body.Close()
	}
	if len(state.principals) != 2 {
		t.Fatalf("same-email identities merged or were omitted: principal count=%d", len(state.principals))
	}
	for _, subject := range []string{"subject-one", "subject-two"} {
		if _, ok := state.principals["https://issuer.invalid\x00"+subject]; !ok {
			t.Fatalf("issuer/sub principal missing for %q", subject)
		}
	}
	if len(state.approvals) != 0 {
		t.Fatalf("authentication success created an approval/capability: count=%d", len(state.approvals))
	}
	humanToken := fetchCSRFToken(t, humanClient, server.URL)
	humanApproval := csrfRequest(t, humanClient, server.URL, http.MethodPost, "/approval", humanToken, server.URL)
	if humanApproval.StatusCode != http.StatusNoContent {
		t.Fatalf("Human approval status=%d, want 204", humanApproval.StatusCode)
	}
	humanApproval.Body.Close()
	if len(state.approvals) != 1 || !state.approvals["https://issuer.invalid\x00subject-two"] {
		t.Fatalf("approval was not attributed to the authenticated (issuer,sub): approvals=%v", state.approvals)
	}

	for _, kind := range []string{"Agent", "Workload"} {
		t.Run(kind, func(t *testing.T) {
			client := clientWithPrincipal(t, humanClient, server.URL, sessions, kind, "synthetic-"+kind)
			token := fetchCSRFToken(t, client, server.URL)
			response := csrfRequest(t, client, server.URL, http.MethodPost, "/approval", token, server.URL)
			if response.StatusCode != http.StatusForbidden {
				t.Fatalf("%s approval status=%d, want 403", kind, response.StatusCode)
			}
			response.Body.Close()
			if len(state.approvals) != 1 {
				t.Fatalf("%s caused approval side effect: approvals=%v", kind, state.approvals)
			}
		})
	}

	selfAsserted := emptyClientWithJar(t, humanClient)
	selfToken := fetchCSRFToken(t, selfAsserted, server.URL)
	request, err := http.NewRequest(http.MethodPost, server.URL+"/approval", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", server.URL)
	request.Header.Set("X-CSRF-Token", selfToken)
	request.Header.Set("Authorization", "Bearer synthetic-provider-credential")
	request.Header.Set("X-Principal-Kind", "Human")
	request.Header.Set("X-Principal-Key", "https://issuer.invalid\\x00subject-two")
	response, err := selfAsserted.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("provider credential/self-asserted headers status=%d, want 401", response.StatusCode)
	}
	response.Body.Close()
	if len(state.approvals) != 1 {
		t.Fatalf("self-asserted request caused approval side effect: approvals=%v", state.approvals)
	}
}

func clientWithPrincipal(t *testing.T, base *http.Client, serverURL string, sessions *scs.SessionManager, kind, key string) *http.Client {
	t.Helper()
	ctx, err := sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	sessions.Put(ctx, principalKindKey, kind)
	sessions.Put(ctx, principalKey, key)
	token, _, err := sessions.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookieName, Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	return clientWithSessionCookie(t, base, serverURL, cookie)
}

// Why: 秘密漏洩と合成結果から実製品passへの誤集約を防ぐ。
// Risk: fixtureの形式一致を未実行の比較・provider接続の実測へ昇格する。
// Contract: 出力はallowlistのみ。Token/code/verifier/secret/cookie/DSN/CSRF鍵/config/read error canaryの出力0。未知/欠落/重複case、不正status、head/source不一致を拒否する。APP6のCI結果はbinary未観測をnullとし、field欠落と非null binaryを拒否する。その他caseのbinary必須と不一致拒否は維持する。schema受理と実測採用を分離し、MAN-MTLSはsynthetic_mtls_comparison、modeはciまたはmanual、provider digestは空とする。F-004のAPP fixture一括再ラベルはschemaに通り得るが、APP実行contextを使ったmTLS実測採用は拒否する。正しいCI実TLS比較はmanualと同じ条件で合成環境の範囲だけ採用可能。CI成功だけで実provider接続やIssue完了に昇格しない。CI/manualどちらも必要な観測がなければnot_verified。
func TestEvidenceBoundary(t *testing.T) {
	catalogBytes, err := os.ReadFile("cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		SchemaVersion int                          `json:"schema_version"`
		Suite         string                       `json:"suite"`
		Cases         []map[string]json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(catalogBytes, &catalog); err != nil {
		t.Fatalf("case catalog rejected: %v", err)
	}
	if catalog.SchemaVersion != 1 || catalog.Suite != "poc:identity" || len(catalog.Cases) != len(appCaseNames) {
		t.Fatalf("case catalog scope mismatch: version=%d suite=%q count=%d", catalog.SchemaVersion, catalog.Suite, len(catalog.Cases))
	}
	var topLevel map[string]json.RawMessage
	if err := decodeRejectDuplicateKeys(catalogBytes, &topLevel); err != nil || len(topLevel) != 3 || topLevel["schema_version"] == nil || topLevel["suite"] == nil || topLevel["cases"] == nil {
		t.Fatalf("case catalog top-level fields mismatch: count=%d err=%v", len(topLevel), err)
	}
	if catalog.SchemaVersion != 1 || catalog.Suite != "poc:identity" || len(catalog.Cases) != len(appCaseSpecifications) {
		t.Fatalf("case catalog scope mismatch: version=%d suite=%q count=%d", catalog.SchemaVersion, catalog.Suite, len(catalog.Cases))
	}
	sourceBytes, err := os.ReadFile("identity_test.go")
	if err != nil {
		t.Fatal(err)
	}
	sourceLines := strings.Split(string(sourceBytes), "\n")
	for i, want := range appCaseSpecifications {
		if want.Test != appCaseNames[i] {
			t.Fatalf("APP test order mismatch at %d: spec=%q evidence=%q", i, want.Test, appCaseNames[i])
		}
		var actual struct {
			Test     string `json:"test"`
			Why      string `json:"why"`
			Risk     string `json:"risk"`
			Contract string `json:"contract"`
			Package  string `json:"package"`
		}
		if len(catalog.Cases[i]) != 5 {
			t.Fatalf("case %d has %d fields, want exactly five", i, len(catalog.Cases[i]))
		}
		caseBytes, err := json.Marshal(catalog.Cases[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := decodeRejectDuplicateKeys(caseBytes, &actual); err != nil {
			t.Fatalf("case %d has unknown or invalid fields: %v", i, err)
		}
		if actual != want {
			t.Fatalf("case %d differs from the fixed five-field contract: got=%+v want=%+v", i, actual, want)
		}
		funcLine := -1
		for line, text := range sourceLines {
			if strings.HasPrefix(text, "func "+want.Test+"(") {
				funcLine = line
				break
			}
		}
		if funcLine < 3 || sourceLines[funcLine-3] != "// Why: "+want.Why || sourceLines[funcLine-2] != "// Risk: "+want.Risk || sourceLines[funcLine-1] != "// Contract: "+want.Contract {
			t.Fatalf("test %s does not have the exact adopted Why/Risk/Contract comments", want.Test)
		}
	}

	expected := syntheticEvidenceContext{
		HeadSHA:       strings.Repeat("a", 64),
		SourceOID:     strings.Repeat("a", 64),
		SourceSHA256:  strings.Repeat("b", 64),
		ExpectedClaim: "app_boundary_only",
	}
	goodExecution := syntheticExecutionFixture(expected)
	bundle, err := deriveSyntheticAPPBundle(goodExecution, expected)
	if err != nil {
		t.Fatalf("ER-T01 positive APP fixture was not emitted: %v", err)
	}
	var records []map[string]any
	if err := decodeRejectDuplicateKeys(bundle, &records); err != nil || len(records) != len(appCaseNames) {
		t.Fatalf("derived APP fixture bundle rejected: records=%d err=%v", len(records), err)
	}
	if records[0]["observed_at"] != "2026-12-08T21:00:00Z" || records[0]["elapsed_ms"] != float64(1234) {
		t.Fatalf("event-derived record time/elapsed mismatch: observed=%v elapsed=%v", records[0]["observed_at"], records[0]["elapsed_ms"])
	}
	accepted, err := validateAPPBundle(bundle, expected)
	if err != nil || len(accepted) != 6 {
		t.Fatalf("ER-T01 APP profile positive fixture: records=%d err=%v", len(accepted), err)
	}
	if got := admitSyntheticAPP(accepted[5], expected, "app_boundary_only"); got != "app_boundary_only" {
		t.Fatalf("APP boundary fixture claim=%q, want app_boundary_only", got)
	}
	claims := []string{"synthetic_tls_registry_only", "real_provider", "issue_accepted"}
	for _, claim := range claims {
		if got := admitSyntheticAPP(accepted[5], expected, claim); got != "not_verified" {
			t.Fatalf("APP execution was promoted to %s: %q", claim, got)
		}
	}
	relabelled := accepted[5]
	relabelled.CaseID = "MAN-MTLS"
	if got := admitSyntheticAPP(relabelled, expected, "synthetic_tls_registry_only"); got != "not_verified" {
		t.Fatalf("APP fixture relabelled as MAN-MTLS was admitted: %q", got)
	}
	wrongExpected := expected
	wrongExpected.SourceOID = strings.Repeat("f", 64)
	if got := admitSyntheticAPP(accepted[5], wrongExpected, "app_boundary_only"); got != "not_verified" {
		t.Fatalf("context-only source mismatch was admitted: %q", got)
	}
	wrongExpected = expected
	wrongExpected.HeadSHA = strings.Repeat("f", 64)
	if _, err := validateAPPBundle(bundle, wrongExpected); err == nil {
		t.Fatal("APP record was accepted against a different expected head")
	}
	duplicateJSON := bytes.Replace(bundle, []byte(`"case_id":"TestRPConfiguration"`), []byte(`"case_id":"TestRPConfiguration","case_id":"TestRPConfiguration"`), 1)
	if bytes.Equal(duplicateJSON, bundle) {
		t.Fatal("duplicate-key negative fixture was not applied")
	}
	if _, err := validateAPPBundle(duplicateJSON, expected); err == nil {
		t.Fatal("duplicate JSON key was accepted")
	}

	badBinaryValues := []struct {
		name  string
		value any
	}{
		{name: "empty string", value: ""},
		{name: "arbitrary digest", value: strings.Repeat("c", 64)},
		{name: "Go tool hash", value: "de0ae3e082ce7599eae4fb69fa2ef1e43b8f31ffd3fce62cdf81930aa9005050"},
	}
	for _, test := range badBinaryValues {
		t.Run("ER-T02 binary "+test.name, func(t *testing.T) {
			changed := cloneAPPRecords(records)
			changed[0]["rp_binary_sha256"] = test.value
			assertAPPRejected(t, changed, expected)
		})
	}
	for _, field := range []string{"case_id", "status", "evidence_kind", "source_oid", "rp_source_sha256", "rp_binary_sha256", "provider_image_digest", "observed_at", "elapsed_ms", "safe_observations", "limitations", "execution_mode"} {
		t.Run("required field missing "+field, func(t *testing.T) {
			changed := cloneAPPRecords(records)
			delete(changed[0], field)
			assertAPPRejected(t, changed, expected)
		})
	}

	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "source id mismatch", mutate: func(record map[string]any) { record["source_oid"] = strings.Repeat("d", 64) }},
		{name: "source hash mismatch", mutate: func(record map[string]any) { record["rp_source_sha256"] = strings.Repeat("e", 64) }},
		{name: "source field missing", mutate: func(record map[string]any) { delete(record, "source_oid") }},
		{name: "limitations changed", mutate: func(record map[string]any) { record["limitations"] = []string{"fixture_only"} }},
		{name: "kind changed", mutate: func(record map[string]any) { record["evidence_kind"] = "synthetic_mtls_comparison" }},
		{name: "mode changed", mutate: func(record map[string]any) { record["execution_mode"] = "manual" }},
		{name: "provider digest changed", mutate: func(record map[string]any) {
			record["provider_image_digest"] = map[string]string{"issuer": "sha256:" + strings.Repeat("f", 64)}
		}},
		{name: "status invalid", mutate: func(record map[string]any) { record["status"] = "pending" }},
	} {
		t.Run("schema "+test.name, func(t *testing.T) {
			changed := cloneAPPRecords(records)
			test.mutate(changed[0])
			assertAPPRejected(t, changed, expected)
		})
	}
	for _, test := range []struct {
		name string
		edit func([]map[string]any) []map[string]any
	}{
		{name: "unknown case", edit: func(value []map[string]any) []map[string]any { value[0]["case_id"] = "MAN-001"; return value }},
		{name: "missing case", edit: func(value []map[string]any) []map[string]any { return value[:5] }},
		{name: "duplicate case", edit: func(value []map[string]any) []map[string]any { value[5]["case_id"] = value[0]["case_id"]; return value }},
	} {
		t.Run("case set "+test.name, func(t *testing.T) {
			changed := test.edit(cloneAPPRecords(records))
			assertAPPRejected(t, changed, expected)
		})
	}

	canary := "APP6-SYNTHETIC-OUTPUT-CANARY"
	for _, field := range []string{"raw_error", "id_token", "access_token", "authorization_code", "pkce_verifier", "client_secret", "cookie", "dsn", "csrf_key", "config", "read_error"} {
		changed := cloneAPPRecords(records)
		changed[0][field] = canary
		data, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validateAPPBundle(data, expected); err == nil || strings.Contains(err.Error(), canary) {
			t.Fatalf("sensitive field %q was accepted or echoed: %v", field, err)
		}
	}
	t.Run("HTTP, logger, and process output reject synthetic canaries", func(t *testing.T) {
		var csrfKey [32]byte
		for i := range csrfKey {
			csrfKey[i] = 'K'
		}
		csrfKeyCanary := string(csrfKey[:])
		tokenCanary := "SYNTHETIC-ID-TOKEN-CANARY"
		codeCanary := "SYNTHETIC-AUTH-CODE-CANARY"
		clientSecretCanary := "SYNTHETIC-CLIENT-SECRET-CANARY"
		cookieCanary := "SYNTHETIC-COOKIE-CANARY"
		dsnCanary := "SYNTHETIC-DSN-CANARY"
		configCanary := "SYNTHETIC-CONFIG-CANARY"
		readErrorCanary := "SYNTHETIC-READ-ERROR-CANARY"

		clock := &testClock{current: time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)}
		config := RPConfig{Issuer: "https://issuer.invalid", ClientID: "client-1", RedirectURL: "https://rp.invalid/callback", Sessions: scs.New()}
		config.CSRFKeyFile = filepath.Join(t.TempDir(), readErrorCanary)
		if handler, err := NewRP(context.Background(), config, clock); handler != nil || err == nil || strings.Contains(err.Error(), readErrorCanary) {
			t.Fatal("CSRF key read error leaked its synthetic path or returned a handler")
		}
		keyPath := filepath.Join(t.TempDir(), "csrf.key")
		if err := os.WriteFile(keyPath, csrfKey[:], 0o600); err != nil {
			t.Fatal("could not prepare synthetic CSRF key fixture")
		}
		config.CSRFKeyFile = keyPath
		config.ClientSecretFile = filepath.Join(t.TempDir(), clientSecretCanary)
		if handler, err := NewRP(context.Background(), config, clock); handler != nil || err == nil || strings.Contains(err.Error(), clientSecretCanary) {
			t.Fatal("client secret read error leaked its synthetic path or returned a handler")
		}
		config.Issuer = "http://" + configCanary
		if handler, err := NewRP(context.Background(), config, clock); handler != nil || err == nil || strings.Contains(err.Error(), configCanary) {
			t.Fatal("invalid configuration leaked its synthetic value or returned a handler")
		}

		auth := &fakeAuthenticator{}
		sessions := scs.New()
		handler, _, err := buildRP(sessions, clock, csrfKey, "https://issuer.invalid", "client-1", "https://rp.invalid/callback", auth)
		if err != nil {
			t.Fatal("could not build synthetic RP fixture")
		}
		server := httptest.NewTLSServer(handler)
		defer server.Close()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal("could not create synthetic cookie jar")
		}
		client := server.Client()
		client.Jar = jar
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		defer client.CloseIdleConnections()
		serverURL, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal("could not parse synthetic server URL")
		}
		client.Jar.SetCookies(serverURL, []*http.Cookie{{Name: "synthetic_cookie", Value: cookieCanary, Path: "/"}})

		stdoutCapture, err := os.CreateTemp(t.TempDir(), "stdout")
		if err != nil {
			t.Fatal("could not capture process stdout")
		}
		stderrCapture, err := os.CreateTemp(t.TempDir(), "stderr")
		if err != nil {
			stdoutCapture.Close()
			t.Fatal("could not capture process stderr")
		}
		originalStdout, originalStderr, originalLogWriter := os.Stdout, os.Stderr, log.Writer()
		var appLog bytes.Buffer
		os.Stdout, os.Stderr = stdoutCapture, stderrCapture
		log.SetOutput(&appLog)
		capturing := true
		restoreOutput := func() {
			if capturing {
				os.Stdout, os.Stderr = originalStdout, originalStderr
				log.SetOutput(originalLogWriter)
				capturing = false
			}
		}
		t.Cleanup(func() {
			restoreOutput()
			stdoutCapture.Close()
			stderrCapture.Close()
		})

		var httpOutput strings.Builder
		appendResponse := func(response *http.Response) {
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal("could not read synthetic HTTP response")
			}
			httpOutput.Write(body)
			for name, values := range response.Header {
				httpOutput.WriteString(name)
				for _, value := range values {
					httpOutput.WriteString(value)
				}
			}
		}
		loginResponse, err := client.Get(server.URL + "/login")
		if err != nil {
			t.Fatal("synthetic login request failed")
		}
		appendResponse(loginResponse)
		loginURL, err := url.Parse(loginResponse.Header.Get("Location"))
		if err != nil {
			t.Fatal("synthetic authorization URL was invalid")
		}
		verifierCanary := auth.lastVerifier
		auth.err = fmt.Errorf("synthetic provider failure: token=%s secret=%s dsn=%s key=%s config=%s read=%s verifier=%s", tokenCanary, clientSecretCanary, dsnCanary, csrfKeyCanary, configCanary, readErrorCanary, verifierCanary)
		query := url.Values{"state": {loginURL.Query().Get("state")}, "code": {codeCanary}}
		request, err := http.NewRequest(http.MethodGet, server.URL+"/callback?"+query.Encode(), nil)
		if err != nil {
			t.Fatal("synthetic callback request could not be constructed")
		}
		callbackResponse, err := client.Do(request)
		if err != nil {
			t.Fatal("synthetic callback request failed")
		}
		appendResponse(callbackResponse)
		if callbackResponse.StatusCode != http.StatusBadGateway {
			t.Fatal("synthetic provider error did not reach the generic callback response")
		}
		restoreOutput()

		readCapturedFile := func(file *os.File) string {
			if err := file.Sync(); err != nil {
				t.Fatal("could not flush captured process output")
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				t.Fatal("could not rewind captured process output")
			}
			value, err := io.ReadAll(file)
			if err != nil {
				t.Fatal("could not read captured process output")
			}
			return string(value)
		}
		allOutput := httpOutput.String() + appLog.String() + readCapturedFile(stdoutCapture) + readCapturedFile(stderrCapture)
		for _, canary := range []string{tokenCanary, codeCanary, verifierCanary, clientSecretCanary, cookieCanary, dsnCanary, csrfKeyCanary, configCanary, readErrorCanary} {
			if strings.Contains(allOutput, canary) {
				t.Fatal("synthetic sensitive canary appeared in HTTP, logger, stdout, or stderr output")
			}
		}

		successAuth := &fakeAuthenticator{identity: loginIdentity{Issuer: "https://issuer.invalid", Subject: "synthetic-subject", Audiences: []string{"client-1"}, ExpiresAt: clock.Now().Add(time.Hour)}}
		successServer, successClient, successSessions, _ := newFakeRP(t, clock, successAuth)
		successLogin := startFakeLogin(t, successServer, successClient)
		successResponse := callbackRequest(t, successServer, successClient, successLogin.Query().Get("state"), "synthetic-success-code")
		if successResponse.StatusCode != http.StatusSeeOther {
			successResponse.Body.Close()
			t.Fatal("synthetic successful login did not complete")
		}
		sessionCookie := responseCookie(t, successResponse, sessionCookieName)
		successResponse.Body.Close()
		for _, canary := range []string{tokenCanary, codeCanary, verifierCanary, clientSecretCanary, cookieCanary, dsnCanary, csrfKeyCanary, configCanary, readErrorCanary, successAuth.lastCode, successAuth.lastVerifier} {
			if strings.Contains(sessionCookie.Value, canary) {
				t.Fatal("session cookie contains synthetic credential material")
			}
		}
		sessionContext, err := successSessions.Load(context.Background(), sessionCookie.Value)
		if err != nil {
			t.Fatal("could not read synthetic server-side session")
		}
		if successSessions.Get(sessionContext, transactionKey) != nil {
			t.Fatal("completed session retained the login transaction")
		}
		for _, key := range []string{"access_token", "id_token", "token", "client_secret"} {
			if successSessions.GetString(sessionContext, key) != "" {
				t.Fatal("completed session retained a token or client-secret field")
			}
		}
	})

	changedObservations := cloneAPPRecords(records)
	changedObservations[0]["safe_observations"] = map[string]any{"boundary_pass": true, "error": canary}
	assertAPPRejected(t, changedObservations, expected)

	canonical, err := canonicalEvidenceBytes(map[string]any{"注": "値", "case_id": "TestEvidenceBoundary"})
	wantCanonical := []byte("{\"case_id\":\"TestEvidenceBoundary\",\"注\":\"値\"}\n")
	if err != nil || !bytes.Equal(canonical, wantCanonical) {
		t.Fatalf("canonical UTF-8 JSON contract failed: bytes=%q want=%q err=%v", canonical, wantCanonical, err)
	}
	digest := sha256.Sum256(canonical)
	if got := fmt.Sprintf("%x", digest); len(got) != 64 {
		t.Fatalf("canonical record digest length=%d, want 64", len(got))
	}

	statuses, passEligible := classifySyntheticExecution(goodExecution)
	if !passEligible {
		t.Fatalf("fully joined synthetic execution not eligible: %v", statuses)
	}
	for _, name := range appCaseNames {
		if statuses[name] != "pass" {
			t.Fatalf("synthetic pass status for %s=%q", name, statuses[name])
		}
	}

	// Why: Preserve the adopted legacy fallback without treating a matching binary hash as complete evidence.
	// Risk: Artifact bytes, execution provenance, or failure joins can differ while a synthetic record looks consistent.
	// Contract: ER-T05 requires binary/context/artifact, executed-step, source-manifest, workflow, harness, environment, and observation gates. ER-T06/T07 retain only failures joined on run/attempt/job/artifact/case; unbound failures, incomplete runs, skip-only, and missing-only remain not_verified.
	legacyFixture := func(profile syntheticEvidenceProfile) syntheticExecution {
		legacy := syntheticExecutionFixture(expected)
		legacy.Profile = profile
		if profile.CaseSet != "APP-001..006" {
			legacy.ManifestCaseIDs = []string{profile.CaseSet}
			legacy.Events = []syntheticCaseEvent{{
				CaseID: profile.CaseSet, Level: "top-level", Outcome: "pass", RunID: legacy.RunID,
				Attempt: legacy.Attempt, JobID: legacy.JobID, ArtifactID: legacy.ArtifactID,
			}}
		}
		legacy.BinarySHA256 = strings.Repeat("c", 64)
		legacy.ContextBinarySHA256 = legacy.BinarySHA256
		legacy.ArtifactBinarySHA256 = legacy.BinarySHA256
		legacy.BinaryExecutedStep = true
		legacy.SourceManifestMatch = true
		legacy.WorkflowBound = true
		legacy.HarnessReviewed = true
		legacy.EnvironmentAuthorized = true
		legacy.RequiredObservationsComplete = true
		return legacy
	}
	legacyProfile := syntheticEvidenceProfile{CaseSet: "MAN-MTLS", EvidenceKind: "synthetic_mtls_comparison", ExecutionMode: "ci"}
	legacyCases := []struct {
		name       string
		profile    syntheticEvidenceProfile
		mutate     func(*syntheticExecution)
		wantStatus string
	}{
		{name: "MAN-MTLS CI full legacy gate", profile: legacyProfile, wantStatus: "synthetic_tls_registry_only"},
		{name: "MAN-MTLS manual full legacy gate", profile: syntheticEvidenceProfile{CaseSet: "MAN-MTLS", EvidenceKind: "synthetic_mtls_comparison", ExecutionMode: "manual"}, wantStatus: "synthetic_tls_registry_only"},
		{name: "binary missing", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.BinarySHA256, e.ContextBinarySHA256 = "", "" }, wantStatus: "not_verified"},
		{name: "binary null", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.BinarySHA256, e.ContextBinarySHA256 = "null", "null" }, wantStatus: "not_verified"},
		{name: "binary hash mismatch", profile: legacyProfile, mutate: func(e *syntheticExecution) {
			e.BinarySHA256, e.ContextBinarySHA256 = strings.Repeat("d", 64), strings.Repeat("d", 64)
		}, wantStatus: "not_verified"},
		{name: "artifact bytes mismatch", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.ArtifactBinarySHA256 = strings.Repeat("d", 64) }, wantStatus: "not_verified"},
		{name: "binary execution step missing", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.BinaryExecutedStep = false }, wantStatus: "not_verified"},
		{name: "source manifest mismatch", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.SourceManifestMatch = false }, wantStatus: "not_verified"},
		{name: "workflow binding missing", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.WorkflowBound = false }, wantStatus: "not_verified"},
		{name: "harness not reviewed", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.HarnessReviewed = false }, wantStatus: "not_verified"},
		{name: "environment not authorized", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.EnvironmentAuthorized = false }, wantStatus: "not_verified"},
		{name: "required observation missing", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.RequiredObservationsComplete = false }, wantStatus: "not_verified"},
		{name: "execution failed", profile: legacyProfile, mutate: func(e *syntheticExecution) { e.APIConclusion, e.JobConclusion, e.ExitCode = "failure", "failure", 1 }, wantStatus: "not_verified"},
		{name: "APP relabeled with other evidence kind", profile: syntheticEvidenceProfile{CaseSet: "APP-001..006", EvidenceKind: "synthetic_mtls_comparison", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "APP relabeled with manual mode", profile: syntheticEvidenceProfile{CaseSet: "APP-001..006", EvidenceKind: "app_boundary_fixture", ExecutionMode: "manual"}, wantStatus: "not_verified"},
		{name: "MAN-001 legacy gates remain closed", profile: syntheticEvidenceProfile{CaseSet: "MAN-001", EvidenceKind: "real_login", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "MAN-002 legacy gates remain closed", profile: syntheticEvidenceProfile{CaseSet: "MAN-002", EvidenceKind: "real_login", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "MAN-003 legacy gates remain closed", profile: syntheticEvidenceProfile{CaseSet: "MAN-003", EvidenceKind: "real_login", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "MAN-004 legacy gates remain closed", profile: syntheticEvidenceProfile{CaseSet: "MAN-004", EvidenceKind: "real_login", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "MAN-005 legacy gates remain closed", profile: syntheticEvidenceProfile{CaseSet: "MAN-005", EvidenceKind: "real_setup", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "MAN-006 legacy gates remain closed", profile: syntheticEvidenceProfile{CaseSet: "MAN-006", EvidenceKind: "real_machine_auth", ExecutionMode: "ci"}, wantStatus: "not_verified"},
		{name: "DEF-015 deferred owner gate remains closed", profile: syntheticEvidenceProfile{CaseSet: "DEF-015"}, wantStatus: "not_verified"},
		{name: "DEF-019 deferred owner gate remains closed", profile: syntheticEvidenceProfile{CaseSet: "DEF-019"}, wantStatus: "not_verified"},
	}
	profileVariants := []syntheticEvidenceProfile{
		legacyProfile,
		{CaseSet: "MAN-001", EvidenceKind: "real_login", ExecutionMode: "manual"},
		{CaseSet: "MAN-002", EvidenceKind: "real_login", ExecutionMode: "manual"},
		{CaseSet: "MAN-003", EvidenceKind: "real_login", ExecutionMode: "manual"},
		{CaseSet: "MAN-004", EvidenceKind: "real_login", ExecutionMode: "manual"},
		{CaseSet: "MAN-005", EvidenceKind: "real_setup", ExecutionMode: "manual"},
		{CaseSet: "MAN-006", EvidenceKind: "real_machine_auth", ExecutionMode: "manual"},
		{CaseSet: "DEF-015"},
		{CaseSet: "DEF-019"},
		{CaseSet: "APP-001..006", EvidenceKind: "real_login", ExecutionMode: "ci"},
		{CaseSet: "APP-001..006", EvidenceKind: "app_boundary_fixture", ExecutionMode: "manual"},
	}
	for _, profile := range profileVariants {
		for _, mutation := range []struct {
			name   string
			mutate func(*syntheticExecution)
		}{
			{name: "artifact bytes do not match", mutate: func(e *syntheticExecution) { e.ArtifactBinarySHA256 = strings.Repeat("d", 64) }},
			{name: "binary was not executed", mutate: func(e *syntheticExecution) { e.BinaryExecutedStep = false }},
			{name: "source manifest does not match", mutate: func(e *syntheticExecution) { e.SourceManifestMatch = false }},
		} {
			profile := profile
			mutation := mutation
			legacyCases = append(legacyCases, struct {
				name       string
				profile    syntheticEvidenceProfile
				mutate     func(*syntheticExecution)
				wantStatus string
			}{name: profile.CaseSet + " / " + profile.EvidenceKind + " / " + profile.ExecutionMode + " / " + mutation.name, profile: profile, mutate: mutation.mutate, wantStatus: "not_verified"})
		}
	}
	for _, test := range legacyCases {
		t.Run("ER-T05 "+test.name, func(t *testing.T) {
			execution := legacyFixture(test.profile)
			if test.mutate != nil {
				test.mutate(&execution)
			}
			observed, pass := classifySyntheticExecution(execution)
			caseID := test.profile.CaseSet
			if caseID == "APP-001..006" {
				caseID = appCaseNames[0]
			}
			if got := observed[caseID]; got != test.wantStatus || (test.wantStatus == "synthetic_tls_registry_only") != pass {
				t.Fatalf("legacy evidence profile=%+v status=%q pass=%v, want %q", test.profile, got, pass, test.wantStatus)
			}
		})
	}

	failure := syntheticExecutionFixture(expected)
	failure.APIConclusion = "failure"
	failure.JobConclusion = "failure"
	failure.ExitCode = 1
	failure.Events = nil
	for _, event := range syntheticExecutionFixture(expected).Events {
		if event.CaseID == appCaseNames[5] {
			continue
		}
		if event.CaseID == appCaseNames[2] && event.Level == "top-level" {
			event.Outcome = "fail"
		}
		failure.Events = append(failure.Events, event)
	}
	failure.Events = append(failure.Events, syntheticCaseEvent{CaseID: appCaseNames[2], Level: "subtest", Outcome: "skip", RunID: failure.RunID, Attempt: failure.Attempt, JobID: failure.JobID, ArtifactID: failure.ArtifactID})
	failureStatuses, failurePass := classifySyntheticExecution(failure)
	if failurePass || failureStatuses[appCaseNames[2]] != "fail" || failureStatuses[appCaseNames[5]] != "not_verified" {
		t.Fatalf("ER-T06/07 top-level failed case was not preserved independently: pass=%v statuses=%v", failurePass, failureStatuses)
	}
	if _, err := deriveSyntheticAPPBundle(failure, expected); err == nil {
		t.Fatal("bound failure was transformed into a pass bundle")
	}
	subtestFailure := syntheticExecutionFixture(expected)
	subtestFailure.APIConclusion = "failure"
	subtestFailure.JobConclusion = "failure"
	subtestFailure.ExitCode = 1
	for i := range subtestFailure.Events {
		if subtestFailure.Events[i].CaseID == appCaseNames[2] && subtestFailure.Events[i].Level == "subtest" {
			subtestFailure.Events[i].Outcome = "fail"
		}
	}
	subtestStatuses, subtestPass := classifySyntheticExecution(subtestFailure)
	if subtestPass || subtestStatuses[appCaseNames[2]] != "fail" {
		t.Fatalf("ER-T06/07 subtest failure was not retained: pass=%v statuses=%v", subtestPass, subtestStatuses)
	}
	failureWithWrongProfile := failure
	failureWithWrongProfile.Events = append([]syntheticCaseEvent(nil), failure.Events...)
	failureWithWrongProfile.Profile.EvidenceKind = "synthetic_mtls_comparison"
	wrongProfileStatuses, wrongProfilePass := classifySyntheticExecution(failureWithWrongProfile)
	if wrongProfilePass || wrongProfileStatuses[appCaseNames[2]] != "fail" {
		t.Fatalf("bound APP fail was suppressed by a mismatched evidence profile: pass=%v statuses=%v", wrongProfilePass, wrongProfileStatuses)
	}

	for _, test := range []struct {
		name   string
		mutate func(*syntheticExecution, int)
	}{
		{name: "different run", mutate: func(e *syntheticExecution, i int) { e.Events[i].RunID = "other-run" }},
		{name: "different attempt", mutate: func(e *syntheticExecution, i int) { e.Events[i].Attempt = "other-attempt" }},
		{name: "different job", mutate: func(e *syntheticExecution, i int) { e.Events[i].JobID = "other-job" }},
		{name: "different artifact", mutate: func(e *syntheticExecution, i int) { e.Events[i].ArtifactID = "other-artifact" }},
		{name: "incomplete run", mutate: func(e *syntheticExecution, _ int) { e.Completed = false }},
	} {
		t.Run("ER-T06 unbound failure "+test.name, func(t *testing.T) {
			execution := failure
			execution.Events = append([]syntheticCaseEvent(nil), failure.Events...)
			failIndex := -1
			for i := range execution.Events {
				if execution.Events[i].CaseID == appCaseNames[2] && execution.Events[i].Outcome == "fail" {
					failIndex = i
					break
				}
			}
			if failIndex < 0 {
				t.Fatal("bound failure fixture is missing its fail event")
			}
			test.mutate(&execution, failIndex)
			observed, pass := classifySyntheticExecution(execution)
			if pass || observed[appCaseNames[2]] != "not_verified" {
				t.Fatalf("unbound/incomplete failure became a case fail or pass: pass=%v statuses=%v", pass, observed)
			}
		})
	}

	for _, test := range []struct {
		name   string
		mutate func(*syntheticExecution)
	}{
		{name: "harness unreviewed", mutate: func(e *syntheticExecution) { e.HarnessReviewed = false }},
		{name: "environment unauthorized", mutate: func(e *syntheticExecution) { e.EnvironmentAuthorized = false }},
		{name: "required observation incomplete", mutate: func(e *syntheticExecution) { e.RequiredObservationsComplete = false }},
	} {
		t.Run("ER-T06 legacy bound failure retains fail with "+test.name, func(t *testing.T) {
			execution := legacyFixture(legacyProfile)
			execution.APIConclusion, execution.JobConclusion, execution.ExitCode = "failure", "failure", 1
			execution.Events[0].Outcome = "fail"
			test.mutate(&execution)
			observed, pass := classifySyntheticExecution(execution)
			if pass || observed[legacyProfile.CaseSet] != "fail" {
				t.Fatalf("bound legacy failure was not retained separately from pass gates: pass=%v statuses=%v", pass, observed)
			}
		})
	}

	for _, test := range []struct {
		name   string
		mutate func(*syntheticExecution)
	}{
		{name: "different run", mutate: func(e *syntheticExecution) { e.Events[0].RunID = "other-run" }},
		{name: "different attempt", mutate: func(e *syntheticExecution) { e.Events[0].Attempt = "other-attempt" }},
		{name: "different job", mutate: func(e *syntheticExecution) { e.Events[0].JobID = "other-job" }},
		{name: "different artifact", mutate: func(e *syntheticExecution) { e.Events[0].ArtifactID = "other-artifact" }},
		{name: "incomplete run", mutate: func(e *syntheticExecution) { e.Completed = false }},
	} {
		t.Run("ER-T06 legacy unbound failure "+test.name, func(t *testing.T) {
			execution := legacyFixture(legacyProfile)
			execution.APIConclusion, execution.JobConclusion, execution.ExitCode = "failure", "failure", 1
			execution.Events[0].Outcome = "fail"
			test.mutate(&execution)
			observed, pass := classifySyntheticExecution(execution)
			if pass || observed[legacyProfile.CaseSet] != "not_verified" {
				t.Fatalf("unbound/incomplete legacy failure became a case fail or pass: pass=%v statuses=%v", pass, observed)
			}
		})
	}

	apiFailureOnly := syntheticExecutionFixture(expected)
	apiFailureOnly.APIConclusion = "failure"
	apiFailureOnly.JobConclusion = "failure"
	apiFailureOnly.ExitCode = 1
	apiFailureOnly.Events = nil
	apiOnlyStatuses, apiOnlyPass := classifySyntheticExecution(apiFailureOnly)
	if apiOnlyPass || apiOnlyStatuses[appCaseNames[0]] != "not_verified" {
		t.Fatalf("API failure alone was treated as a case failure: pass=%v statuses=%v", apiOnlyPass, apiOnlyStatuses)
	}

	for _, test := range []struct {
		name      string
		level     string
		addSkip   bool
		omitOther bool
	}{
		{name: "top-level fail with same-case skip and missing other case", level: "top-level", addSkip: true, omitOther: true},
		{name: "subtest fail with same-case skip and missing other case", level: "subtest", addSkip: true, omitOther: true},
		{name: "top-level fail with same-case skip", level: "top-level", addSkip: true},
		{name: "subtest fail with same-case skip", level: "subtest", addSkip: true},
		{name: "top-level fail with missing other case", level: "top-level", omitOther: true},
		{name: "subtest fail with missing other case", level: "subtest", omitOther: true},
	} {
		t.Run("ER-T07 bound fail retention "+test.name, func(t *testing.T) {
			execution := syntheticExecutionFixture(expected)
			execution.APIConclusion, execution.JobConclusion, execution.ExitCode = "failure", "failure", 1
			for i := range execution.Events {
				if execution.Events[i].CaseID == appCaseNames[2] && execution.Events[i].Level == test.level {
					execution.Events[i].Outcome = "fail"
				}
			}
			if test.addSkip {
				execution.Events = append(execution.Events, syntheticCaseEvent{CaseID: appCaseNames[2], Level: "subtest", Outcome: "skip", RunID: execution.RunID, Attempt: execution.Attempt, JobID: execution.JobID, ArtifactID: execution.ArtifactID})
			}
			if test.omitOther {
				filtered := execution.Events[:0]
				for _, event := range execution.Events {
					if event.CaseID != appCaseNames[5] {
						filtered = append(filtered, event)
					}
				}
				execution.Events = filtered
			}
			observed, pass := classifySyntheticExecution(execution)
			if pass || observed[appCaseNames[2]] != "fail" || observed[appCaseNames[5]] != "not_verified" {
				t.Fatalf("bound fail was lost beside skip/missing case: pass=%v statuses=%v", pass, observed)
			}
			if _, err := deriveSyntheticAPPBundle(execution, expected); err == nil {
				t.Fatal("failed execution produced a derived pass bundle")
			}
		})
	}

	missingArtifact := failure
	missingArtifact.ArtifactBound = false
	missingArtifactStatuses, missingArtifactPass := classifySyntheticExecution(missingArtifact)
	if missingArtifactPass || missingArtifactStatuses[appCaseNames[2]] != "not_verified" {
		t.Fatalf("unbound artifact failure was admitted: pass=%v statuses=%v", missingArtifactPass, missingArtifactStatuses)
	}
	unrelatedFailure := syntheticExecutionFixture(expected)
	unrelatedFailure.APIConclusion = "failure"
	unrelatedFailure.JobConclusion = "failure"
	unrelatedFailure.ExitCode = 1
	unrelatedFailure.Events[0].Outcome = "fail"
	unrelatedFailure.Events[0].JobID = "other-job"
	unrelatedStatuses, unrelatedPass := classifySyntheticExecution(unrelatedFailure)
	if unrelatedPass || unrelatedStatuses[appCaseNames[0]] != "not_verified" {
		t.Fatalf("unrelated job failure was used as APP failure: pass=%v statuses=%v", unrelatedPass, unrelatedStatuses)
	}
	for _, test := range []struct {
		name   string
		mutate func(*syntheticExecution)
	}{
		{name: "skip only", mutate: func(execution *syntheticExecution) { execution.Events[1].Outcome = "skip" }},
		{name: "missing case events", mutate: func(execution *syntheticExecution) { execution.Events = execution.Events[2:] }},
		{name: "duplicate case event", mutate: func(execution *syntheticExecution) { execution.Events = append(execution.Events, execution.Events[0]) }},
		{name: "unknown case event", mutate: func(execution *syntheticExecution) {
			event := execution.Events[0]
			event.CaseID = "MAN-001"
			execution.Events = append(execution.Events, event)
		}},
		{name: "manifest mismatch", mutate: func(execution *syntheticExecution) { execution.ManifestCaseIDs[0] = "MAN-001" }},
		{name: "package incomplete", mutate: func(execution *syntheticExecution) { execution.PackageComplete = false }},
		{name: "different attempt", mutate: func(execution *syntheticExecution) { execution.Events[0].Attempt = "2" }},
		{name: "different artifact", mutate: func(execution *syntheticExecution) { execution.Events[0].ArtifactID = "other-artifact" }},
		{name: "different source", mutate: func(execution *syntheticExecution) { execution.SourceSHA256 = strings.Repeat("e", 64) }},
	} {
		t.Run("ER-T07 "+test.name, func(t *testing.T) {
			execution := syntheticExecutionFixture(expected)
			test.mutate(&execution)
			observed, pass := classifySyntheticExecution(execution)
			if pass || observed[appCaseNames[0]] != "not_verified" {
				t.Fatalf("unbound/incomplete execution was admitted: pass=%v statuses=%v", pass, observed)
			}
			if _, err := deriveSyntheticAPPBundle(execution, expected); err == nil {
				t.Fatal("unbound/incomplete execution produced an APP pass bundle")
			}
		})
	}
	wrongHead := syntheticExecutionFixture(expected)
	wrongHead.HeadSHA = strings.Repeat("f", 64)
	wrongHeadStatuses, wrongHeadPass := classifySyntheticExecution(wrongHead)
	if wrongHeadPass || wrongHeadStatuses[appCaseNames[0]] != "not_verified" {
		t.Fatalf("head mismatch was admitted: pass=%v statuses=%v", wrongHeadPass, wrongHeadStatuses)
	}
}

var errEvidenceRejected = errors.New("evidence rejected")

var appCaseNames = []string{
	"TestRPConfiguration",
	"TestLoginTransaction",
	"TestSessionLifecycle",
	"TestMutationBoundary",
	"TestPrincipalBoundary",
	"TestEvidenceBoundary",
}

type appCaseSpecification struct {
	Test     string `json:"test"`
	Why      string `json:"why"`
	Risk     string `json:"risk"`
	Contract string `json:"contract"`
	Package  string `json:"package"`
}

var appCaseSpecifications = []appCaseSpecification{
	{Test: "TestRPConfiguration", Why: "誤設定や認証adapterの失敗からHuman sessionを発行する配線ミスを防ぐ。", Risk: "未設定client、検証disable、または失敗を無視したcallbackが認証済みになる。", Contract: "空Issuer/ClientID、非HTTPS Issuer/Redirect、userinfo付きURL、CSRFKeyFile欠落/読取不能/非regular/他者permission/実読込長!=32、RootCAPEM空/解析不可と未知設定fieldはhandler無し・外部通信0で拒否する。32 raw bytesのprivate鍵と明示CAのTLS httptestは起動する。別CA trust、metadataのHTTP authorize/token、HTTP JWKS要求、redirectは成功扱いせずsession発行0。公開RPConfigにはHTTPClient/Transport/TLSConfig/検証disable/callback/dial overrideを持たせず、直列化入力の同名fieldも拒否する。実go-oidc adapterへ不透明なmalformed ID Tokenを1件渡したcallbackは400かつsession発行0、次の/protectedは401。交換通信失敗は502/503かつsession発行0。", Package: "github.com/AkatukiSora/personal-os/experiments/identity"},
	{Test: "TestLoginTransaction", Why: "別browserや別providerの取引と正常な認証結果を誤って結合しない。", Risk: "state/nonce/PKCEの呼出し配線または取引消費を省略して他人のsessionを作る。", Contract: "GET /loginはoauth2のGenerateVerifier/S256ChallengeOptionとoidc.Nonceを使用しcode/openid/S256を送る。交換へ同じ取引のverifierとredirectを渡す。stateはbrowser/providerへ固定し単回消費、300秒で失効する。missing/other-browser/provider変更/replay/期限到達は交換0かつ400。検証済み結果のnonce欠落/不一致、空subject、または複数audienceは400かつsession発行0。single-audienceの正常な別取引だけ303後200。", Package: "github.com/AkatukiSora/personal-os/experiments/identity"},
	{Test: "TestSessionLifecycle", Why: "アプリのsession設定と失効storeの接続が欠けたままブラウザ権限を残さない。", Risk: "ログイン前cookieの固定、cookieだけのlogout、期限延長で失効が効かない。", Contract: "__Host-personal_os_sessionはSecure/HttpOnly/Path=/、Domain無し、SameSite=LaxでTokenを格納しない。ログインでscs.RenewTokenを呼び旧cookie401、新cookie200。有効CSRF付きlogoutのstore削除commit後はコピーcookieも次要求401、別session200。deadline=min(login+300s,verified expiry)の直前のみ200、到達/直後401。IdP不達でdeadlineを延長せず、refreshしない。", Package: "github.com/AkatukiSora/personal-os/experiments/identity"},
	{Test: "TestMutationBoundary", Why: "状態変更routeへCSRF middlewareを接続し忘れる回帰を防ぐ。", Risk: "保護されたつもりのmutation/logoutが外部originから状態変更される。", Contract: "実gorilla/csrfを通るPOST /mutationとPOST /logoutで、同一originの正規tokenのみ204。token無しとcross-originは403、副作用0、既存session不変。GET /logoutは405で失効しない。CSRFを通過したPOSTだけ変更またはstore失効する。", Package: "github.com/AkatukiSora/personal-os/experiments/identity"},
	{Test: "TestPrincipalBoundary", Why: "認証結果のPerson写像と本人承認の認可を別に保つ。", Risk: "email/subだけで別issuerを結合し、Agentの自己申告でHuman承認が行われる。", Contract: "検証済みHumanは(issuer,sub)で別principalへ写像し同一emailでも自動結合しない。承認routeはHuman sessionだけが変更可能で、Agent/Workloadは403、Provider credentialと自己申告headerだけの要求は401、副作用0。認証成功だけではCapability Grantを生成しない。", Package: "github.com/AkatukiSora/personal-os/experiments/identity"},
	{Test: "TestEvidenceBoundary", Why: "秘密漏洩と合成結果から実製品passへの誤集約を防ぐ。", Risk: "fixtureの形式一致を未実行の比較・provider接続の実測へ昇格する。", Contract: "出力はallowlistのみ。Token/code/verifier/secret/cookie/DSN/CSRF鍵/config/read error canaryの出力0。未知/欠落/重複case、不正status、head/source不一致を拒否する。APP6のCI結果はbinary未観測をnullとし、field欠落と非null binaryを拒否する。その他caseのbinary必須と不一致拒否は維持する。schema受理と実測採用を分離し、MAN-MTLSはsynthetic_mtls_comparison、modeはciまたはmanual、provider digestは空とする。F-004のAPP fixture一括再ラベルはschemaに通り得るが、APP実行contextを使ったmTLS実測採用は拒否する。正しいCI実TLS比較はmanualと同じ条件で合成環境の範囲だけ採用可能。CI成功だけで実provider接続やIssue完了に昇格しない。CI/manualどちらも必要な観測がなければnot_verified。", Package: "github.com/AkatukiSora/personal-os/experiments/identity"},
}

type appEvidenceRecord struct {
	CaseID           string            `json:"case_id"`
	Status           string            `json:"status"`
	EvidenceKind     string            `json:"evidence_kind"`
	SourceOID        string            `json:"source_oid"`
	SourceSHA256     string            `json:"rp_source_sha256"`
	BinarySHA256     json.RawMessage   `json:"rp_binary_sha256"`
	ProviderImage    map[string]string `json:"provider_image_digest"`
	ObservedAt       string            `json:"observed_at"`
	ElapsedMS        int64             `json:"elapsed_ms"`
	SafeObservations map[string]bool   `json:"safe_observations"`
	Limitations      []string          `json:"limitations"`
	ExecutionMode    string            `json:"execution_mode"`
}

type syntheticEvidenceContext struct {
	HeadSHA       string
	SourceOID     string
	SourceSHA256  string
	ExpectedClaim string
}

func appEvidenceFixture(caseName string, expected syntheticEvidenceContext, observed time.Time, elapsed int64) map[string]any {
	return map[string]any{
		"case_id":               caseName,
		"status":                "pass",
		"evidence_kind":         "app_boundary_fixture",
		"source_oid":            expected.SourceOID,
		"rp_source_sha256":      expected.SourceSHA256,
		"rp_binary_sha256":      nil,
		"provider_image_digest": map[string]string{},
		"observed_at":           observed.UTC().Format(time.RFC3339),
		"elapsed_ms":            elapsed,
		"safe_observations":     map[string]bool{"boundary_pass": true},
		"limitations":           []string{"fixture_only", "binary_not_observed"},
		"execution_mode":        "ci",
	}
}

func decodeRejectDuplicateKeys(data []byte, target any) error {
	scan := json.NewDecoder(bytes.NewReader(data))
	var consume func() error
	consume = func() error {
		token, err := scan.Token()
		if err != nil {
			return err
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]bool)
			for scan.More() {
				keyToken, err := scan.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok || seen[key] {
					return errEvidenceRejected
				}
				seen[key] = true
				if err := consume(); err != nil {
					return err
				}
			}
			close, err := scan.Token()
			if err != nil || close != json.Delim('}') {
				return errEvidenceRejected
			}
		case '[':
			for scan.More() {
				if err := consume(); err != nil {
					return err
				}
			}
			close, err := scan.Token()
			if err != nil || close != json.Delim(']') {
				return errEvidenceRejected
			}
		default:
			return errEvidenceRejected
		}
		return nil
	}
	if err := consume(); err != nil {
		return errEvidenceRejected
	}
	if _, err := scan.Token(); err != io.EOF {
		return errEvidenceRejected
	}
	strict := json.NewDecoder(bytes.NewReader(data))
	strict.DisallowUnknownFields()
	if strict.Decode(target) != nil || strict.Decode(&struct{}{}) != io.EOF {
		return errEvidenceRejected
	}
	return nil
}

func deriveSyntheticAPPBundle(execution syntheticExecution, expected syntheticEvidenceContext) ([]byte, error) {
	statuses, passEligible := classifySyntheticExecution(execution)
	if !passEligible || execution.HeadSHA != expected.HeadSHA || execution.SourceOID != expected.SourceOID || execution.SourceSHA256 != expected.SourceSHA256 {
		return nil, errEvidenceRejected
	}
	for _, name := range appCaseNames {
		if statuses[name] != "pass" {
			return nil, errEvidenceRejected
		}
	}
	records := make([]map[string]any, 0, len(appCaseNames))
	for _, event := range execution.Events {
		if event.Level != "top-level" || event.Outcome != "pass" {
			continue
		}
		if event.Time.IsZero() || event.Elapsed < 0 {
			return nil, errEvidenceRejected
		}
		records = append(records, appEvidenceFixture(event.CaseID, expected, event.Time, int64(event.Elapsed/time.Millisecond)))
	}
	if len(records) != len(appCaseNames) {
		return nil, errEvidenceRejected
	}
	for index, record := range records {
		if record["case_id"] != appCaseNames[index] {
			return nil, errEvidenceRejected
		}
	}
	bundle, err := json.Marshal(records)
	if err != nil {
		return nil, errEvidenceRejected
	}
	return append(bundle, '\n'), nil
}

func validateAPPBundle(data []byte, expected syntheticEvidenceContext) ([]appEvidenceRecord, error) {
	var raws []json.RawMessage
	if err := decodeRejectDuplicateKeys(data, &raws); err != nil {
		return nil, errEvidenceRejected
	}
	if len(raws) != len(appCaseNames) || !isLowerHex(expected.HeadSHA, 40, 64) || expected.SourceOID != expected.HeadSHA || !isLowerHex(expected.SourceSHA256, 64) {
		return nil, errEvidenceRejected
	}
	requiredFields := []string{"case_id", "status", "evidence_kind", "source_oid", "rp_source_sha256", "rp_binary_sha256", "provider_image_digest", "observed_at", "elapsed_ms", "safe_observations", "limitations", "execution_mode"}
	seen := make(map[string]bool, len(appCaseNames))
	records := make([]appEvidenceRecord, 0, len(raws))
	for _, raw := range raws {
		var fields map[string]json.RawMessage
		if decodeRejectDuplicateKeys(raw, &fields) != nil || len(fields) != len(requiredFields) {
			return nil, errEvidenceRejected
		}
		for _, field := range requiredFields {
			if _, ok := fields[field]; !ok {
				return nil, errEvidenceRejected
			}
		}
		var record appEvidenceRecord
		if decodeRejectDuplicateKeys(raw, &record) != nil {
			return nil, errEvidenceRejected
		}
		if !isAPPCase(record.CaseID) || seen[record.CaseID] || !isLowerHex(record.SourceOID, 40, 64) || record.SourceOID != expected.HeadSHA || record.SourceOID != expected.SourceOID || !isLowerHex(record.SourceSHA256, 64) || record.SourceSHA256 != expected.SourceSHA256 {
			return nil, errEvidenceRejected
		}
		seen[record.CaseID] = true
		if record.Status != "pass" && record.Status != "fail" && record.Status != "not_verified" {
			return nil, errEvidenceRejected
		}
		if record.EvidenceKind != "app_boundary_fixture" || record.ExecutionMode != "ci" || string(record.BinarySHA256) != "null" || record.ProviderImage == nil || len(record.ProviderImage) != 0 || !reflect.DeepEqual(record.Limitations, []string{"fixture_only", "binary_not_observed"}) || !reflect.DeepEqual(record.SafeObservations, map[string]bool{"boundary_pass": true}) {
			return nil, errEvidenceRejected
		}
		observed, err := time.Parse(time.RFC3339, record.ObservedAt)
		if err != nil || observed.UTC().Format(time.RFC3339) != record.ObservedAt || record.ElapsedMS < 0 {
			return nil, errEvidenceRejected
		}
		records = append(records, record)
	}
	for _, name := range appCaseNames {
		if !seen[name] {
			return nil, errEvidenceRejected
		}
	}
	return records, nil
}

func admitSyntheticAPP(record appEvidenceRecord, expected syntheticEvidenceContext, claim string) string {
	if !isAPPCase(record.CaseID) || claim != expected.ExpectedClaim || claim != "app_boundary_only" || record.Status != "pass" || record.EvidenceKind != "app_boundary_fixture" || record.ExecutionMode != "ci" || string(record.BinarySHA256) != "null" || record.SourceOID != expected.HeadSHA || record.SourceOID != expected.SourceOID || record.SourceSHA256 != expected.SourceSHA256 {
		return "not_verified"
	}
	return "app_boundary_only"
}

func assertAPPRejected(t *testing.T, records []map[string]any, expected syntheticEvidenceContext) {
	t.Helper()
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validateAPPBundle(data, expected); err == nil {
		t.Fatal("invalid APP evidence bundle was accepted")
	}
}

func cloneAPPRecords(records []map[string]any) []map[string]any {
	cloned := make([]map[string]any, 0, len(records))
	for _, record := range records {
		copy := make(map[string]any, len(record))
		for key, value := range record {
			copy[key] = value
		}
		cloned = append(cloned, copy)
	}
	return cloned
}

func isAPPCase(name string) bool {
	for _, accepted := range appCaseNames {
		if name == accepted {
			return true
		}
	}
	return false
}

func isLowerHex(value string, lengths ...int) bool {
	validLength := false
	for _, length := range lengths {
		validLength = validLength || len(value) == length
	}
	if !validLength {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func canonicalEvidenceBytes(value any) ([]byte, error) {
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, errEvidenceRejected
	}
	return output.Bytes(), nil
}

type syntheticCaseEvent struct {
	CaseID     string
	Level      string
	Outcome    string
	RunID      string
	Attempt    string
	JobID      string
	ArtifactID string
	Time       time.Time
	Elapsed    time.Duration
}

type syntheticEvidenceProfile struct {
	CaseSet       string
	EvidenceKind  string
	ExecutionMode string
}

type syntheticExecution struct {
	Profile                      syntheticEvidenceProfile
	RunID                        string
	Attempt                      string
	JobID                        string
	ArtifactID                   string
	Completed                    bool
	APIConclusion                string
	JobConclusion                string
	ExitCode                     int
	PackageComplete              bool
	ArtifactBound                bool
	ExecutionBound               bool
	BinarySHA256                 string
	ContextBinarySHA256          string
	ArtifactBinarySHA256         string
	BinaryExecutedStep           bool
	SourceManifestMatch          bool
	WorkflowBound                bool
	HarnessReviewed              bool
	EnvironmentAuthorized        bool
	RequiredObservationsComplete bool
	HeadSHA                      string
	ExpectedHeadSHA              string
	SourceOID                    string
	ExpectedSourceOID            string
	SourceSHA256                 string
	ExpectedSourceSHA            string
	ManifestCaseIDs              []string
	Events                       []syntheticCaseEvent
}

func syntheticExecutionFixture(expected syntheticEvidenceContext) syntheticExecution {
	execution := syntheticExecution{
		Profile: syntheticEvidenceProfile{CaseSet: "APP-001..006", EvidenceKind: "app_boundary_fixture", ExecutionMode: "ci"},
		RunID:   "run-synthetic", Attempt: "1", JobID: "job-synthetic", ArtifactID: "artifact-synthetic",
		Completed: true, APIConclusion: "success", JobConclusion: "success", ExitCode: 0, PackageComplete: true,
		ArtifactBound: true, ExecutionBound: true, HeadSHA: expected.HeadSHA, ExpectedHeadSHA: expected.HeadSHA,
		SourceOID: expected.SourceOID, ExpectedSourceOID: expected.SourceOID, SourceSHA256: expected.SourceSHA256, ExpectedSourceSHA: expected.SourceSHA256,
		ManifestCaseIDs: append([]string(nil), appCaseNames...),
	}
	eventTime := time.Date(2026, 12, 9, 6, 0, 0, 987_000_000, time.FixedZone("synthetic", 9*60*60))
	for _, name := range appCaseNames {
		for _, level := range []string{"top-level", "subtest"} {
			execution.Events = append(execution.Events, syntheticCaseEvent{
				CaseID: name, Level: level, Outcome: "pass", RunID: execution.RunID, Attempt: execution.Attempt,
				JobID: execution.JobID, ArtifactID: execution.ArtifactID, Time: eventTime,
				Elapsed: 1234*time.Millisecond + 999*time.Microsecond,
			})
		}
	}
	return execution
}

func classifySyntheticExecution(execution syntheticExecution) (map[string]string, bool) {
	if execution.Profile.CaseSet != "APP-001..006" {
		return classifySyntheticLegacyExecution(execution)
	}
	statuses := make(map[string]string, len(appCaseNames))
	for _, name := range appCaseNames {
		statuses[name] = "not_verified"
	}
	if !syntheticExecutionCommonBound(execution) {
		return statuses, false
	}
	matching := make(map[string][]syntheticCaseEvent, len(appCaseNames))
	for _, event := range execution.Events {
		if event.RunID == execution.RunID && event.Attempt == execution.Attempt && event.JobID == execution.JobID && event.ArtifactID == execution.ArtifactID && isAPPCase(event.CaseID) {
			matching[event.CaseID] = append(matching[event.CaseID], event)
		}
	}
	for _, name := range appCaseNames {
		for _, event := range matching[name] {
			if event.Outcome == "fail" {
				statuses[name] = "fail"
				break
			}
		}
	}
	profileMatches := execution.Profile.EvidenceKind == "app_boundary_fixture" && execution.Profile.ExecutionMode == "ci"
	if !profileMatches {
		return statuses, false
	}
	allPass := execution.APIConclusion == "success" && execution.JobConclusion == "success" && execution.ExitCode == 0 && execution.PackageComplete && reflect.DeepEqual(execution.ManifestCaseIDs, appCaseNames)
	for _, name := range appCaseNames {
		if statuses[name] == "fail" {
			allPass = false
			continue
		}
		topLevelPasses := 0
		for _, event := range matching[name] {
			switch {
			case event.Level == "top-level" && event.Outcome == "pass":
				topLevelPasses++
			case event.Level == "subtest" && event.Outcome == "pass":
			case (event.Level == "top-level" || event.Level == "subtest") && event.Outcome == "skip":
				statuses[name] = "not_verified"
				allPass = false
			case event.Level != "top-level" && event.Level != "subtest":
				allPass = false
			default:
				allPass = false
			}
		}
		if topLevelPasses != 1 {
			allPass = false
		}
	}
	for _, event := range execution.Events {
		if !isAPPCase(event.CaseID) || event.RunID != execution.RunID || event.Attempt != execution.Attempt || event.JobID != execution.JobID || event.ArtifactID != execution.ArtifactID {
			allPass = false
		}
	}
	if !allPass {
		return statuses, false
	}
	for _, name := range appCaseNames {
		statuses[name] = "pass"
	}
	return statuses, true
}

func syntheticExecutionCommonBound(execution syntheticExecution) bool {
	return execution.Completed && execution.ArtifactBound && execution.ExecutionBound && execution.RunID != "" && execution.Attempt != "" && execution.JobID != "" && execution.ArtifactID != "" && execution.HeadSHA == execution.ExpectedHeadSHA && execution.SourceOID == execution.ExpectedSourceOID && execution.SourceOID == execution.HeadSHA && execution.SourceSHA256 == execution.ExpectedSourceSHA
}

func classifySyntheticLegacyExecution(execution syntheticExecution) (map[string]string, bool) {
	caseID := execution.Profile.CaseSet
	statuses := map[string]string{caseID: "not_verified"}
	if !syntheticExecutionCommonBound(execution) {
		return statuses, false
	}
	matching := make([]syntheticCaseEvent, 0, len(execution.Events))
	for _, event := range execution.Events {
		if event.CaseID == caseID && event.RunID == execution.RunID && event.Attempt == execution.Attempt && event.JobID == execution.JobID && event.ArtifactID == execution.ArtifactID {
			matching = append(matching, event)
		}
	}
	for _, event := range matching {
		if event.Outcome == "fail" {
			statuses[caseID] = "fail"
			return statuses, false
		}
	}
	if caseID != "MAN-MTLS" || execution.Profile.EvidenceKind != "synthetic_mtls_comparison" || (execution.Profile.ExecutionMode != "ci" && execution.Profile.ExecutionMode != "manual") {
		return statuses, false
	}
	if execution.BinarySHA256 == "" || execution.BinarySHA256 == "null" || !isLowerHex(execution.BinarySHA256, 64) || execution.BinarySHA256 != execution.ContextBinarySHA256 || execution.BinarySHA256 != execution.ArtifactBinarySHA256 || !execution.BinaryExecutedStep || !execution.SourceManifestMatch || !execution.WorkflowBound || !execution.HarnessReviewed || !execution.EnvironmentAuthorized || !execution.RequiredObservationsComplete {
		return statuses, false
	}
	if execution.APIConclusion != "success" || execution.JobConclusion != "success" || execution.ExitCode != 0 || !execution.PackageComplete || !reflect.DeepEqual(execution.ManifestCaseIDs, []string{caseID}) || len(execution.Events) != 1 || len(matching) != 1 || matching[0].Level != "top-level" || matching[0].Outcome != "pass" {
		return statuses, false
	}
	statuses[caseID] = "synthetic_tls_registry_only"
	return statuses, true
}

func newFakeRP(t *testing.T, clock *testClock, auth *fakeAuthenticator) (*httptest.Server, *http.Client, *scs.SessionManager, *rpState) {
	t.Helper()
	sessions := scs.New()
	var key [32]byte
	for i := range key {
		key[i] = byte(i + 1)
	}
	handler, state, err := buildRP(sessions, clock, key, "https://issuer.invalid", "client-1", "https://rp.invalid/callback", auth)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	jar, err := cookiejar.New(nil)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.Cleanup(func() {
		client.CloseIdleConnections()
		server.Close()
	})
	return server, client, sessions, state
}

func startFakeLogin(t *testing.T, server *httptest.Server, client *http.Client) *url.URL {
	t.Helper()
	response, err := client.Get(server.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusFound {
		t.Fatalf("login status = %d, want 302", response.StatusCode)
	}
	var responseCookieNames []string
	for _, cookie := range response.Cookies() {
		responseCookieNames = append(responseCookieNames, cookie.Name)
	}
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var jarCookieNames []string
	for _, cookie := range client.Jar.Cookies(serverURL) {
		jarCookieNames = append(jarCookieNames, cookie.Name)
	}
	if !containsString(responseCookieNames, sessionCookieName) || !containsString(jarCookieNames, sessionCookieName) {
		t.Fatalf("login did not persist session cookie: response=%v jar=%v", responseCookieNames, jarCookieNames)
	}
	location, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return location
}

func callbackRequest(t *testing.T, server *httptest.Server, client *http.Client, state, code string) *http.Response {
	t.Helper()
	query := url.Values{}
	if state != "" {
		query.Set("state", state)
	}
	if code != "" {
		query.Set("code", code)
	}
	response, err := client.Get(server.URL + "/callback?" + query.Encode())
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func getSessionCookie(t *testing.T, server *httptest.Server, client *http.Client) *http.Cookie {
	t.Helper()
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookieNames := make([]string, 0)
	for _, cookie := range client.Jar.Cookies(serverURL) {
		cookieNames = append(cookieNames, cookie.Name)
		if cookie.Name == sessionCookieName {
			return cookie
		}
	}
	t.Fatalf("session cookie %q not found; jar cookie names=%v", sessionCookieName, cookieNames)
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type testClock struct {
	current time.Time
}

func (c *testClock) Now() time.Time {
	if c.current.IsZero() {
		return time.Unix(1, 0).UTC()
	}
	return c.current
}

func writePrivateFile(t *testing.T, name string, data []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}
