package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	DefaultHost         = "0.0.0.0"
	DefaultPort         = 8000
	DefaultMaxRetries   = 3
	DefaultTimeoutSec   = 20
	DefaultDownloadRoot = "/tmp/github-mcp"
)

// Config holds runtime settings for the GitHub MCP server.
type Config struct {
	Token        string `toml:"token"`
	Host         string `toml:"host"`
	Port         int    `toml:"port"`
	MaxRetries   int    `toml:"max_retries"`
	TimeoutSec   int    `toml:"timeout"`
	DownloadRoot string `toml:"download_root"`
}

// Defaults returns a Config populated with safe default values.
func Defaults() Config {
	return Config{
		Host:         DefaultHost,
		Port:         DefaultPort,
		MaxRetries:   DefaultMaxRetries,
		TimeoutSec:   DefaultTimeoutSec,
		DownloadRoot: DefaultDownloadRoot,
	}
}

// ListenAddr returns the host:port string for net/http.
func (c Config) ListenAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// Timeout returns the configured HTTP API timeout as a time.Duration.
func (c Config) Timeout() time.Duration {
	return time.Duration(c.TimeoutSec) * time.Second
}

// Load reads a TOML config file, applying defaults for missing or invalid fields.
// If the file does not exist or fails to parse, defaults are used and a warning is logged.
func Load(path string, logger *slog.Logger) Config {
	cfg := Defaults()
	expanded := ExpandHome(path)

	data, err := os.ReadFile(expanded)
	if err != nil {
		if logger != nil {
			logger.Warn("failed to read config file, using defaults", "path", expanded, "error", err)
		}
	} else {
		var parsed Config
		if err := toml.Unmarshal(data, &parsed); err != nil {
			if logger != nil {
				logger.Warn("failed to parse TOML config, using defaults", "path", expanded, "error", err)
			}
		} else {
			if parsed.Token != "" {
				cfg.Token = strings.TrimSpace(parsed.Token)
			}
			if strings.TrimSpace(parsed.Host) != "" {
				cfg.Host = strings.TrimSpace(parsed.Host)
			}
			if parsed.Port != 0 {
				cfg.Port = parsed.Port
			}
			if parsed.MaxRetries != 0 {
				cfg.MaxRetries = parsed.MaxRetries
			}
			if parsed.TimeoutSec != 0 {
				cfg.TimeoutSec = parsed.TimeoutSec
			}
			if strings.TrimSpace(parsed.DownloadRoot) != "" {
				cfg.DownloadRoot = strings.TrimSpace(parsed.DownloadRoot)
			}
		}
	}

	// Allow GITHUB_TOKEN environment variable as fallback when config token is empty.
	if cfg.Token == "" {
		if envTok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); envTok != "" {
			cfg.Token = envTok
		}
	}

	cfg.normalize()
	return cfg
}

func (c *Config) normalize() {
	if c.Port < 1 {
		c.Port = 1
	} else if c.Port > 65535 {
		c.Port = 65535
	}
	if c.MaxRetries < 1 {
		c.MaxRetries = 1
	}
	if c.TimeoutSec < 1 {
		c.TimeoutSec = 1
	}
	if strings.TrimSpace(c.Host) == "" {
		c.Host = DefaultHost
	}

	root := ExpandHome(c.DownloadRoot)
	if !filepath.IsAbs(root) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			root = filepath.Join(home, root)
		} else if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	c.DownloadRoot = filepath.Clean(root)
}

// ExpandHome replaces a leading "~" or "~/" with the user's home directory.
func ExpandHome(p string) string {
	if p == "" {
		return p
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
