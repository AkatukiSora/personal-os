package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	captureapplication "github.com/AkatukiSora/personal-os/internal/capture/application"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

// fakeSources stands in for the source repository, which one process hands to the
// connection, fetch and Calendar screen services. Only the calls the fetch loop
// makes with no sources configured are answered; any other call panics on the nil
// embedded interface, which would mean newApp used the repository at construction.
type fakeSources struct {
	sourceapplication.ConnectionRepository
	sourceapplication.FetchRepository
	sourceapplication.CalendarScreensRepository
	cleaned chan struct{}
}

func (f *fakeSources) ListSources(context.Context, *sourcedomain.ID, int) ([]sourcedomain.Source, bool, error) {
	return nil, false, nil
}

func (f *fakeSources) GetPreferences(context.Context) (calendardomain.Preferences, error) {
	return calendardomain.Preferences{DisplayTimezone: "UTC", Revision: 1, UpdatedAt: time.Now().UTC()}, nil
}

func (f *fakeSources) ListCalendars(context.Context, uuid.UUID, *string, int, bool) ([]calendardomain.Calendar, bool, error) {
	return nil, false, nil
}

func (f *fakeSources) CleanupExpiredOccurrences(context.Context, time.Time) (int64, error) {
	select {
	case f.cleaned <- struct{}{}:
	default:
	}
	return 0, nil
}

type fakeCaptures struct{ captureapplication.Repository }

type fakePlanning struct {
	planningapplication.Repository
	planningapplication.SnapshotRepository
}

// Contract: docs/security.md / production-wiring; Issue #53 / planning-production-factory.
// Why: serve builds every service through newApp, so this runs that same factory with Google Calendar off and no Google credential (an older configuration) and on, and checks that it builds in both (the web constructor refuses planning services that are only half supplied), that the planning routes are registered, that only the "on" case has a fetch loop, and that the loop starts and stops.
// Risk: A wiring miss would leave the planning routes unregistered or fail start-up when Google is off, or leave the fetch loop un-started or un-stoppable when it is on, and no handler-level test would notice.
func TestNewAppWiresPlanningAndTheFetchLoopForGoogleOffAndOn(t *testing.T) {
	var provider *httptest.Server
	provider = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": provider.URL, "authorization_endpoint": provider.URL + "/authorize",
			"token_endpoint": provider.URL + "/token", "jwks_uri": provider.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	}))
	defer provider.Close()
	keyring, err := sourcedomain.NewKeyring("synthetic-key", map[string][32]byte{"synthetic-key": {1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		google bool
	}{{"Google Calendar off with no Google credential", false}, {"Google Calendar on", true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Runtime{
				Issuer: provider.URL, ClientID: "personal-os-web", ClientSecret: "synthetic-client-secret",
				RedirectURL: "https://personal-os.example.test/auth/callback", OwnerSubject: "owner-subject",
			}
			for i := range cfg.CSRFKey {
				cfg.CSRFKey[i] = byte(i + 1)
			}
			if tc.google {
				cfg.GoogleCalendarEnabled, cfg.GoogleOAuthClientID, cfg.GoogleOAuthClientSecret = true, "synthetic-google-client", "synthetic-google-secret"
				cfg.GoogleRedirectURL, cfg.GoogleTokenKeyring = config.GoogleCalendarRedirectURL, keyring
			}
			sources := &fakeSources{cleaned: make(chan struct{}, 1)}
			logger := diagnostics.New(&bytes.Buffer{}, diagnostics.LevelDebug)
			built, ok := newApp(context.Background(), logger, cfg, fakeCaptures{}, sources, fakePlanning{}, provider.Client())
			if !ok {
				t.Fatal("newApp refused a valid configuration")
			}
			if (built.fetcher != nil) != tc.google {
				t.Fatalf("fetch loop present = %t, want %t", built.fetcher != nil, tc.google)
			}
			for _, path := range []string{"/calendar", "/settings/planning", "/calendar/override?source=" + uuid.NewString() + "&calendar=c&occurrence=o"} {
				recorder := httptest.NewRecorder()
				built.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
				if recorder.Code != http.StatusUnauthorized {
					t.Fatalf("anonymous GET %s status = %d, want 401 from a registered owner-only route", path, recorder.Code)
				}
			}

			stop := built.startFetching(context.Background(), logger)
			if tc.google {
				select {
				case <-sources.cleaned:
				case <-time.After(10 * time.Second):
					t.Fatal("the fetch loop did not start")
				}
			}
			stopped := make(chan struct{})
			go func() { stop(); close(stopped) }()
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				t.Fatal("the fetch loop did not stop")
			}
		})
	}
}
