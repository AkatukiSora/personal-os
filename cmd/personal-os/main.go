package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/postgres"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	notificationpostgres "github.com/AkatukiSora/personal-os/internal/notification/postgres"
	planningpostgres "github.com/AkatukiSora/personal-os/internal/planning/postgres"
	sourcepostgres "github.com/AkatukiSora/personal-os/internal/source/postgres"
	"github.com/AkatukiSora/personal-os/internal/version"
	migrationfiles "github.com/AkatukiSora/personal-os/migrations"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			if !serve() {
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

type checkedRepository interface {
	Close()
	CheckSchema(context.Context) error
}

// openDatabase opens one PostgreSQL pool, observed by observer once started,
// and probes its schema. On failure it has already logged the reason and the
// caller only stops.
func openDatabase[R checkedRepository](ctx context.Context, logger *diagnostics.Logger, operation diagnostics.Operation, open func(context.Context, string, *diagnostics.Database) (R, error), databaseURL string, observer *diagnostics.Database) (R, bool) {
	var none R
	repository, err := open(ctx, databaseURL, observer)
	if err != nil {
		logger.StartupDatabaseFailed(operation, diagnostics.ClassifyDatabase(err))
		return none, false
	}
	logger.DBConnected(operation)
	if err := repository.CheckSchema(ctx); err != nil {
		repository.Close()
		logger.StartupDatabaseFailed(operation, diagnostics.ClassifyDatabase(err))
		return none, false
	}
	logger.DBSchemaChecked(operation)
	return repository, true
}

// serve runs the web server until a signal arrives. Every failure is logged
// once through diagnostics before it returns false; the caller must not print
// anything more.
func serve() (ok bool) {
	level, validLevel := diagnostics.ParseLevel(os.Getenv("PERSONAL_OS_LOG_LEVEL"))
	if !validLevel {
		diagnostics.NewStdout(diagnostics.LevelInfo).StartupConfigFailed(
			diagnostics.ConfigItemLogLevel, diagnostics.ValidationEnum, diagnostics.ReasonInvalidEnum)
		return false
	}
	logger := diagnostics.NewStdout(level)
	logger.StartupStarted(version.Current())

	cfg, err := config.Load()
	if err != nil {
		// Load returns config.Error for every failure; the zero value reports
		// fixed "unknown" fields if that ever stops being true.
		var diagnosis config.Error
		errors.As(err, &diagnosis)
		logger.StartupConfigFailed(diagnosis.Item, diagnosis.Validation, diagnosis.Reason)
		return false
	}
	validated := []diagnostics.ConfigItem{
		diagnostics.ConfigItemDatabaseURL, diagnostics.ConfigItemOIDCClientSecret, diagnostics.ConfigItemCSRFKey,
	}
	if cfg.GoogleCalendarEnabled {
		validated = append(validated, diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ConfigItemGoogleTokenKeyring)
	}
	for _, item := range validated {
		logger.ConfigItemValidated(item)
	}
	logger.ConfigValidated(cfg.GoogleCalendarEnabled)

	// Registered first, so it runs last: after the HTTP server, the fetch loop,
	// and the database pools have stopped.
	var shutdownStarted time.Time
	defer func() {
		if ok && !shutdownStarted.IsZero() {
			logger.ShutdownCompleted(time.Since(shutdownStarted))
		}
	}()

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(signalCtx)
	defer cancel()

	captureObserver := logger.Database(diagnostics.OperationCaptureDB)
	repository, opened := openDatabase(ctx, logger, diagnostics.OperationCaptureDB, postgres.OpenObserved, cfg.DatabaseURL, captureObserver)
	if !opened {
		return false
	}
	defer repository.Close()

	sourceObserver := logger.Database(diagnostics.OperationSourceDB)
	sourceRepository, opened := openDatabase(ctx, logger, diagnostics.OperationSourceDB, sourcepostgres.OpenObserved, cfg.DatabaseURL, sourceObserver)
	if !opened {
		return false
	}
	defer sourceRepository.Close()
	planningObserver := logger.Database(diagnostics.OperationPlanningDB)
	planningRepository, opened := openDatabase(ctx, logger, diagnostics.OperationPlanningDB, planningpostgres.OpenObserved, cfg.DatabaseURL, planningObserver)
	if !opened {
		return false
	}
	defer planningRepository.Close()

	notificationObserver := logger.Database(diagnostics.OperationNotificationDB)
	notificationRepository, opened := openDatabase(ctx, logger, diagnostics.OperationNotificationDB, notificationpostgres.OpenObserved, cfg.DatabaseURL, notificationObserver)
	if !opened {
		return false
	}
	defer notificationRepository.Close()
	// Startup is reported by its own events; from here on a slow or failed
	// statement and a lost connection are reported as database events.
	captureObserver.Start()
	sourceObserver.Start()
	planningObserver.Start()
	notificationObserver.Start()

	application, built := newApp(ctx, logger, cfg, repository, sourceRepository, planningRepository, notificationRepository, nil)
	if !built {
		return false
	}
	stopNotifications, err := application.startNotifications(ctx)
	if err != nil {
		logger.StartupFailed(diagnostics.OperationUnknown, diagnostics.ReasonInitializationFailed)
		return false
	}
	defer stopNotifications()
	server := &http.Server{
		Handler:           application.handler,
		ErrorLog:          logger.ServerErrorLog(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	stopFetching := application.startFetching(ctx, logger)
	defer stopFetching()

	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.StartupFailed(diagnostics.OperationHTTPListen, diagnostics.ReasonListenFailed)
		return false
	}
	logger.HTTPListening()
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- server.Serve(listener) }()
	select {
	case err := <-serveErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.StartupFailed(diagnostics.OperationHTTPServe, diagnostics.ReasonServeFailed)
			return false
		}
		return true
	case <-ctx.Done():
		shutdownStarted = time.Now()
		logger.ShutdownStarted()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			reason := diagnostics.ReasonInternalError
			if errors.Is(err, context.DeadlineExceeded) {
				reason = diagnostics.ReasonTimeout
			}
			logger.ShutdownFailed(diagnostics.OperationHTTPShutdown, reason, time.Since(shutdownStarted))
			return false
		}
		return true
	}
}
