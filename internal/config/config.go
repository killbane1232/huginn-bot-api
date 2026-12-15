package config

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	Address     string
	Token       string
	LibraryPath string
	Username    string
	MuninnAddr  string
	RNSConfig   string
	Database    string
	ChunkTTL    string
	UploadDir   string
}

func FromEnvironment() (Config, error) {
	config := Config{
		Address:     value("BOT_API_ADDR", ":8081"),
		Token:       os.Getenv("BOT_API_TOKEN"),
		LibraryPath: value("HUGINN_CORE_LIBRARY", filepath.Join("build", "libhuginn_messenger.so")),
		Username:    os.Getenv("HUGINN_USERNAME"),
		MuninnAddr:  os.Getenv("MUNINN_ADDR"),
		RNSConfig:   os.Getenv("HUGINN_RNS_CONFIG"),
		Database:    value("HUGINN_DB_PATH", filepath.Join("data", "huginn.db")),
		ChunkTTL:    value("HUGINN_CHUNK_TTL", "1w"),
		UploadDir:   value("BOT_API_UPLOAD_DIR", filepath.Join("data", "uploads")),
	}
	if config.Token == "" {
		return Config{}, errors.New("BOT_API_TOKEN is required")
	}
	if config.Username == "" {
		return Config{}, errors.New("HUGINN_USERNAME is required")
	}
	if !ValidChunkTTL(config.ChunkTTL) {
		return Config{}, errors.New("HUGINN_CHUNK_TTL must be 1d, 1w or 1m")
	}
	address, err := MuninnAddress(config.MuninnAddr)
	if err != nil {
		return Config{}, err
	}
	config.MuninnAddr = address
	if config.RNSConfig == "" {
		config.RNSConfig = filepath.Join(filepath.Dir(config.Database), "rns", "config")
	}
	// Opening a FIFO for reading could block startup before file.Stat runs.
	info, err := os.Stat(config.RNSConfig)
	if err != nil || !info.Mode().IsRegular() {
		return Config{}, errors.New("HUGINN_RNS_CONFIG must name a regular RNS configuration file")
	}
	file, err := os.Open(config.RNSConfig)
	if err != nil {
		return Config{}, errors.New("HUGINN_RNS_CONFIG must name a readable RNS configuration file")
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return Config{}, errors.New("HUGINN_RNS_CONFIG must name a regular RNS configuration file")
	}
	return config, nil
}

// MuninnAddress canonicalizes the destination used by both the daemon and the native adapter.
func MuninnAddress(raw string) (string, error) {
	const prefix = "rns://"
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return "", errors.New("MUNINN_ADDR is required")
	}
	destination, ok := strings.CutPrefix(raw, prefix)
	if ok && len(destination) == 32 {
		if _, err := hex.DecodeString(destination); err == nil {
			return raw, nil
		}
	}
	return "", errors.New("MUNINN_ADDR must be rns:// followed by a 32-digit hexadecimal destination hash")
}

// ValidChunkTTL matches the core's supported, case-insensitive duration presets.
func ValidChunkTTL(raw string) bool {
	switch strings.ToLower(raw) {
	case "1d", "1w", "1m":
		return true
	}
	return false
}

func value(name, fallback string) string {
	if result := os.Getenv(name); result != "" {
		return result
	}
	return fallback
}
