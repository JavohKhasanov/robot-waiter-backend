// Package config loads server configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL     string
	HTTPAddr        string
	MediaDir        string
	CORSOrigins     []string
	LogLevel        slog.Level
	LogFormat       string // "json" or "text"
	RequestTimeout  time.Duration
	ShutdownTimeout time.Duration

	JWTSecret  string
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	// CookieSecure: "auto" marks the refresh cookie Secure when the request
	// came over HTTPS; "true" / "false" force it.
	CookieSecure string
	// TrustProxy reads the client IP from X-Forwarded-For set by a proxy on
	// a private network (Caddy). Only enable it when the server is not
	// reachable directly, or clients can spoof their IP.
	TrustProxy bool
}

// Load reads the environment. Every problem is reported at once so a
// misconfigured install can be fixed in one pass.
func Load() (Config, error) {
	var errs []error

	cfg := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		HTTPAddr:    envOr("HTTP_ADDR", ":8080"),
		MediaDir:    envOr("MEDIA_DIR", "./var/media"),
		CORSOrigins: splitList(envOr("CORS_ORIGINS", "http://localhost:5173")),
		LogFormat:   envOr("LOG_FORMAT", "json"),

		JWTSecret:    os.Getenv("JWT_SECRET"),
		CookieSecure: envOr("COOKIE_SECURE", "auto"),
		TrustProxy:   envOr("TRUST_PROXY", "false") == "true",
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if len(cfg.JWTSecret) < 32 {
		errs = append(errs, errors.New("JWT_SECRET is required, at least 32 characters (e.g. `openssl rand -base64 48`)"))
	}
	if cfg.CookieSecure != "auto" && cfg.CookieSecure != "true" && cfg.CookieSecure != "false" {
		errs = append(errs, fmt.Errorf("COOKIE_SECURE must be auto, true or false, got %q", cfg.CookieSecure))
	}
	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("LOG_FORMAT must be json or text, got %q", cfg.LogFormat))
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(envOr("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}

	var err error
	if cfg.RequestTimeout, err = durationEnv("REQUEST_TIMEOUT", 10*time.Second); err != nil {
		errs = append(errs, err)
	}
	if cfg.ShutdownTimeout, err = durationEnv("SHUTDOWN_TIMEOUT", 15*time.Second); err != nil {
		errs = append(errs, err)
	}
	if cfg.AccessTTL, err = durationEnv("ACCESS_TTL", 15*time.Minute); err != nil {
		errs = append(errs, err)
	}
	if cfg.RefreshTTL, err = durationEnv("REFRESH_TTL", 30*24*time.Hour); err != nil {
		errs = append(errs, err)
	}

	return cfg, errors.Join(errs...)
}

// Tools is what command-line tools (seed, rwctl) need: no HTTP, no secrets.
type Tools struct {
	DatabaseURL string
	MediaDir    string
}

func LoadTools() (Tools, error) {
	t := Tools{DatabaseURL: os.Getenv("DATABASE_URL"), MediaDir: envOr("MEDIA_DIR", "./var/media")}
	if t.DatabaseURL == "" {
		return t, errors.New("DATABASE_URL is required")
	}
	return t, nil
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func durationEnv(key string, fallback time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
