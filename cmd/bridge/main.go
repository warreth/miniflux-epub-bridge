// Command bridge runs the Miniflux to EPUB bridge.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/warreth/miniflux-epub-bridge/internal/config"
	"github.com/warreth/miniflux-epub-bridge/internal/server"
)

var version = "0.1.2"

func main() {
	var (
		addr    = flag.String("addr", ":8080", "HTTP listen address")
		dataDir = flag.String("data-dir", "/data", "directory for config, state and cache")
		reset   = flag.Bool("reset-password", false, "generate a new admin password and enable login")
		showVer = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()

	if *showVer {
		fmt.Println(version)
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if *reset {
		password, err := config.ResetPassword(*dataDir)
		if err != nil {
			logger.Error("password reset failed", "error", err)
			os.Exit(1)
		}
		fmt.Printf("Admin password reset. Login is enabled.\n\nNew password: %s\n\nSign in at http://<bridge-address>%s/login\n", password, *addr)
		return
	}

	srv, err := server.New(server.Options{DataDir: *dataDir, Version: version, Logger: logger})
	if err != nil {
		logger.Error("could not start", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv.StartScheduler(ctx)

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      15 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		logger.Info("miniflux-epub-bridge listening", "address", *addr, "data", *dataDir, "version", version)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server stopped", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("shutdown", "error", err)
	}
	logger.Info("stopped")
}
