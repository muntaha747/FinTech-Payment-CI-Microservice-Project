// Package config loads service configuration from environment variables.
// In Kubernetes these values come from the Deployment env / ConfigMap,
// so the same image can run in every environment without a rebuild.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds every runtime setting for the service.
type Config struct {
	Port                 int
	LogLevel             slog.Level
	Environment          string
	ShutdownTimeout      time.Duration
	RequestTimeout       time.Duration
	EnableDebugEndpoints bool

	// MySQL (RDS). DBHost empty = in-memory repository (local runs).
	DBHost     string
	DBPort     int
	DBName     string
	DBUsername string
	DBPassword string
}

// Load reads and validates configuration. Invalid values fail fast at
// startup instead of causing confusing behaviour later.
func Load() (Config, error) {
	cfg := Config{
		Port:                 8080,
		LogLevel:             slog.LevelInfo,
		Environment:          "local",
		ShutdownTimeout:      15 * time.Second,
		RequestTimeout:       10 * time.Second,
		EnableDebugEndpoints: false,
		DBPort:               3306,
		DBName:               "paymentdb",
	}

	if v := strings.TrimSpace(os.Getenv("PORT")); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, fmt.Errorf("PORT must be a number between 1 and 65535, got %q", v)
		}
		cfg.Port = port
	}

	if v := strings.TrimSpace(os.Getenv("LOG_LEVEL")); v != "" {
		var level slog.Level
		if err := level.UnmarshalText([]byte(strings.ToUpper(v))); err != nil {
			return Config{}, fmt.Errorf("LOG_LEVEL must be DEBUG, INFO, WARN or ERROR, got %q", v)
		}
		cfg.LogLevel = level
	}

	if v := strings.TrimSpace(os.Getenv("ENVIRONMENT")); v != "" {
		cfg.Environment = v
	}

	if v := strings.TrimSpace(os.Getenv("SHUTDOWN_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT must be a positive duration like 15s, got %q", v)
		}
		cfg.ShutdownTimeout = d
	}

	if v := strings.TrimSpace(os.Getenv("REQUEST_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("REQUEST_TIMEOUT must be a positive duration like 10s, got %q", v)
		}
		cfg.RequestTimeout = d
	}

	if v := strings.TrimSpace(os.Getenv("ENABLE_DEBUG_ENDPOINTS")); v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("ENABLE_DEBUG_ENDPOINTS must be true or false, got %q", v)
		}
		cfg.EnableDebugEndpoints = enabled
	}

	cfg.DBHost = strings.TrimSpace(os.Getenv("DB_HOST"))
	cfg.DBName = strings.TrimSpace(os.Getenv("DB_NAME"))
	if cfg.DBName == "" {
		cfg.DBName = "paymentdb"
	}
	cfg.DBUsername = os.Getenv("DB_USERNAME")
	cfg.DBPassword = os.Getenv("DB_PASSWORD")
	if v := strings.TrimSpace(os.Getenv("DB_PORT")); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, fmt.Errorf("DB_PORT must be a number between 1 and 65535, got %q", v)
		}
		cfg.DBPort = port
	}
	if cfg.DBHost != "" && cfg.DBUsername == "" {
		return Config{}, fmt.Errorf("DB_USERNAME is required when DB_HOST is set")
	}

	return cfg, nil
}
