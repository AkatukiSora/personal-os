package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
)

// Contract: a Google connection that does not complete says which phase and reason ended it, while the response and the secrets stay as before.
// Why: "Could not connect to Google Calendar" hid whether the code exchange, the granted scope, the refresh token, or the Calendar lookup failed.
// Risk: Without the phase the owner searches the wrong Google Cloud setting; logging the callback, a token, or provider text would leak a credential.
func TestGoogleCallbackOutcomesAreReportedByPhaseAndReasonWithoutSecrets(t *testing.T) {
	calendarRefused := sourceapplication.UpstreamFailure(diagnostics.ReasonCalendarVerificationFailed, diagnostics.OAuthErrorNone, 403)
	exchangeRejected := sourceapplication.UpstreamFailure(diagnostics.ReasonExchangeFailed, diagnostics.OAuthErrorInvalidGrant, 400)
	cases := []struct {
		name    string
		set     func(*sourceWebOAuth)
		query   func(state string) url.Values
		advance time.Duration
		status  int
		level   string
		want    map[string]any
	}{
		{name: "connected", status: 303, level: "INFO",
			want: map[string]any{"phase": "complete", "outcome": "success", "reason": "success"}},
		{name: "code exchange rejected by Google", set: func(o *sourceWebOAuth) { o.exchangeErr = exchangeRejected }, status: 303, level: "WARN",
			want: map[string]any{"phase": "exchange", "outcome": "failed", "reason": "exchange_failed", "oauth_error": "invalid_grant", "upstream_status": float64(400)}},
		{name: "code exchange failed with provider text", set: func(o *sourceWebOAuth) { o.exchangeErr = errors.New("marker-provider-text") }, status: 303, level: "WARN",
			want: map[string]any{"phase": "exchange", "outcome": "failed", "reason": "exchange_failed"}},
		{name: "no scope returned", set: func(o *sourceWebOAuth) { o.tokens.Scopes = nil }, status: 303, level: "WARN",
			want: map[string]any{"phase": "exchange", "outcome": "failed", "reason": "scope_missing"}},
		{name: "broader scope granted", set: func(o *sourceWebOAuth) { o.tokens.Scopes = []string{"https://www.googleapis.com/auth/calendar"} }, status: 303, level: "WARN",
			want: map[string]any{"phase": "exchange", "outcome": "failed", "reason": "scope_mismatch"}},
		{name: "no refresh token", set: func(o *sourceWebOAuth) { o.tokens.RefreshToken = "" }, status: 303, level: "WARN",
			want: map[string]any{"phase": "exchange", "outcome": "failed", "reason": "refresh_token_missing"}},
		{name: "Calendar API refused the lookup", set: func(o *sourceWebOAuth) { o.calendarErr = calendarRefused }, status: 303, level: "WARN",
			want: map[string]any{"phase": "calendar_verification", "outcome": "failed", "reason": "calendar_verification_failed", "upstream_status": float64(403)}},
		{name: "user denied access", status: 303, level: "WARN",
			query: func(state string) url.Values {
				return url.Values{"state": {state}, "error": {"access_denied"}, "error_description": {"marker-provider-description"}}
			},
			want: map[string]any{"phase": "authorization", "outcome": "failed", "reason": "provider_rejected", "oauth_error": "access_denied"}},
		{name: "provider sent an unknown error code", status: 303, level: "WARN",
			query: func(state string) url.Values { return url.Values{"state": {state}, "error": {"marker-provider-error"}} },
			want:  map[string]any{"phase": "authorization", "outcome": "failed", "reason": "provider_rejected", "oauth_error": "other"}},
		{name: "no code", status: 401, level: "WARN",
			query: func(state string) url.Values { return url.Values{"state": {state}} },
			want:  map[string]any{"phase": "authorization", "outcome": "failed", "reason": "code_missing"}},
		{name: "state given twice", status: 400, level: "WARN",
			query: func(state string) url.Values {
				return url.Values{"state": {state, state}, "code": {"marker-auth-code"}}
			},
			want: map[string]any{"phase": "pending", "outcome": "failed", "reason": "invalid_parameters"}},
		{name: "wrong state", status: 400, level: "WARN",
			query: func(state string) url.Values {
				return url.Values{"state": {state + "-wrong"}, "code": {"marker-auth-code"}}
			},
			want: map[string]any{"phase": "pending", "outcome": "failed", "reason": "state_mismatch"}},
		{name: "waited past the pending lifetime", advance: googlePendingLifetime, status: 400, level: "WARN",
			want: map[string]any{"phase": "pending", "outcome": "failed", "reason": "expired"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSourceWebHarness(t)
			closeBody(t, h.login(t).Body)
			_, authorization := h.addSource(t)
			if started := h.logs.events(t, "google.authorization_started"); len(started) != 1 || started[0]["operation"] != "connect" {
				t.Fatalf("starting a new connection was reported as %v", started)
			}
			state := authorization.Get("state")
			csrfToken := h.sourceCSRF(t)
			h.oauth.mu.Lock()
			h.oauth.tokens = &sourceapplication.OAuthTokens{
				AccessToken: "marker-access-token", RefreshToken: "marker-refresh-token",
				Scopes: []string{sourceapplication.GoogleCalendarScope},
			}
			h.oauth.accountKey = "marker-user@example.test"
			if tc.set != nil {
				tc.set(h.oauth)
			}
			h.oauth.mu.Unlock()

			query := url.Values{"state": {state}, "code": {"marker-auth-code"}}
			if tc.query != nil {
				query = tc.query(state)
			}
			h.clock.Advance(tc.advance)
			response, err := h.client.Get(callbackURL(h.app.URL, query))
			if err != nil {
				t.Fatal(err)
			}
			closeBody(t, response.Body)
			if response.StatusCode != tc.status || (tc.status == http.StatusSeeOther && response.Header.Get("Location") != "/settings/sources") {
				t.Fatalf("callback answered %d to %q, want %d to /settings/sources", response.StatusCode, response.Header.Get("Location"), tc.status)
			}

			completed := h.logs.events(t, "google.callback_completed")
			if len(completed) != 1 || completed[0]["level"] != tc.level {
				t.Fatalf("callback was reported as %v, want one %s line", completed, tc.level)
			}
			for _, key := range []string{"phase", "outcome", "reason", "oauth_error", "upstream_status"} {
				if completed[0][key] != tc.want[key] {
					t.Errorf("%s = %v, want %v", key, completed[0][key], tc.want[key])
				}
			}

			_, _, verifier := h.oauth.exchanges()
			secrets := map[string]string{
				"authorization code": "marker-auth-code", "state": state, "CSRF token": csrfToken,
				"access token": "marker-access-token", "refresh token": "marker-refresh-token", "account email": "marker-user@example.test",
				"provider description": "marker-provider-description", "provider text": "marker-provider-text", "provider error": "marker-provider-error",
				"OIDC client secret": "synthetic-client-secret", "owner subject": "owner-subject", "source label": "Synthetic calendar",
			}
			if verifier != "" {
				secrets["PKCE verifier"] = verifier
			}
			for _, cookie := range h.client.Jar.Cookies(&url.URL{Scheme: "https", Host: strings.TrimPrefix(h.app.URL, "https://"), Path: "/"}) {
				secrets["cookie "+cookie.Name] = cookie.Value
			}
			h.logs.requireNoSecrets(t, secrets)
		})
	}
}
