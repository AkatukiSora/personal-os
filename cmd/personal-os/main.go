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
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
	}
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
