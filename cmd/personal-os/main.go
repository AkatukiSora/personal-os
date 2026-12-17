package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/postgres"
	"github.com/AkatukiSora/personal-os/internal/config"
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
	ctx := context.Background()
	repository, err := postgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("database unavailable")
	}
	defer repository.Close()
	handler, err := web.NewHandler(ctx, cfg, repository)
	if err != nil {
		return errors.New("OIDC provider unavailable")
	}
	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return errors.New("HTTP server failed")
	}
	return nil
}
