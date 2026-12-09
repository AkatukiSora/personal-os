package identity

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/gob"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gorilla/csrf"
	"golang.org/x/oauth2"
)

const (
	sessionCookieName = "__Host-personal_os_session"
	transactionKey    = "identity.login_transaction"
	principalKindKey  = "identity.principal_kind"
	principalKey      = "identity.principal_key"
	principalIssuer   = "identity.principal_issuer"
	principalSubject  = "identity.principal_subject"
	principalDeadline = "identity.principal_deadline"
	transactionTTL    = 300 * time.Second
)

var (
	errConfiguration = errors.New("identity configuration invalid")
	errInvalidLogin  = errors.New("identity login invalid")
	errProvider      = errors.New("identity provider unavailable")
	errInvalidToken  = errors.New("identity token invalid")
)

// RPConfig is the complete public configuration boundary for the synthetic RP.
type RPConfig struct {
	Issuer           string              `json:"Issuer"`
	ClientID         string              `json:"ClientID"`
	RedirectURL      string              `json:"RedirectURL"`
	ClientSecretFile string              `json:"ClientSecretFile"`
	CSRFKeyFile      string              `json:"CSRFKeyFile"`
	RootCAPEM        []byte              `json:"RootCAPEM"`
	Sessions         *scs.SessionManager `json:"-"`
}

type Clock interface {
	Now() time.Time
}

type loginIdentity struct {
	Issuer    string
	Subject   string
	Nonce     string
	Audiences []string
	ExpiresAt time.Time
	Email     string
}

type authenticator interface {
	AuthorizationURL(state, nonce, verifier string) string
	Exchange(context.Context, string, string, string) (loginIdentity, error)
}

type loginTransaction struct {
	State       string
	Nonce       string
	Verifier    string
	Provider    string
	RedirectURL string
	StartedAt   time.Time
	ExpiresAt   time.Time
}

func init() {
	gob.Register(loginTransaction{})
}

type rpState struct {
	mu         sync.Mutex
	principals map[string]struct{}
	approvals  map[string]bool
	mutations  int
}

func decodeRPConfig(data []byte) (RPConfig, error) {
	var cfg RPConfig
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return RPConfig{}, errConfiguration
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return RPConfig{}, errConfiguration
	}
	return cfg, nil
}

func NewRP(ctx context.Context, cfg RPConfig, clock Clock) (http.Handler, error) {
	if ctx == nil || clock == nil || cfg.Sessions == nil || cfg.ClientID == "" || !validHTTPSURL(cfg.Issuer) || !validHTTPSURL(cfg.RedirectURL) {
		return nil, errConfiguration
	}
	key, err := readCSRFKey(cfg.CSRFKeyFile)
	if err != nil {
		return nil, errConfiguration
	}
	secret, err := readClientSecret(cfg.ClientSecretFile)
	if err != nil {
		return nil, errConfiguration
	}
	pool := x509.NewCertPool()
	if len(cfg.RootCAPEM) == 0 || !pool.AppendCertsFromPEM(cfg.RootCAPEM) {
		return nil, errConfiguration
	}
	client, err := newOwnedHTTPClient(pool)
	if err != nil {
		return nil, errConfiguration
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), cfg.Issuer)
	if err != nil {
		return nil, errConfiguration
	}
	endpoint := provider.Endpoint()
	if !validHTTPSURL(endpoint.AuthURL) || !validHTTPSURL(endpoint.TokenURL) {
		return nil, errConfiguration
	}
	verifier := provider.Verifier(&oidc.Config{
		ClientID:             cfg.ClientID,
		SupportedSigningAlgs: []string{"RS256"},
	})
	auth := &oidcAuthenticator{
		config: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: string(secret),
			Endpoint:     endpoint,
			RedirectURL:  cfg.RedirectURL,
			Scopes:       []string{oidc.ScopeOpenID},
		},
		verifier: verifier,
		client:   client,
	}
	handler, _, err := buildRP(cfg.Sessions, clock, key, cfg.Issuer, cfg.ClientID, cfg.RedirectURL, auth)
	if err != nil {
		return nil, errConfiguration
	}
	return handler, nil
}

func validHTTPSURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}

func readCSRFKey(path string) ([32]byte, error) {
	var key [32]byte
	file, err := os.Open(path)
	if err != nil {
		return key, errConfiguration
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return key, errConfiguration
	}
	data, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil || len(data) != len(key) {
		return key, errConfiguration
	}
	copy(key[:], data)
	return key, nil
}

func readClientSecret(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errConfiguration
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errConfiguration
	}
	secret, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(secret) == 0 || len(secret) > 4096 {
		return nil, errConfiguration
	}
	return secret, nil
}

func newOwnedHTTPClient(roots *x509.CertPool) (*http.Client, error) {
	if roots == nil {
		return nil, errConfiguration
	}
	transport := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			RootCAs:    roots,
			MinVersion: tls.VersionTLS12,
		},
	}
	return &http.Client{
		Transport: httpsOnlyRoundTripper{base: transport},
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

type httpsOnlyRoundTripper struct {
	base http.RoundTripper
}

func (guard httpsOnlyRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL == nil || request.URL.Scheme != "https" || request.URL.User != nil || guard.base == nil {
		return nil, errConfiguration
	}
	return guard.base.RoundTrip(request)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type oidcAuthenticator struct {
	config   oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
}

func (a *oidcAuthenticator) AuthorizationURL(state, nonce, verifier string) string {
	return a.config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
}

func (a *oidcAuthenticator) Exchange(ctx context.Context, code, verifier, redirect string) (loginIdentity, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, a.client)
	token, err := a.config.Exchange(ctx, code,
		oauth2.VerifierOption(verifier),
		oauth2.SetAuthURLParam("redirect_uri", redirect),
	)
	if err != nil {
		return loginIdentity{}, errProvider
	}
	encoded, ok := token.Extra("id_token").(string)
	if !ok || encoded == "" {
		return loginIdentity{}, errInvalidToken
	}
	idToken, err := a.verifier.Verify(ctx, encoded)
	if err != nil {
		return loginIdentity{}, errInvalidToken
	}
	return loginIdentity{
		Issuer:    idToken.Issuer,
		Subject:   idToken.Subject,
		Nonce:     idToken.Nonce,
		Audiences: append([]string(nil), idToken.Audience...),
		ExpiresAt: idToken.Expiry,
	}, nil
}

func buildRP(sessions *scs.SessionManager, clock Clock, csrfKey [32]byte, provider, clientID, redirectURL string, auth authenticator) (http.Handler, *rpState, error) {
	if sessions == nil || clock == nil || auth == nil || provider == "" || clientID == "" || !validHTTPSURL(redirectURL) {
		return nil, nil, errConfiguration
	}
	sessions.Cookie.Name = sessionCookieName
	sessions.Cookie.Domain = ""
	sessions.Cookie.HttpOnly = true
	sessions.Cookie.Path = "/"
	sessions.Cookie.SameSite = http.SameSiteLaxMode
	sessions.Cookie.Secure = true
	sessions.Cookie.Partitioned = false
	state := &rpState{principals: make(map[string]struct{}), approvals: make(map[string]bool)}
	mux := http.NewServeMux()
	withUnexpiredHumanSession := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if sessions.GetString(r.Context(), principalKindKey) == "Human" {
				deadline := time.Unix(0, sessions.GetInt64(r.Context(), principalDeadline))
				if !clock.Now().Before(deadline) {
					if err := sessions.Destroy(r.Context()); err != nil {
						http.Error(w, "unauthorized", http.StatusUnauthorized)
						return
					}
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}

	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		stateValue, err := randomValue()
		if err != nil {
			http.Error(w, "login unavailable", http.StatusServiceUnavailable)
			return
		}
		nonce, err := randomValue()
		if err != nil {
			http.Error(w, "login unavailable", http.StatusServiceUnavailable)
			return
		}
		verifier := oauth2.GenerateVerifier()
		now := clock.Now()
		transaction := loginTransaction{
			State: stateValue, Nonce: nonce, Verifier: verifier,
			Provider: provider, RedirectURL: redirectURL, StartedAt: now, ExpiresAt: now.Add(transactionTTL),
		}
		sessions.Put(r.Context(), transactionKey, transaction)
		http.Redirect(w, r, auth.AuthorizationURL(stateValue, nonce, verifier), http.StatusFound)
	})

	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		value, ok := sessions.Get(r.Context(), transactionKey).(loginTransaction)
		if !ok || r.URL.Query().Get("state") == "" || subtleConstantCompare(value.State, r.URL.Query().Get("state")) != 1 {
			http.Error(w, "login rejected", http.StatusBadRequest)
			return
		}
		sessions.Pop(r.Context(), transactionKey)
		if clock.Now().Before(value.StartedAt) || !clock.Now().Before(value.ExpiresAt) || value.Provider != provider {
			http.Error(w, "login rejected", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
			http.Error(w, "login rejected", http.StatusBadRequest)
			return
		}
		identity, err := auth.Exchange(r.Context(), r.URL.Query().Get("code"), value.Verifier, value.RedirectURL)
		if err != nil {
			if errors.Is(err, errInvalidToken) {
				http.Error(w, "login rejected", http.StatusBadRequest)
			} else {
				http.Error(w, "login unavailable", http.StatusBadGateway)
			}
			return
		}
		if identity.Issuer != provider || identity.Subject == "" || identity.Nonce == "" || subtleConstantCompare(value.Nonce, identity.Nonce) != 1 || len(identity.Audiences) != 1 || identity.Audiences[0] != clientID {
			http.Error(w, "login rejected", http.StatusBadRequest)
			return
		}
		deadline := value.StartedAt.Add(transactionTTL)
		if identity.ExpiresAt.Before(deadline) {
			deadline = identity.ExpiresAt
		}
		if !clock.Now().Before(deadline) {
			http.Error(w, "login rejected", http.StatusBadRequest)
			return
		}
		if err := sessions.RenewToken(r.Context()); err != nil {
			http.Error(w, "login unavailable", http.StatusInternalServerError)
			return
		}
		key := identity.Issuer + "\x00" + identity.Subject
		state.mu.Lock()
		state.principals[key] = struct{}{}
		state.mu.Unlock()
		sessions.Put(r.Context(), principalKindKey, "Human")
		sessions.Put(r.Context(), principalKey, key)
		sessions.Put(r.Context(), principalIssuer, identity.Issuer)
		sessions.Put(r.Context(), principalSubject, identity.Subject)
		sessions.Put(r.Context(), principalDeadline, deadline.UnixNano())
		http.Redirect(w, r, "/protected", http.StatusSeeOther)
	})

	mux.Handle("GET /protected", withUnexpiredHumanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sessions.GetString(r.Context(), principalKindKey) != "Human" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "protected")
	})))
	mux.HandleFunc("GET /csrf", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, csrf.Token(r))
	})
	mux.Handle("POST /mutation", withUnexpiredHumanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sessions.GetString(r.Context(), principalKindKey) != "Human" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		state.mu.Lock()
		state.mutations++
		state.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		if sessions.GetString(r.Context(), principalKindKey) != "Human" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := sessions.Destroy(r.Context()); err != nil {
			http.Error(w, "logout failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.Handle("POST /approval", withUnexpiredHumanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := sessions.GetString(r.Context(), principalKindKey)
		key := sessions.GetString(r.Context(), principalKey)
		if kind != "Human" || key == "" {
			if kind == "Agent" || kind == "Workload" {
				http.Error(w, "forbidden", http.StatusForbidden)
			} else {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
			return
		}
		state.mu.Lock()
		state.approvals[key] = true
		state.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})))

	csrfHandler := csrf.Protect(csrfKey[:],
		csrf.Secure(true), csrf.HttpOnly(true), csrf.Path("/"),
		csrf.SameSite(csrf.SameSiteLaxMode),
		csrf.ErrorHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "request rejected", http.StatusForbidden)
		})),
	)(mux)
	return sessions.LoadAndSave(csrfHandler), state, nil
}

func randomValue() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}

func subtleConstantCompare(a, b string) int {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b))
}
