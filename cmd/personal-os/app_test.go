package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	captureapplication "github.com/AkatukiSora/personal-os/internal/capture/application"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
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

type fakeNotifications struct {
	notificationapplication.Repository
	recoverCalls int
	expireCalls  int
	planCalls    int
	restoreCalls int
}

func (f *fakeNotifications) RecoverSending(context.Context, time.Time) error {
	f.recoverCalls++
	return nil
}

func (f *fakeNotifications) ExpireDue(context.Context, time.Time) error {
	f.expireCalls++
	return nil
}

func (f *fakeNotifications) ApplyNextPlanPage(context.Context, time.Time, int, func([]notificationapplication.PlanCandidate, time.Time) ([]notificationapplication.OccurrencePlan, error)) (notificationapplication.ScanProgress, error) {
	f.planCalls++
	return notificationapplication.ScanProgress{}, nil
}

func (f *fakeNotifications) ReconcileRestore(context.Context, time.Time) error {
	f.restoreCalls++
	return nil
}

// Contract: docs/security.md / production-wiring; the notification worker stays disabled from external delivery.
// Why: serve builds through newApp, so this checks owner-only route registration, Google on/off construction, scan-loop startup/shutdown, and restore-mode loop suppression through the production factory.
// Risk: a route-only test cannot catch a missing factory dependency, a restore loop, or a stop path that returns before its work is quiescent.
func TestNewAppWiresPlanningAndNotificationLoopsForGoogleAndRestoreModes(t *testing.T) {
	provider, _ := tlsDiscoveryProvider(t)
	keyring, err := sourcedomain.NewKeyring("synthetic-key", map[string][32]byte{"synthetic-key": {1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		google      bool
		restoreMode bool
	}{{"Google Calendar off with no Google credential", false, false}, {"Google Calendar on", true, false}, {"restore mode suppresses both loops", true, true}} {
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
			cfg.RestoreMode = tc.restoreMode
			sources := &fakeSources{cleaned: make(chan struct{}, 1)}
			notifications := &fakeNotifications{}
			logger := diagnostics.New(&bytes.Buffer{}, diagnostics.LevelDebug)
			built, ok := newApp(context.Background(), logger, cfg, fakeCaptures{}, sources, fakePlanning{}, notifications, provider.Client())
			if !ok {
				t.Fatal("newApp refused a valid configuration")
			}
			if (built.fetcher != nil) != tc.google {
				t.Fatalf("fetch loop present = %t, want %t", built.fetcher != nil, tc.google)
			}
			for _, path := range []string{"/calendar", "/settings/planning", "/calendar/override?source=" + uuid.NewString() + "&calendar=c&occurrence=o", "/notifications"} {
				recorder := httptest.NewRecorder()
				built.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
				if recorder.Code != http.StatusUnauthorized {
					t.Fatalf("anonymous GET %s status = %d, want 401 from a registered owner-only route", path, recorder.Code)
				}
			}

			stopNotifications, err := built.startNotifications(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			stop := built.startFetching(context.Background(), logger)
			if tc.google && !tc.restoreMode {
				select {
				case <-sources.cleaned:
				case <-time.After(10 * time.Second):
					t.Fatal("the fetch loop did not start")
				}
			}
			stop()
			stopNotifications()
			stopped := make(chan struct{})
			close(stopped)
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				t.Fatal("the fetch loop did not stop")
			}
			if tc.restoreMode {
				if notifications.restoreCalls != 1 || notifications.recoverCalls != 0 || notifications.expireCalls != 0 || notifications.planCalls != 0 || len(sources.cleaned) != 0 {
					t.Fatal("restore mode started a scan or Google fetch loop")
				}
			} else if notifications.restoreCalls != 0 || notifications.recoverCalls != 1 || notifications.expireCalls != 1 || notifications.planCalls != 1 {
				t.Fatal("notification cycle did not run exactly once with sender disabled")
			}
		})
	}
}
