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
		return application.OAuthTokens{}, errors.New("calendar code exchange failed")
	}
	scopeValue, ok := token.Extra("scope").(string)
	if !ok {
		return application.OAuthTokens{}, errors.New("calendar scope missing")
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
		return "", errors.New("calendar account verification failed")
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	response, err := o.client.Do(request)
	if err != nil {
		return "", errors.New("calendar account verification failed")
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			calendarID = ""
			retErr = errors.New("calendar account verification failed")
		}
	}()
	if response.StatusCode != http.StatusOK {
		return "", errors.New("calendar account verification failed")
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64*1024)).Decode(&result); err != nil || !validAccountID(result.ID) {
		return "", errors.New("calendar account verification failed")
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
			return application.OAuthTokens{}, application.ErrReauthorizationRequired
		}
		return application.OAuthTokens{}, errors.New("calendar token refresh failed")
	}
	return application.OAuthTokens{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, ExpiresAt: token.Expiry}, nil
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
