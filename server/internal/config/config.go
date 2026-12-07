package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	ListenAddr           string
	DatabaseURL          string
	AdminUsername        string
	AdminPasswordHash    string
	SessionTTL           time.Duration
	CookieSecure         bool
	OfflineThreshold     time.Duration
	DataStaleThreshold   time.Duration
	OfflineCheckInterval time.Duration
	TrustedProxyCIDRs    []netip.Prefix
	AccessZone           string
	ConsoleOrigin        string
}

func Load() (Config, error) {
	ttl, err := time.ParseDuration(env("NODERIVO_SESSION_TTL", "24h"))
	if err != nil || ttl <= 0 {
		return Config{}, fmt.Errorf("invalid NODERIVO_SESSION_TTL")
	}
	secure, err := strconv.ParseBool(env("NODERIVO_COOKIE_SECURE", "true"))
	if err != nil {
		return Config{}, fmt.Errorf("invalid NODERIVO_COOKIE_SECURE: %w", err)
	}
	offline, err := time.ParseDuration(env("NODERIVO_OFFLINE_THRESHOLD", "90s"))
	if err != nil || offline <= 0 {
		return Config{}, fmt.Errorf("invalid NODERIVO_OFFLINE_THRESHOLD")
	}
	stale, err := time.ParseDuration(env("NODERIVO_DATA_STALE_THRESHOLD", "90s"))
	if err != nil || stale <= 0 {
		return Config{}, fmt.Errorf("invalid NODERIVO_DATA_STALE_THRESHOLD")
	}
	checkInterval, err := time.ParseDuration(env("NODERIVO_OFFLINE_CHECK_INTERVAL", "10s"))
	if err != nil || checkInterval <= 0 {
		return Config{}, fmt.Errorf("invalid NODERIVO_OFFLINE_CHECK_INTERVAL")
	}
	trustedProxyCIDRs, err := parseTrustedProxyCIDRs(os.Getenv("NODERIVO_TRUSTED_PROXY_CIDRS"))
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		ListenAddr:           env("NODERIVO_LISTEN_ADDR", ":8080"),
		DatabaseURL:          strings.TrimSpace(os.Getenv("NODERIVO_DATABASE_URL")),
		AdminUsername:        strings.TrimSpace(env("NODERIVO_ADMIN_USERNAME", "admin")),
		AdminPasswordHash:    strings.TrimSpace(os.Getenv("NODERIVO_ADMIN_PASSWORD_HASH")),
		SessionTTL:           ttl,
		CookieSecure:         secure,
		OfflineThreshold:     offline,
		DataStaleThreshold:   stale,
		OfflineCheckInterval: checkInterval,
		TrustedProxyCIDRs:    trustedProxyCIDRs,
		AccessZone:           strings.ToLower(strings.TrimSpace(os.Getenv("NODERIVO_ACCESS_ZONE"))),
		ConsoleOrigin:        strings.TrimRight(strings.TrimSpace(os.Getenv("NODERIVO_CONSOLE_ORIGIN")), "/"),
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("NODERIVO_DATABASE_URL is required")
	}
	if cfg.AdminUsername == "" || cfg.AdminPasswordHash == "" {
		return Config{}, errors.New("NODERIVO_ADMIN_USERNAME and NODERIVO_ADMIN_PASSWORD_HASH are required")
	}
	if !strings.HasPrefix(cfg.AdminPasswordHash, "$2") {
		return Config{}, errors.New("NODERIVO_ADMIN_PASSWORD_HASH must be a bcrypt hash")
	}
	return cfg, nil
}

func parseTrustedProxyCIDRs(value string) ([]netip.Prefix, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	fields := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
	prefixes := make([]netip.Prefix, 0, len(fields))
	for _, field := range fields {
		prefix, err := netip.ParsePrefix(field)
		if err != nil {
			return nil, fmt.Errorf("invalid NODERIVO_TRUSTED_PROXY_CIDRS entry %q", field)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
