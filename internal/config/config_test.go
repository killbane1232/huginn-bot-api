package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFromEnvironmentRequiresCredentials(t *testing.T) {
	t.Setenv("BOT_API_TOKEN", "")
	t.Setenv("HUGINN_USERNAME", "")
	if _, err := FromEnvironment(); err == nil {
		t.Fatal("expected missing token error")
	}
}

func TestRNSConfiguration(t *testing.T) {
	t.Setenv("BOT_API_TOKEN", "token")
	t.Setenv("HUGINN_USERNAME", "rns-bot")
	t.Setenv("BOT_API_ADDR", "")
	dir := t.TempDir()
	configFile := filepath.Join(dir, "rns", "config")
	if err := os.MkdirAll(filepath.Dir(configFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile, []byte("[reticulum]\n[interfaces]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUGINN_DB_PATH", filepath.Join(dir, "huginn.db"))
	t.Setenv("HUGINN_RNS_CONFIG", "")
	t.Setenv("MUNINN_ADDR", " RNS://0123456789ABCDEF0123456789ABCDEF ")
	cfg, err := FromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Address != ":8081" {
		t.Fatal("unexpected default bind address")
	}
	if cfg.MuninnAddr != "rns://0123456789abcdef0123456789abcdef" || cfg.RNSConfig != configFile || cfg.Database != filepath.Join(dir, "huginn.db") {
		t.Fatal("RNS normalization changed the database or lost the config path")
	}
	for _, value := range []string{"rns://localhost", "rns://0123456789abcdef0123456789abcdeg", cfg.MuninnAddr + "/", cfg.MuninnAddr + ":4242", cfg.MuninnAddr + "?secret", cfg.MuninnAddr + "#secret", "rns://user@0123456789abcdef0123456789abcdef"} {
		t.Setenv("MUNINN_ADDR", value)
		if _, err := FromEnvironment(); err == nil {
			t.Fatal("accepted an invalid RNS destination")
		}
	}
	t.Setenv("MUNINN_ADDR", cfg.MuninnAddr)
	for _, path := range []string{filepath.Join(dir, "secret-config-missing"), dir} {
		t.Setenv("HUGINN_RNS_CONFIG", path)
		_, err := FromEnvironment()
		if err == nil {
			t.Fatal("accepted a missing config or a directory")
		}
		if strings.Contains(err.Error(), path) {
			t.Fatal("configuration error exposed the configured path")
		}
	}
	t.Setenv("HUGINN_RNS_CONFIG", configFile)
	if _, err := FromEnvironment(); err != nil {
		t.Fatal(err)
	}
	// The config file exists, so only the destination can cause validation to fail.
	for _, value := range []string{"", " ", "127.0.0.1:4242", "http://example.test", "https://example.test", "0123456789abcdef0123456789abcdef"} {
		t.Setenv("MUNINN_ADDR", value)
		if _, err := FromEnvironment(); err == nil || !strings.Contains(err.Error(), "MUNINN_ADDR") {
			t.Fatal("expected invalid or missing MUNINN_ADDR error")
		}
	}
}

func TestChunkTTLValidation(t *testing.T) {
	t.Setenv("BOT_API_TOKEN", "test")
	t.Setenv("HUGINN_USERNAME", "bot")
	t.Setenv("MUNINN_ADDR", "rns://0123456789abcdef0123456789abcdef")
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte("[reticulum]\n[interfaces]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUGINN_RNS_CONFIG", path)
	for _, ttl := range []string{"1d", "1W", "1m", ""} {
		t.Setenv("HUGINN_CHUNK_TTL", ttl)
		if _, err := FromEnvironment(); err != nil {
			t.Fatal(err)
		}
	}
	for _, ttl := range []string{"1h", "1year", "  ", "2w"} {
		t.Setenv("HUGINN_CHUNK_TTL", ttl)
		if _, err := FromEnvironment(); err == nil || !strings.Contains(err.Error(), "HUGINN_CHUNK_TTL") {
			t.Fatal("invalid configured TTL accepted")
		}
	}
}
