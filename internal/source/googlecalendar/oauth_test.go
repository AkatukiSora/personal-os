package googlecalendar

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/AkatukiSora/personal-os/internal/source/application"
	"golang.org/x/oauth2"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// Contract: the Google OAuth transport rejects an HTTPS request to an unapproved host before sending it.
// Why: OAuth tokens and authorization codes must reach only fixed Google endpoints.
// Risk: A configurable or redirected endpoint could disclose credentials to an attacker-controlled host.
func TestHTTPSOnlyTransportRejectsUntrustedEndpoint(t *testing.T) {
	calls := 0
	transport := httpsOnlyTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, nil
	})}
	request, err := http.NewRequest(http.MethodGet, "https://unexpected.example.test/token", nil)
	if err != nil {
		t.Fatal("create synthetic request")
	}
	if _, err := transport.RoundTrip(request); err == nil || calls != 0 {
		t.Fatal("Google OAuth transport sent a request to an untrusted endpoint")
	}
}

// Contract: the consent URL, PKCE verifier, code exchange, and primary-calendar lookup use the fixed read-only Google flow.
// Why: OAuth behavior must match the approved scope and must not become an alternate login provider.
// Risk: A broader scope or endpoint change could expose unrelated account data or redirect credentials.
func TestOAuthUsesSeparateReadOnlyPKCEFlowAndFixedEndpoints(t *testing.T) {
	verifier := oauth2.GenerateVerifier()
	var tokenForm url.Values
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.String() {
		case tokenEndpoint:
			if request.Method != http.MethodPost {
				t.Fatal("OAuth exchange did not use POST")
			}
			if _, _, ok := request.BasicAuth(); ok {
				t.Fatal("OAuth client credentials used HTTP Basic authentication")
			}
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatal("read synthetic token request")
			}
			tokenForm, err = url.ParseQuery(string(body))
			if err != nil {
				t.Fatal("parse synthetic token request")
			}
			return &http.Response{
				StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: -1,
				Body: io.NopCloser(strings.NewReader(`{"access_token":"synthetic-access-token","token_type":"Bearer","refresh_token":"synthetic-refresh-token","scope":"` + application.GoogleCalendarScope + `","expires_in":3600}`)),
			}, nil
		case calendarEndpoint:
			if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer synthetic-access-token" {
				t.Fatal("primary calendar request did not use the synthetic bearer token")
			}
			return &http.Response{
				StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: -1,
				Body: io.NopCloser(strings.NewReader(`{"id":"synthetic-primary-calendar","timeZone":"Etc/UTC"}`)),
			}, nil
		default:
			t.Fatal("OAuth request used an unexpected endpoint")
			return nil, nil
		}
	})}
	oauth, err := NewOAuth("synthetic-client-id", "synthetic-client-secret", redirectURL, client)
	if err != nil {
		t.Fatal("create OAuth client")
	}

	authorization, err := url.Parse(oauth.AuthorizationURL("synthetic-state", verifier))
	if err != nil {
		t.Fatal("parse authorization URL")
	}
	query := authorization.Query()
	if authorization.Scheme != "https" || authorization.Host != "accounts.google.com" ||
		query.Get("state") != "synthetic-state" || query.Get("scope") != application.GoogleCalendarScope ||
		query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" ||
		query.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(verifier) || query.Get("access_type") != "offline" ||
		query.Get("prompt") != "consent select_account" || query.Get("include_granted_scopes") != "false" {
		t.Fatal("authorization URL did not preserve the isolated read-only PKCE flow")
	}
	if _, err := oauth.Exchange(context.Background(), "synthetic-code", verifier); err != nil {
		t.Fatal("exchange synthetic authorization code")
	}
	if tokenForm.Get("client_id") != "synthetic-client-id" || tokenForm.Get("client_secret") != "synthetic-client-secret" ||
		tokenForm.Get("grant_type") != "authorization_code" || tokenForm.Get("code_verifier") != verifier {
		t.Fatal("token request did not use the configured client and PKCE verifier")
	}
	if len(tokenForm["scope"]) != 0 {
		t.Fatal("token exchange attempted to add an OAuth scope")
	}
	if account, err := oauth.PrimaryCalendar(context.Background(), "synthetic-access-token"); err != nil || account != "synthetic-primary-calendar" {
		t.Fatal("primary calendar metadata was not read from the fixed endpoint")
	}
}
