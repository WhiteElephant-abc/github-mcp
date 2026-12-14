package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadValidTOML(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config.toml")
	content := `
token = "ghp_test_token"
host = "127.0.0.1"
port = 9090
max_retries = 5
timeout = 45
download_root = "/tmp/custom-gh"
`
	if err := os.WriteFile(cfgFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Load(cfgFile, nil)
	if cfg.Token != "ghp_test_token" {
		t.Errorf("Token = %q, want %q", cfg.Token, "ghp_test_token")
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 9090 {
		t.Errorf("ListenAddr = %q, want 127.0.0.1:9090", cfg.ListenAddr())
	}
	if cfg.MaxRetries != 5 || cfg.TimeoutSec != 45 {
		t.Errorf("MaxRetries=%d TimeoutSec=%d, want 5/45", cfg.MaxRetries, cfg.TimeoutSec)
	}
	if cfg.DownloadRoot != "/tmp/custom-gh" {
		t.Errorf("DownloadRoot = %q, want /tmp/custom-gh", cfg.DownloadRoot)
	}
}

func TestLoadMissingFileUsesDefaultsAndEnvToken(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_from_env")
	cfg := Load(filepath.Join(t.TempDir(), "nonexistent.toml"), nil)
	if cfg.Token != "ghp_from_env" {
		t.Errorf("Token = %q, want ghp_from_env", cfg.Token)
	}
	if cfg.Host != DefaultHost || cfg.Port != DefaultPort {
		t.Errorf("ListenAddr = %q, want %s:%d", cfg.ListenAddr(), DefaultHost, DefaultPort)
	}
}

func TestNormalizeBounds(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config.toml")
	content := `
port = 99999
max_retries = -2
timeout = -5
`
	if err := os.WriteFile(cfgFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Load(cfgFile, nil)
	if cfg.Port != 65535 {
		t.Errorf("Port = %d, want 65535", cfg.Port)
	}
	if cfg.MaxRetries != 1 {
		t.Errorf("MaxRetries = %d, want 1", cfg.MaxRetries)
	}
	if cfg.TimeoutSec != 1 {
		t.Errorf("TimeoutSec = %d, want 1", cfg.TimeoutSec)
	}
}
