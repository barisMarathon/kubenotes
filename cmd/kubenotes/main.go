package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/barisMarathon/kubenotes/internal/k8s"
	"github.com/barisMarathon/kubenotes/internal/store/sqlite"
	"github.com/barisMarathon/kubenotes/internal/web"
)

func main() {
	addr := flag.String("addr", envOrDefault("KUBENOTES_ADDR", ":8080"), "HTTP listen address")
	dbPath := flag.String("db", envOrDefault("KUBENOTES_DB_PATH", "/data/kubenotes.db"), "SQLite database path")
	kubeconfig := flag.String("kubeconfig", os.Getenv("KUBECONFIG"), "Optional kubeconfig path (defaults to in-cluster config)")
	clusterName := flag.String("cluster-name", os.Getenv("KUBENOTES_CLUSTER_NAME"), "Optional display name for the cluster")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	noteStore, err := sqlite.Open(*dbPath)
	if err != nil {
		logger.Error("failed to initialize note store", "db", *dbPath, "err", err)
		os.Exit(1)
	}
	defer func() {
		if err := noteStore.Close(); err != nil {
			logger.Warn("error closing note store", "err", err)
		}
	}()

	inspector, err := k8s.Connect(*kubeconfig, *clusterName)
	if err != nil {
		logger.Error("failed to connect read-only kubernetes client", "err", err)
		os.Exit(1)
	}

	srv := web.NewServer(inspector, noteStore, logger)
	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("starting kubenotes server (strictly read-only on Kubernetes)",
			"addr", *addr,
			"db", *dbPath,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down kubenotes server")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
