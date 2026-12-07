package config

import (
	"errors"
	"flag"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	ServerURL         string
	Token             string
	HeartbeatInterval time.Duration
	ReportInterval    time.Duration
	RequestTimeout    time.Duration
	DockerSocket      string
	NetNSSocket       string
	StateDir          string
}

func Parse() (Config, error) {
	cfg := Config{}
	flag.StringVar(&cfg.ServerURL, "server", env("NODERIVO_SERVER_URL", ""), "Noderivo Control Plane URL")
	cfg.Token = env("NODERIVO_NODE_TOKEN", "")
	flag.DurationVar(&cfg.HeartbeatInterval, "heartbeat-interval", durationEnv("NODERIVO_HEARTBEAT_INTERVAL", 30*time.Second), "heartbeat interval")
	flag.DurationVar(&cfg.ReportInterval, "report-interval", durationEnv("NODERIVO_REPORT_INTERVAL", 30*time.Second), "report interval")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", durationEnv("NODERIVO_REQUEST_TIMEOUT", 10*time.Second), "HTTP timeout")
	flag.StringVar(&cfg.DockerSocket, "docker-socket", env("NODERIVO_DOCKER_SOCKET", "/var/run/docker.sock"), "Docker Engine Unix socket")
	flag.StringVar(&cfg.NetNSSocket, "netns-socket", env("NODERIVO_AGENT_NETNS_SOCKET", ""), "local on-demand Docker NetNS helper socket")
	flag.StringVar(&cfg.StateDir, "state-dir", env("NODERIVO_STATE_DIR", "/var/lib/noderivo-agent"), "persistent Agent state directory")
	flag.Parse()
	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	parsed, err := url.Parse(cfg.ServerURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1"))) {
		return Config{}, errors.New("server URL must use HTTPS (HTTP is allowed only for localhost)")
	}
	if len(cfg.Token) < 32 {
		return Config{}, errors.New("NODERIVO_NODE_TOKEN is required")
	}
	if cfg.HeartbeatInterval <= 0 || cfg.ReportInterval <= 0 || cfg.RequestTimeout <= 0 {
		return Config{}, errors.New("intervals and timeout must be positive")
	}
	if !strings.HasPrefix(cfg.StateDir, "/") {
		return Config{}, errors.New("state directory must be an absolute path")
	}
	if cfg.NetNSSocket != "" && (!filepath.IsAbs(cfg.NetNSSocket) || filepath.Clean(cfg.NetNSSocket) != cfg.NetNSSocket) {
		return Config{}, errors.New("NetNS helper socket must be an absolute path")
	}
	return cfg, nil
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
func durationEnv(key string, fallback time.Duration) time.Duration {
	value, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}
