package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// oidcFailure is why a login was rejected. Its text is fixed: nothing from the
// provider or the token is kept, so it is safe to pass up and to log by reason.
type oidcFailure struct{ reason diagnostics.Reason }

func (oidcFailure) Error() string { return "OIDC authentication failed" }

type oidcRP struct {
	issuer   string
	ownerSub string
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
}

func newOIDCRP(ctx context.Context, cfg config.Runtime, client *http.Client) (*oidcRP, error) {
	redirect, redirectErr := url.Parse(cfg.RedirectURL)
	if !validHTTPSURL(cfg.Issuer) || !validHTTPSURL(cfg.RedirectURL) || redirectErr != nil || redirect.Path != "/auth/callback" || redirect.RawQuery != "" ||
		cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.OwnerSubject == "" {
		return nil, errors.New("OIDC configuration invalid")
	}
	if client == nil {
		client = newOIDCHTTPClient()
	}
	ctx = oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, errors.New("OIDC provider unavailable")
	}
	endpoint := provider.Endpoint()
	if !validHTTPSURL(endpoint.AuthURL) || !validHTTPSURL(endpoint.TokenURL) {
		return nil, errors.New("OIDC endpoint invalid")
	}
	return &oidcRP{
		issuer: cfg.Issuer, ownerSub: cfg.OwnerSubject, client: client,
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
			Endpoint: endpoint, RedirectURL: cfg.RedirectURL,
			Scopes: []string{oidc.ScopeOpenID},
		},
		verifier: provider.VerifierContext(ctx, &oidc.Config{ClientID: cfg.ClientID}),
	}, nil
}

func (o *oidcRP) authorizationURL(state, nonce, verifier string) string {
	return o.oauth.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oidc.Nonce(nonce),
	)
}

func (o *oidcRP) authenticate(ctx context.Context, code, verifier, nonce string) error {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, o.client)
	token, err := o.oauth.Exchange(ctx, code,
		oauth2.VerifierOption(verifier),
		oauth2.SetAuthURLParam("redirect_uri", o.oauth.RedirectURL),
	)
	if err != nil {
		return oidcFailure{diagnostics.ReasonExchangeFailed}
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return oidcFailure{diagnostics.ReasonIDTokenMissing}
	}
	// A Verify error is reported as one reason: its text is not parsed to guess
	// whether the signature, expiry, issuer, or audience failed.
	idToken, err := o.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return oidcFailure{diagnostics.ReasonTokenVerificationFailed}
	}
	switch {
	case idToken.Issuer != o.issuer:
		return oidcFailure{diagnostics.ReasonIssuerMismatch}
	case idToken.Subject != o.ownerSub:
		return oidcFailure{diagnostics.ReasonOwnerMismatch}
	case !constantEqual(idToken.Nonce, nonce):
		return oidcFailure{diagnostics.ReasonNonceMismatch}
	case len(idToken.Audience) != 1 || idToken.Audience[0] != o.oauth.ClientID:
		return oidcFailure{diagnostics.ReasonAudienceMismatch}
	}
	return nil
}

func randomValue() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}

func constantEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func validHTTPSURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}

type httpsOnlyRoundTripper struct {
	base http.RoundTripper
}

func (t httpsOnlyRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL == nil || request.URL.Scheme != "https" || t.base == nil {
		return nil, errors.New("OIDC requires HTTPS")
	}
	return t.base.RoundTrip(request)
}

func newOIDCHTTPClient() *http.Client {
	return &http.Client{
		Transport: httpsOnlyRoundTripper{base: http.DefaultTransport},
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
