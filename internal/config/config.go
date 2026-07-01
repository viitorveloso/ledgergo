// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"os"
	"strconv"
	"time"
)

// Config holds every tunable the service needs.
type Config struct {
	Env             string
	HTTPAddr        string
	DatabaseURL     string
	JWTSecret       string
	ISPB            string
	StreamPulseURL  string
	NotifyWorkers   int
	NotifyBuffer    int
	NotifyTimeout   time.Duration
	ShutdownTimeout time.Duration
	DBMaxConns      int
}

// IsDevelopment reports whether the service is running in development mode.
func (c Config) IsDevelopment() bool { return c.Env == "development" }

// DefaultDevJWTSecret is substituted in development when none is provided. It is
// deliberately obvious so it is never mistaken for production configuration.
const DefaultDevJWTSecret = "dev-insecure-secret-change-me"

// Load reads configuration from the environment, applies defaults, and fails
// fast on missing required values.
func Load() (Config, error) {
	c := Config{
		Env:             getenv("LEDGERGO_ENV", "development"),
		HTTPAddr:        getenv("LEDGERGO_HTTP_ADDR", ":8080"),
		DatabaseURL:     os.Getenv("LEDGERGO_DATABASE_URL"),
		JWTSecret:       os.Getenv("LEDGERGO_JWT_SECRET"),
		ISPB:            getenv("LEDGERGO_ISPB", "00000000"),
		StreamPulseURL:  os.Getenv("LEDGERGO_STREAMPULSE_URL"),
		NotifyWorkers:   getenvInt("LEDGERGO_NOTIFY_WORKERS", 4),
		NotifyBuffer:    getenvInt("LEDGERGO_NOTIFY_BUFFER", 256),
		NotifyTimeout:   getenvDuration("LEDGERGO_NOTIFY_TIMEOUT", 5*time.Second),
		ShutdownTimeout: getenvDuration("LEDGERGO_SHUTDOWN_TIMEOUT", 15*time.Second),
		DBMaxConns:      getenvInt("LEDGERGO_DB_MAX_CONNS", 20),
	}

	if c.DatabaseURL == "" {
		return c, errors.New("LEDGERGO_DATABASE_URL is required")
	}
	if c.JWTSecret == "" {
		if !c.IsDevelopment() {
			return c, errors.New("LEDGERGO_JWT_SECRET is required outside development")
		}
		c.JWTSecret = DefaultDevJWTSecret
	}
	return c, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getenvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getenvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}
