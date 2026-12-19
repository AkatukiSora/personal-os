package main

import (
	"context"
	"errors"
	"net/http"

	captureapplication "github.com/AkatukiSora/personal-os/internal/capture/application"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	"github.com/AkatukiSora/personal-os/internal/source/googlecalendar"
	"github.com/AkatukiSora/personal-os/internal/web"
)

// sourceStore is the one source repository, seen through every service built on it.
type sourceStore interface {
	sourceapplication.ConnectionRepository
	sourceapplication.FetchRepository
	sourceapplication.CalendarScreensRepository
}

// planningStore is the one planning repository, seen as the settings store and as the Calendar snapshot reader.
type planningStore interface {
	planningapplication.Repository
	planningapplication.SnapshotRepository
}

// app is what serve runs: the web handler and, only when Google Calendar is
// enabled, the loop that fetches events for it.
type app struct {
	handler http.Handler
	fetcher *sourceapplication.Fetcher
}

// newApp builds the services from the opened repositories. It reads no Google
// credential unless cfg enables Google Calendar. On failure it has already
// logged the reason and the caller only stops.
func newApp(ctx context.Context, logger *diagnostics.Logger, cfg config.Runtime, captures captureapplication.Repository, sources sourceStore, planningRepository planningStore, oidcClient *http.Client) (app, bool) {
	calendarScreens, err := sourceapplication.NewCalendarScreens(sources)
	if err != nil {
		logger.StartupFailed(diagnostics.OperationCalendarScreens, diagnostics.ReasonInitializationFailed)
		return app{}, false
	}
	var built app
	var connections *sourceapplication.Connections
	if cfg.GoogleCalendarEnabled {
		oauth, err := googlecalendar.NewOAuth(cfg.GoogleOAuthClientID, cfg.GoogleOAuthClientSecret, cfg.GoogleRedirectURL, nil)
		if err != nil {
			logger.StartupFailed(diagnostics.OperationGoogleOAuth, diagnostics.ReasonInitializationFailed)
			return app{}, false
		}
		connections, err = sourceapplication.NewConnections(sources, oauth, cfg.GoogleTokenKeyring)
		if err != nil {
			logger.StartupFailed(diagnostics.OperationGoogleConnections, diagnostics.ReasonInitializationFailed)
			return app{}, false
		}
		connections.Observe(logger)
		built.fetcher, err = sourceapplication.NewFetcher(sources, connections, googlecalendar.NewCalendarClient(nil), logger)
		if err != nil {
			logger.StartupFailed(diagnostics.OperationGoogleFetcher, diagnostics.ReasonInitializationFailed)
			return app{}, false
		}
	}
	built.handler, err = web.NewHandlerWithSettings(ctx, logger, cfg, captures,
		planningapplication.NewPlanning(planningRepository), planningapplication.NewCalendarPlanner(planningRepository),
		connections, calendarScreens, oidcClient)
	if err != nil {
		logger.StartupFailed(diagnostics.OperationOIDCProvider, diagnostics.ReasonInitializationFailed)
		return app{}, false
	}
	return built, true
}

// startFetching runs the fetch loop, if there is one, until ctx ends. The
// returned function stops the loop and waits until it has returned.
func (a app) startFetching(ctx context.Context, logger *diagnostics.Logger) (stop func()) {
	if a.fetcher == nil {
		return func() {}
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := a.fetcher.Run(fetchCtx); err != nil && !errors.Is(err, context.Canceled) {
			logger.FetchLoopStopped()
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
