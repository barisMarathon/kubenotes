package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/barisMarathon/kubenotes/internal/domain"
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

	dbStore, err := sqlite.Open(*dbPath)
	if err != nil {
		logger.Error("failed to initialize sqlite store", "db", *dbPath, "err", err)
		os.Exit(1)
	}
	defer func() {
		if err := dbStore.Close(); err != nil {
			logger.Warn("error closing sqlite store", "err", err)
		}
	}()

	// Optional declarative bootstrap for the initial Admin account via env vars (only when DB has 0 users).
	if count, cErr := dbStore.CountUsers(context.Background()); cErr == nil && count == 0 {
		adminUser := strings.TrimSpace(os.Getenv("KUBENOTES_ADMIN_USER"))
		adminPass := os.Getenv("KUBENOTES_ADMIN_PASSWORD")
		adminName := strings.TrimSpace(os.Getenv("KUBENOTES_ADMIN_NAME"))
		if adminUser != "" && adminPass != "" {
			if _, uErr := dbStore.CreateUser(context.Background(), domain.CreateUserInput{
				Username:    adminUser,
				DisplayName: adminName,
				Role:        domain.RoleAdmin,
				Password:    adminPass,
			}); uErr != nil {
				logger.Error("failed to bootstrap initial admin account from env", "username", adminUser, "err", uErr)
				os.Exit(1)
			}
			logger.Info("bootstrapped initial admin account from environment", "username", adminUser)
		} else {
			logger.Info("no users configured yet — visit /setup to create the initial Admin account")
		}
	}

	inspector, err := k8s.Connect(*kubeconfig, *clusterName)
	if err != nil {
		logger.Error("failed to connect read-only kubernetes client", "err", err)
		os.Exit(1)
	}
	// Share short-lived read-only list snapshots across concurrent browser polling tabs.
	inspector.SetCacheTTL(4 * time.Second)

	srv := web.NewServer(inspector, dbStore, dbStore, logger)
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
