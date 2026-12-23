package app

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxUpload        = 10 << 20
	defaultMaxExtracted     = 50 << 20
	defaultMaxFiles         = 100
	defaultUploadsPerMinute = 5
	defaultMaxConcurrent    = 2
	defaultExpiry           = 24 * time.Hour
	defaultMaxExpiry        = 7 * 24 * time.Hour
	defaultCleanupInterval  = time.Minute
)

type Config struct {
	ListenAddr        string
	DataDir           string
	PublicBaseURL     string
	UploadToken       string
	MaxUpload         int64
	MaxExtracted      int64
	MaxFiles          int
	UploadsPerMinute  int
	MaxConcurrent     int
	TrustProxyHeaders bool
	DefaultExpiry     time.Duration
	MaxExpiry         time.Duration
	CleanupInterval   time.Duration
	TelemetryEnabled  bool
	TelemetryEndpoint string
}

func ConfigFromEnv() (Config, error) {
	c := Config{
		ListenAddr:        env("SEOL_LISTEN_ADDR", ":8080"),
		DataDir:           env("SEOL_DATA_DIR", "./data"),
		PublicBaseURL:     strings.TrimRight(env("SEOL_PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		UploadToken:       os.Getenv("SEOL_TOKEN"),
		CleanupInterval:   defaultCleanupInterval,
		TelemetryEndpoint: os.Getenv("SEOL_TELEMETRY_ENDPOINT"),
	}
	var err error
	if c.TelemetryEnabled, err = envBool("SEOL_TELEMETRY_ENABLED", false); err != nil {
		return Config{}, err
	}
	if c.MaxUpload, err = envInt64("SEOL_MAX_UPLOAD_BYTES", defaultMaxUpload); err != nil {
		return Config{}, err
	}
	if c.MaxExtracted, err = envInt64("SEOL_MAX_EXTRACTED_BYTES", defaultMaxExtracted); err != nil {
		return Config{}, err
	}
	maxFiles, err := envInt64("SEOL_MAX_FILES", defaultMaxFiles)
	if err != nil {
		return Config{}, err
	}
	uploadsPerMinute, err := envInt64("SEOL_UPLOADS_PER_MINUTE", defaultUploadsPerMinute)
	if err != nil {
		return Config{}, err
	}
	maxConcurrent, err := envInt64("SEOL_MAX_CONCURRENT_UPLOADS", defaultMaxConcurrent)
	if err != nil {
		return Config{}, err
	}
	c.MaxFiles = int(maxFiles)
	c.UploadsPerMinute = int(uploadsPerMinute)
	c.MaxConcurrent = int(maxConcurrent)
	if c.TrustProxyHeaders, err = envBool("SEOL_TRUST_PROXY_HEADERS", false); err != nil {
		return Config{}, err
	}
	if c.DefaultExpiry, err = parseExpiry(env("SEOL_DEFAULT_EXPIRY", formatExpiry(defaultExpiry))); err != nil {
		return Config{}, fmt.Errorf("SEOL_DEFAULT_EXPIRY: %w", err)
	}
	if c.MaxExpiry, err = parseExpiry(env("SEOL_MAX_EXPIRY", formatExpiry(defaultMaxExpiry))); err != nil {
		return Config{}, fmt.Errorf("SEOL_MAX_EXPIRY: %w", err)
	}
	if c.UploadToken == "" {
		return Config{}, errors.New("SEOL_TOKEN is required")
	}
	if len(c.UploadToken) < 32 {
		return Config{}, errors.New("SEOL_TOKEN must be at least 32 characters")
	}
	if err := validateConfig(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envInt64(name string, fallback int64) (int64, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: use an integer", name)
	}
	return parsed, nil
}

func envBool(name string, fallback bool) (bool, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s: use true or false", name)
	}
	return parsed, nil
}

func configWithDefaults(cfg Config) Config {
	if cfg.MaxUpload == 0 {
		cfg.MaxUpload = defaultMaxUpload
	}
	if cfg.MaxExtracted == 0 {
		cfg.MaxExtracted = defaultMaxExtracted
	}
	if cfg.MaxFiles == 0 {
		cfg.MaxFiles = defaultMaxFiles
	}
	if cfg.UploadsPerMinute == 0 {
		cfg.UploadsPerMinute = defaultUploadsPerMinute
	}
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = defaultMaxConcurrent
	}
	// preserve explicit unlimited expiry when defaulting an unset value
	if cfg.DefaultExpiry == 0 {
		cfg.DefaultExpiry = defaultExpiry
	}
	if cfg.MaxExpiry == 0 {
		cfg.MaxExpiry = defaultMaxExpiry
	}
	if cfg.CleanupInterval == 0 {
		cfg.CleanupInterval = defaultCleanupInterval
	}
	return cfg
}

func validateConfig(cfg Config) error {
	if err := validateTelemetryConfig(cfg); err != nil {
		return err
	}
	if cfg.UploadToken == "" {
		return errors.New("an upload token is required")
	}
	if cfg.MaxUpload <= 0 || cfg.MaxExtracted <= 0 || cfg.MaxFiles <= 0 || cfg.UploadsPerMinute <= 0 || cfg.MaxConcurrent <= 0 {
		return errors.New("upload limits must be positive")
	}
	if cfg.MaxExpiry != expiryUnlimited && cfg.MaxExpiry <= 0 {
		return errors.New("maximum expiry must be positive or never")
	}
	if cfg.DefaultExpiry == expiryUnlimited {
		if cfg.MaxExpiry != expiryUnlimited {
			return errors.New("default expiry of never requires a maximum expiry of never")
		}
		return nil
	}
	if cfg.DefaultExpiry <= 0 {
		return errors.New("default expiry must be positive or never")
	}
	if cfg.MaxExpiry != expiryUnlimited && cfg.DefaultExpiry > cfg.MaxExpiry {
		return errors.New("default expiry must not exceed maximum expiry")
	}
	return nil
}
