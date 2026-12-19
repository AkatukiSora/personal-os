package googlecalendar

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/AkatukiSora/personal-os/internal/source/application"
	"golang.org/x/oauth2"
)

const (
	authorizeEndpoint = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenEndpoint     = "https://oauth2.googleapis.com/token"
	calendarEndpoint  = "https://www.googleapis.com/calendar/v3/calendars/primary?fields=id,timeZone"
	redirectURL       = "https://personal-os.sora-lab.dev/settings/sources/google/callback"
)

type OAuth struct {
	config oauth2.Config
	client *http.Client
}

func NewOAuth(clientID, clientSecret, callbackURL string, client *http.Client) (*OAuth, error) {
	callback, err := url.Parse(callbackURL)
	if err != nil || callback.Scheme != "https" || callback.Host != "personal-os.sora-lab.dev" ||
		callback.Path != "/settings/sources/google/callback" || callback.RawQuery != "" || callback.Fragment != "" ||
		callback.User != nil || callbackURL != redirectURL || clientID == "" || clientSecret == "" {
		return nil, errors.New("calendar OAuth configuration invalid")
	}
	if client == nil {
		client = newHTTPClient()
	}
	return &OAuth{
		config: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint: oauth2.Endpoint{
				AuthURL:   authorizeEndpoint,
				TokenURL:  tokenEndpoint,
				AuthStyle: oauth2.AuthStyleInParams,
			},
			RedirectURL: callbackURL,
			Scopes:      []string{application.GoogleCalendarScope},
		},
		client: client,
	}, nil
}

func (o *OAuth) AuthorizationURL(state, verifier string) string {
	return o.config.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent select_account"),
		oauth2.SetAuthURLParam("include_granted_scopes", "false"),
	)
}

func (o *OAuth) Exchange(ctx context.Context, code, verifier string) (application.OAuthTokens, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, o.client)
	token, err := o.config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return application.OAuthTokens{}, upstreamFailure(err, diagnostics.ReasonExchangeFailed)
	}
	scopeValue, ok := token.Extra("scope").(string)
	if !ok {
		return application.OAuthTokens{}, application.UpstreamFailure(diagnostics.ReasonScopeMissing, diagnostics.OAuthErrorNone, 0)
	}
	return application.OAuthTokens{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		ExpiresAt:    token.Expiry,
		Scopes:       strings.Fields(scopeValue),
	}, nil
}

func (o *OAuth) PrimaryCalendar(ctx context.Context, accessToken string) (calendarID string, retErr error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, calendarEndpoint, nil)
	if err != nil {
		return "", application.UpstreamFailure(diagnostics.ReasonCalendarVerificationFailed, diagnostics.OAuthErrorNone, 0)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	response, err := o.client.Do(request)
	if err != nil {
		return "", upstreamFailure(err, diagnostics.ReasonCalendarVerificationFailed)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			calendarID = ""
			retErr = application.UpstreamFailure(diagnostics.ReasonCalendarVerificationFailed, diagnostics.OAuthErrorNone, response.StatusCode)
		}
	}()
	if response.StatusCode != http.StatusOK {
		return "", application.UpstreamFailure(diagnostics.ReasonCalendarVerificationFailed, diagnostics.OAuthErrorNone, response.StatusCode)
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64*1024)).Decode(&result); err != nil || !validAccountID(result.ID) {
		return "", application.UpstreamFailure(diagnostics.ReasonInvalidResponse, diagnostics.OAuthErrorNone, response.StatusCode)
	}
	return result.ID, nil
}

func (o *OAuth) Refresh(ctx context.Context, refreshToken string) (application.OAuthTokens, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, o.client)
	tokenSource := o.config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken})
	token, err := tokenSource.Token()
	if err != nil {
		var retrieveError *oauth2.RetrieveError
		if errors.As(err, &retrieveError) && retrieveError.ErrorCode == "invalid_grant" {
			status := 0
			if retrieveError.Response != nil {
				status = retrieveError.Response.StatusCode
			}
			return application.OAuthTokens{}, application.RefreshRejected(status)
		}
		return application.OAuthTokens{}, upstreamFailure(err, diagnostics.ReasonRefreshFailed)
	}
	return application.OAuthTokens{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, ExpiresAt: token.Expiry}, nil
}

// upstreamFailure classifies a failed OAuth or HTTP call by the type of the
// error alone. It never reads the error text, which can hold URLs, or the
// response body; a token endpoint's description and body are discarded.
func upstreamFailure(err error, fallback diagnostics.Reason) error {
	var retrieveError *oauth2.RetrieveError
	var transportError *url.Error
	switch {
	case errors.As(err, &retrieveError):
		status := 0
		if retrieveError.Response != nil {
			status = retrieveError.Response.StatusCode
		}
		return application.UpstreamFailure(fallback, diagnostics.OAuthErrorFor(retrieveError.ErrorCode), status)
	case errors.As(err, &transportError):
		if transportError.Timeout() {
			return application.UpstreamFailure(diagnostics.ReasonTimeout, diagnostics.OAuthErrorNone, 0)
		}
		return application.UpstreamFailure(diagnostics.ReasonUpstreamUnavailable, diagnostics.OAuthErrorNone, 0)
	}
	return application.UpstreamFailure(fallback, diagnostics.OAuthErrorNone, 0)
}

func validAccountID(value string) bool {
	if value == "" || len(value) > 2048 || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{
		Transport: httpsOnlyTransport{base: transport},
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type httpsOnlyTransport struct {
	base http.RoundTripper
}

func (t httpsOnlyTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL == nil || request.URL.Scheme != "https" || t.base == nil {
		return nil, errors.New("oauth requires HTTPS")
	}
	switch request.URL.Host {
	case "accounts.google.com", "oauth2.googleapis.com", "www.googleapis.com":
		return t.base.RoundTrip(request)
	default:
		return nil, errors.New("oauth endpoint is not allowed")
	}
}
