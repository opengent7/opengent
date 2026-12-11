package apppki

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestLoadCAFilesCleansTemporaryCertificateOnKeyFailure(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "missing", "ca.key")
	_, err := LoadCAFiles(config.Tunnel{CACertFile: certPath, CAKeyFile: keyPath}, true,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("expected CA generation to fail when key directory is missing")
	}
	if _, err := os.Stat(certPath); !os.IsNotExist(err) {
		t.Fatalf("certificate should be cleaned up after key installation failure: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary CA files remain after failure: %v", entries)
	}
}
