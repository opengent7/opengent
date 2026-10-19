package runtimeagent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type bootstrapRedeemer func(context.Context, string, func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error)

func (f bootstrapRedeemer) RedeemInstance(ctx context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	return f(ctx, token, sign)
}

func bootstrapServer(t *testing.T, id string, beforeSign func(string) error) IdentityConfig {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})))
	tunnelv1.RegisterEnrollmentServiceServer(s, &tunnel.EnrollmentServer{
		CA: ca, CertTTL: time.Hour, Logger: logger,
		Instances: bootstrapRedeemer(func(_ context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
			if err := beforeSign(token); err != nil {
				return "", "", nil, err
			}
			cert, err := sign(id)
			return id, "tgt_test", cert, err
		}),
	})
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return IdentityConfig{InstanceID: id, EnrollAddr: l.Addr().String(), ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(ca.Certificate()), Token: "ogi_already-used", Logger: logger}
}

func TestBootstrapCancellationRetainsTokenForRetry(t *testing.T) {
	const token = "ogi_unused-replacement" //nolint:gosec // G101: fake token accepted only by the in-process test enrollment server.
	cfg := bootstrapServer(t, ids.New(ids.Instance), func(got string) error {
		if got != token {
			return tunnel.ErrInvalidToken
		}
		return nil
	})
	cfg.Dir = t.TempDir()
	path := filepath.Join(cfg.Dir, BootstrapTokenFile)
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := LoadOrEnrollIdentity(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled enrollment: %v", err)
	}
	assertBootstrapToken(t, path+".pending", token)
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := LoadOrEnrollIdentity(ctx, cfg); err != nil {
		t.Fatalf("retry did not use preserved replacement token: %v", err)
	}
	if _, err := loadIdentity(cfg.Dir, cfg.InstanceID); err != nil {
		t.Fatalf("identity not saved before token cleanup: %v", err)
	}
	if _, err := os.Stat(path + ".pending"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("used pending token was not removed: %v", err)
	}
}

func TestBootstrapFailureRetainsClaimedToken(t *testing.T) {
	for _, failure := range []string{"registration-rejected", "identity-save-failed"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			cfg := bootstrapServer(t, ids.New(ids.Instance), func(string) error {
				if failure == "registration-rejected" {
					return tunnel.ErrInvalidToken
				}
				return os.Mkdir(filepath.Join(dir, identityCert), 0o700)
			})
			cfg.Dir = dir
			path := filepath.Join(dir, BootstrapTokenFile)
			if err := os.WriteFile(path, []byte("ogi_preserve"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := LoadOrEnrollIdentity(ctx, cfg); err == nil {
				t.Fatal("expected enrollment/save failure")
			}
			assertBootstrapToken(t, path+".pending", "ogi_preserve")
		})
	}
}

func TestBootstrapReplacementDuringEnrollmentIsNotRemoved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, BootstrapTokenFile)
	cfg := bootstrapServer(t, ids.New(ids.Instance), func(token string) error {
		if token != "ogi_initial" {
			return tunnel.ErrInvalidToken
		}
		// The platform republishes a token while this RPC is in flight.
		return writeFileAtomic(path, []byte("ogi_newer"), 0o600)
	})
	cfg.Dir = dir
	if err := os.WriteFile(path, []byte("ogi_initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := LoadOrEnrollIdentity(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	assertBootstrapToken(t, path, "ogi_newer")
	// Loading an existing identity must not delete an unrelated fresh token either.
	if _, err := LoadOrEnrollIdentity(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	assertBootstrapToken(t, path, "ogi_newer")
}

func TestBootstrapPublicationPreservesUsablePendingToken(t *testing.T) {
	for _, tc := range []struct {
		name, publication, want string
	}{
		{"empty", "", "ogi_pending"},
		{"whitespace", " \n\t", "ogi_pending"},
		{"replacement", "ogi_replacement", "ogi_replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := bootstrapServer(t, ids.New(ids.Instance), func(token string) error {
				if token != tc.want {
					return tunnel.ErrInvalidToken
				}
				return nil
			})
			cfg.Dir = t.TempDir()
			path := filepath.Join(cfg.Dir, BootstrapTokenFile)
			if err := os.WriteFile(path+".pending", []byte("ogi_pending"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writeFileAtomic(path, []byte(tc.publication), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := LoadOrEnrollIdentity(ctx, cfg); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled enrollment: %v", err)
			}
			assertBootstrapToken(t, path+".pending", tc.want)
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := LoadOrEnrollIdentity(ctx, cfg); err != nil {
				t.Fatalf("retry with preserved token: %v", err)
			}
		})
	}
}

func TestBootstrapReadFailureDoesNotUseEnvironmentToken(t *testing.T) {
	for _, name := range []string{BootstrapTokenFile, BootstrapTokenFile + ".pending"} {
		t.Run(name, func(t *testing.T) {
			cfg := IdentityConfig{Dir: t.TempDir(), Token: "ogi_environment", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if err := os.Mkdir(filepath.Join(cfg.Dir, name), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := LoadOrEnrollIdentity(ctx, cfg); err == nil || errors.Is(err, context.Canceled) {
				t.Fatalf("expected file read error before enrollment, got %v", err)
			}
		})
	}
}

func assertBootstrapToken(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path) //nolint:gosec // G304: callers construct this path under t.TempDir(), never from external input.
	if err != nil || string(got) != want {
		t.Fatalf("bootstrap token lost: content=%q err=%v", got, err)
	}
}
