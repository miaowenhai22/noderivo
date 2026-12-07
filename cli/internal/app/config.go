package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	Server      string `json:"server"`
	Token       string `json:"token"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

func configPath() (string, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "noderivo", "config.json"), nil
}

func LoadConfig() (Config, error) {
	path, err := configPath()
	if err != nil {
		return Config{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if server, err := defaultServer(); err == nil {
			if normalized, err := normalizeServer(server); err == nil {
				return Config{}, fmt.Errorf("not logged in; run %s", loginHint(normalized))
			}
		}
		return Config{}, errors.New("not logged in; run `noderivo login <server>` using your Console URL")
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if cfg.Server == "" || cfg.Token == "" {
		return Config{}, errors.New("invalid CLI config; log in again")
	}
	return cfg, nil
}

func SaveConfig(cfg Config) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("secure config directory: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err := os.Chmod(temporary, 0o600); err != nil {
		return fmt.Errorf("secure config: %w", err)
	}
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}

func DeleteConfig() error {
	path, err := configPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func defaultServer() (string, error) {
	if value := strings.TrimSpace(os.Getenv("NODERIVO_SERVER_URL")); value != "" {
		return value, nil
	}
	for _, path := range []string{"/usr/local/etc/noderivo/server", "/etc/noderivo/server"} {
		data, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(data)) != "" {
			return strings.TrimSpace(string(data)), nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read default server: %w", err)
		}
	}
	return "", errors.New("no default Noderivo server; run `noderivo login <server>`")
}

func normalizeServer(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("server must be an absolute HTTP(S) URL")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return "", errors.New("HTTPS is required for non-local servers")
	}
	return raw, nil
}

func loginHint(server string) string {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "`noderivo login <server>` using your Console URL"
	}
	u.User = nil
	u.RawQuery, u.Fragment = "", ""
	u.ForceQuery = false
	address := u.String()
	if strings.ContainsAny(address, " \t\n'\"$&;|<>!()[]*?\\#`") {
		address = "'" + strings.ReplaceAll(address, "'", "'\\''") + "'"
	}
	return "`noderivo login " + address + "`"
}
