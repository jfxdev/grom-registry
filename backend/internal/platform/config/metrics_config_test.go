package config

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testMetricsToken = "metrics-scrape-token-0123456789abcdef"

// hasTestTokenDigest reports whether the configuration holds the digest of
// testMetricsToken. The plaintext is never kept in the configuration.
func hasTestTokenDigest(metrics MetricsConfig) bool {
	digest := sha256.Sum256([]byte(testMetricsToken))
	return bytes.Equal(metrics.AuthTokenDigest, digest[:])
}

func setStrictEnvironment(t *testing.T) {
	t.Helper()
	setRequiredEnvironment(t)
	t.Setenv("GROM_DEPLOYMENT_PROFILE", "strict")
	t.Setenv("GROM_PUBLIC_URL", "https://registry.example.com")
	t.Setenv("GROM_SECURE_COOKIES", "true")
}

func TestLoadMetricsAreDisabledByDefault(t *testing.T) {
	setStrictEnvironment(t)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.Enabled || cfg.Metrics.Address != "" || cfg.Metrics.AuthTokenDigest != nil || cfg.Metrics.StorageInterval != 0 {
		t.Fatalf("expected metrics to be disabled by default, got %+v", cfg.Metrics)
	}
}

func TestLoadMetricsWithInlineToken(t *testing.T) {
	setStrictEnvironment(t)
	t.Setenv("GROM_METRICS_ENABLED", "true")
	t.Setenv("GROM_METRICS_AUTH_TOKEN", testMetricsToken)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Metrics.Enabled || cfg.Metrics.Address != ":9464" || !hasTestTokenDigest(cfg.Metrics) ||
		cfg.Metrics.StorageInterval != 15*time.Minute {
		t.Fatalf("unexpected metrics configuration: enabled=%t address=%q tokenSet=%t",
			cfg.Metrics.Enabled, cfg.Metrics.Address, cfg.Metrics.AuthTokenDigest != nil)
	}
}

func TestLoadMetricsStorageInterval(t *testing.T) {
	setRequiredEnvironment(t)
	t.Setenv("GROM_METRICS_ENABLED", "true")
	t.Setenv("GROM_METRICS_STORAGE_INTERVAL", "2h")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.StorageInterval != 2*time.Hour {
		t.Fatalf("expected a two-hour storage interval, got %s", cfg.Metrics.StorageInterval)
	}
}

func TestLoadMetricsTokenFromFile(t *testing.T) {
	for name, content := range map[string]string{
		"plain":         testMetricsToken,
		"trailing LF":   testMetricsToken + "\n",
		"trailing CRLF": testMetricsToken + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			setStrictEnvironment(t)
			path := filepath.Join(t.TempDir(), "metrics-token")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GROM_METRICS_ENABLED", "true")
			t.Setenv("GROM_METRICS_ADDRESS", "127.0.0.1:9100")
			t.Setenv("GROM_METRICS_AUTH_TOKEN_FILE", path)

			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if !hasTestTokenDigest(cfg.Metrics) || cfg.Metrics.Address != "127.0.0.1:9100" {
				t.Fatalf("unexpected metrics configuration: address=%q tokenMatches=%t",
					cfg.Metrics.Address, hasTestTokenDigest(cfg.Metrics))
			}
		})
	}
}

func TestLoadMetricsWithoutTokenOutsideStrictProfile(t *testing.T) {
	setRequiredEnvironment(t)
	t.Setenv("GROM_METRICS_ENABLED", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Metrics.Enabled || cfg.Metrics.AuthTokenDigest != nil {
		t.Fatalf("expected unauthenticated development metrics, got enabled=%t", cfg.Metrics.Enabled)
	}
}

func TestLoadRejectsInvalidMetricsConfiguration(t *testing.T) {
	directory := t.TempDir()
	emptyFile := filepath.Join(directory, "empty")
	if err := os.WriteFile(emptyFile, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(directory, "short")
	if err := os.WriteFile(secretFile, []byte("short-secret-value"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		strict    bool
		env       map[string]string
		wantError string
	}{
		{name: "malformed enabled flag", env: map[string]string{"GROM_METRICS_ENABLED": "yes"}, wantError: "must be true or false"},
		{name: "address while disabled", env: map[string]string{"GROM_METRICS_ADDRESS": ":9464"}, wantError: "GROM_METRICS_ENABLED=true is required"},
		{name: "token while disabled", env: map[string]string{"GROM_METRICS_AUTH_TOKEN": testMetricsToken}, wantError: "GROM_METRICS_ENABLED=true is required"},
		{name: "token file while disabled", env: map[string]string{"GROM_METRICS_AUTH_TOKEN_FILE": secretFile}, wantError: "GROM_METRICS_ENABLED=true is required"},
		{name: "strict without token", strict: true, env: map[string]string{"GROM_METRICS_ENABLED": "true"}, wantError: "strict profile requires GROM_METRICS_AUTH_TOKEN"},
		{name: "address without port", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_ADDRESS": "127.0.0.1"}, wantError: "GROM_METRICS_ADDRESS must be host:port"},
		{name: "address port out of range", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_ADDRESS": ":70000"}, wantError: "GROM_METRICS_ADDRESS must be host:port"},
		{name: "same port as public listener", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_ADDRESS": "127.0.0.1:8080"}, wantError: "different port"},
		{name: "both token sources", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN": testMetricsToken, "GROM_METRICS_AUTH_TOKEN_FILE": secretFile}, wantError: "only one of"},
		{name: "short token", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN": "short"}, wantError: "between 32 and 4096"},
		{name: "token with whitespace", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN": "metrics scrape token 0123456789abcdef"}, wantError: "visible ASCII"},
		{name: "missing token file", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN_FILE": filepath.Join(directory, "missing")}, wantError: "could not be opened"},
		{name: "directory token file", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN_FILE": directory}, wantError: "regular file"},
		{name: "empty token file", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN_FILE": emptyFile}, wantError: "must not be empty"},
		{name: "short token file", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN_FILE": secretFile}, wantError: "between 32 and 4096"},
		{name: "storage interval while disabled", env: map[string]string{"GROM_METRICS_STORAGE_INTERVAL": "1h"}, wantError: "GROM_METRICS_ENABLED=true is required"},
		{name: "storage interval too short", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_STORAGE_INTERVAL": "30s"}, wantError: "at least 1m0s"},
		{name: "malformed storage interval", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_STORAGE_INTERVAL": "often"}, wantError: "GROM_METRICS_STORAGE_INTERVAL must be"},
		{name: "oversized token", env: map[string]string{"GROM_METRICS_ENABLED": "true", "GROM_METRICS_AUTH_TOKEN": strings.Repeat("a", 4097)}, wantError: "between 32 and 4096"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.strict {
				setStrictEnvironment(t)
			} else {
				setRequiredEnvironment(t)
			}
			for key, value := range test.env {
				t.Setenv(key, value)
			}

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("expected error containing %q, got %v", test.wantError, err)
			}
			if strings.Contains(err.Error(), "short-secret-value") || strings.Contains(err.Error(), testMetricsToken) {
				t.Fatalf("configuration error disclosed the token: %v", err)
			}
		})
	}
}
