package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/postgres"
	"github.com/AkatukiSora/personal-os/internal/config"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningpostgres "github.com/AkatukiSora/personal-os/internal/planning/postgres"
	"github.com/AkatukiSora/personal-os/internal/source/application"
	"github.com/AkatukiSora/personal-os/internal/source/googlecalendar"
	sourcepostgres "github.com/AkatukiSora/personal-os/internal/source/postgres"
	"github.com/AkatukiSora/personal-os/internal/version"
	"github.com/AkatukiSora/personal-os/internal/web"
	migrationfiles "github.com/AkatukiSora/personal-os/migrations"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			if err := serve(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "migrations":
			if err := exportMigrations(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			return
		}
	}
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
	}
}

func exportMigrations(args []string) error {
	if len(args) != 2 || args[0] != "export" || args[1] == "" {
		return errors.New("usage: personal-os migrations export <directory>")
	}
	return migrationfiles.Export(args[1])
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return errors.New("configuration invalid")
	}
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(signalCtx)
	defer cancel()

	repository, err := postgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("database unavailable")
	}
	defer repository.Close()

	sourceRepository, err := sourcepostgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("calendar source database unavailable")
	}
	defer sourceRepository.Close()
	calendarScreens, err := application.NewCalendarScreens(sourceRepository)
	if err != nil {
		return errors.New("calendar screen service unavailable")
	}
	planningRepository, err := planningpostgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("planning settings database unavailable")
	}
	defer planningRepository.Close()
	planning := planningapplication.NewPlanning(planningRepository)

	var sourceConnections *application.Connections
	var fetcher *application.Fetcher
	if cfg.GoogleCalendarEnabled {
		oauth, err := googlecalendar.NewOAuth(cfg.GoogleOAuthClientID, cfg.GoogleOAuthClientSecret, cfg.GoogleRedirectURL, nil)
		if err != nil {
			return errors.New("calendar OAuth unavailable")
		}
		sourceConnections, err = application.NewConnections(sourceRepository, oauth, cfg.GoogleTokenKeyring)
		if err != nil {
			return errors.New("calendar connection service unavailable")
		}
		fetcher, err = application.NewFetcher(sourceRepository, sourceConnections, googlecalendar.NewCalendarClient(nil))
		if err != nil {
			return errors.New("calendar fetch service unavailable")
		}
	}
	handler, err := web.NewHandlerWithSettings(ctx, cfg, repository, planning, sourceConnections, calendarScreens, nil)
	if err != nil {
		return errors.New("OIDC provider unavailable")
	}
	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	var fetchDone chan struct{}
	if fetcher != nil {
		fetchDone = make(chan struct{})
		go func() {
			defer close(fetchDone)
			if err := fetcher.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(os.Stderr, "calendar fetch stopped")
			}
		}()
		defer func() {
			cancel()
			<-fetchDone
		}()
	}

	serveErrors := make(chan error, 1)
	go func() { serveErrors <- server.ListenAndServe() }()
	select {
	case err := <-serveErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return errors.New("HTTP server failed")
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return errors.New("HTTP server shutdown failed")
		}
		return nil
	}
}
