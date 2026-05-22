package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jryannel/json-server-go/internal/config"
	"github.com/jryannel/json-server-go/internal/logger"
	"github.com/jryannel/json-server-go/internal/server"
	"github.com/jryannel/json-server-go/internal/store"
)

var (
	flagConfig = flag.String("config", "", "path to YAML config file (optional)")
	flagDB     = flag.String("db", "", "path to JSON db file (overrides config.store.file)")
	flagAddr   = flag.String("addr", "", "listen address host:port (overrides config.server)")
)

func main() {
	flag.Parse()

	cfg, err := config.Load(*flagConfig)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if *flagDB != "" {
		cfg.Store.File = *flagDB
	}
	if *flagAddr != "" {
		// crude parse: split host:port
		host, port, ok := splitHostPort(*flagAddr)
		if !ok {
			log.Fatalf("invalid -addr %q (want host:port)", *flagAddr)
		}
		cfg.Server.Host = host
		cfg.Server.Port = port
	}

	logr, logCloser, err := logger.New(cfg.Log)
	if err != nil {
		log.Fatalf("logger: %v", err)
	}
	defer logCloser.Close()

	st, err := store.Open(cfg.Store, logr)
	if err != nil {
		logr.Error("store open failed", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	handler := server.New(cfg, st, logr)

	srv := &http.Server{
		Addr:         cfg.Server.Addr(),
		Handler:      handler,
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
		IdleTimeout:  cfg.Server.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logr.Info("server starting",
			"addr", srv.Addr,
			"db", cfg.Store.File,
			"auth_enabled", cfg.Auth.Enabled,
			"resources", st.Resources(),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-stop:
		logr.Info("shutdown signal received", "signal", sig.String())
	case err := <-errCh:
		logr.Error("server error", "err", err)
	}

	shutdownTO := cfg.Server.ShutdownTimeout
	if shutdownTO <= 0 {
		shutdownTO = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTO)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logr.Error("graceful shutdown failed", "err", err)
	}
	logr.Info("server stopped")
}

func splitHostPort(s string) (string, int, bool) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			host := s[:i]
			var p int
			if _, err := fmt.Sscanf(s[i+1:], "%d", &p); err != nil {
				return "", 0, false
			}
			return host, p, true
		}
	}
	return "", 0, false
}
