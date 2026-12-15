//go:build darwin || linux

package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRNSConfigRejectsNamedPipeWithoutWaitingForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOT_API_TOKEN", "test")
	t.Setenv("HUGINN_USERNAME", "bot")
	t.Setenv("MUNINN_ADDR", "rns://0123456789abcdef0123456789abcdef")
	t.Setenv("HUGINN_CHUNK_TTL", "1w")
	t.Setenv("HUGINN_RNS_CONFIG", path)
	done := make(chan error, 1)
	go func() {
		_, err := FromEnvironment()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "HUGINN_RNS_CONFIG") || strings.Contains(err.Error(), path) {
			t.Fatal("expected a configuration error without the path")
		}
	case <-time.After(2 * time.Second):
		// Release a blocked reader if a regression reintroduces the wait.
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("configuration check blocked on a named pipe")
	}
}
