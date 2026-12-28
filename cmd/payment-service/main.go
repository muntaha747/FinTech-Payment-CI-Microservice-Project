// Command payment-service runs the Payment Service HTTP API.
//
// It listens on PORT (default 8080). Build the binary with:
//
//	go build -o payment-service ./cmd/payment-service
//
// then run ./payment-service. In EKS, SIGTERM triggers a graceful
// shutdown that drains in-flight requests before exiting.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/muntaha747/fintech-payment-service/internal/config"
	"github.com/muntaha747/fintech-payment-service/internal/httpapi"
	"github.com/muntaha747/fintech-payment-service/internal/observability"
	"github.com/muntaha747/fintech-payment-service/internal/payment"
)

func main() {
	if err := run(); err != nil {
		slog.Error("payment service exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	// DB_HOST set (Kubernetes/RDS) = MySQL repository.
	// DB_HOST empty (local run) = in-memory repository.
	var repo payment.Repository
	if cfg.DBHost != "" {
		mysqlRepo, err := payment.NewMySQLRepository(context.Background(),
			cfg.DBHost, cfg.DBPort, cfg.DBName, cfg.DBUsername, cfg.DBPassword)
		if err != nil {
			return fmt.Errorf("connect mysql: %w", err)
		}
		defer mysqlRepo.Close()
		repo = mysqlRepo
		logger.Info("using MySQL repository", "host", cfg.DBHost, "database", cfg.DBName)
	} else {
		repo = payment.NewMemoryRepository()
		logger.Info("DB_HOST not set, using in-memory repository")
	}
	service := payment.NewService(repo)
	metrics := observability.NewMetrics()
	api := httpapi.NewServer(cfg, service, metrics, logger)

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Graceful shutdown: Kubernetes sends SIGTERM, we stop accepting new
	// requests and give in-flight ones time to finish.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("payment service listening",
			"port", cfg.Port,
			"environment", cfg.Environment,
			"debug_endpoints", cfg.EnableDebugEndpoints,
		)
		errCh <- server.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining requests", "timeout", cfg.ShutdownTimeout.String())
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		logger.Info("payment service stopped cleanly")
		return nil
	}
}
