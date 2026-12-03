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
	// An existing HTTP deployment does not require any RNS files.
	t.Setenv("MUNINN_ADDR", "https://muninn.example")
	t.Setenv("HUGINN_RNS_CONFIG", filepath.Join(dir, "missing"))
	if _, err := FromEnvironment(); err != nil {
		t.Fatal(err)
	}
}

func TestFromEnvironmentDefaults(t *testing.T) {
	t.Setenv("BOT_API_TOKEN", "token")
	t.Setenv("HUGINN_USERNAME", "weather-bot")
	t.Setenv("BOT_API_ADDR", "")
	t.Setenv("MUNINN_ADDR", "http://muninn.internal:8080")
	config, err := FromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if config.Address != ":8081" || config.MuninnAddr != "http://muninn.internal:8080" {
		t.Fatal("unexpected default bind address or Muninn ENV address")
	}
}

func TestMuninnAddressFromEnvironment(t *testing.T) {
	t.Setenv("BOT_API_TOKEN", "token")
	t.Setenv("HUGINN_USERNAME", "weather-bot")
	for _, value := range []string{"", "   ", "muninn.internal:8080", "ftp://muninn.internal", "https://", "http://muninn.internal?x=1", "http://muninn.internal#fragment"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("MUNINN_ADDR", value)
			if _, err := FromEnvironment(); err == nil {
				t.Fatal("expected invalid or missing MUNINN_ADDR error")
			}
		})
	}
	t.Setenv("MUNINN_ADDR", " https://muninn.internal/directory/ ")
	cfg, err := FromEnvironment()
	if err != nil || cfg.MuninnAddr != "https://muninn.internal/directory" {
		t.Fatalf("normalized Muninn address = %q, err = %v", cfg.MuninnAddr, err)
	}
}
