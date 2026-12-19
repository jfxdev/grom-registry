//go:build unix

package config

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Opening a FIFO blocks until a writer attaches, so the token file must be
// rejected before it is opened; otherwise startup would hang silently.
func TestLoadRejectsFIFOTokenFileWithoutBlocking(t *testing.T) {
	setStrictEnvironment(t)
	path := filepath.Join(t.TempDir(), "metrics-token")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("cannot create a FIFO here: %v", err)
	}
	t.Setenv("GROM_METRICS_ENABLED", "true")
	t.Setenv("GROM_METRICS_AUTH_TOKEN_FILE", path)

	result := make(chan error, 1)
	go func() {
		_, err := Load()
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("expected a regular-file error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loading a FIFO token file blocked")
	}
}
