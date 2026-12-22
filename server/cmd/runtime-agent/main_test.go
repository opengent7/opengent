package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestAgentProxyFollowsEgressMode(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cfg            config.RuntimeAgentEntrypoint
		proxy, objects string
		platform       bool
	}{
		{"node target", config.RuntimeAgentEntrypoint{}, "", "", false},
		{"tunnel", config.RuntimeAgentEntrypoint{InstanceTunnel: true}, "http://127.0.0.1:3128", "http://127.0.0.1:3128", false},
		{"tunnel explicit", config.RuntimeAgentEntrypoint{InstanceTunnel: true, EgressMode: "tunnel"}, "http://127.0.0.1:3128", "http://127.0.0.1:3128", false},
		{"platform", config.RuntimeAgentEntrypoint{InstanceTunnel: true, EgressMode: "platform"}, "", "http://127.0.0.1:3128", true},
		{"platform without a tunnel is ignored", config.RuntimeAgentEntrypoint{EgressMode: "platform"}, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentProxy(tc.cfg); got != tc.proxy {
				t.Errorf("agent proxy = %q, want %q", got, tc.proxy)
			}
			if got := connectEntryProxy(tc.cfg.InstanceTunnel, tc.cfg.EgressProxy); got != tc.objects {
				t.Errorf("object proxy = %q, want %q", got, tc.objects)
			}
			if got := platformEgress(tc.cfg); got != tc.platform {
				t.Errorf("platform egress = %v", got)
			}
		})
	}
}

func TestShouldRunIdentityAndFileDeliveryPolling(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cfg      config.RuntimeAgentEntrypoint
		wantRun  bool
		wantFile bool
	}{
		{"empty", config.RuntimeAgentEntrypoint{}, false, false},
		{"file delivery without enroll", config.RuntimeAgentEntrypoint{TunnelTokenDelivery: "file"}, false, true},
		{"env token", config.RuntimeAgentEntrypoint{TunnelToken: "tok", TunnelEnroll: "hub:7443"}, true, false},
		{"file delivery explicit", config.RuntimeAgentEntrypoint{TunnelTokenDelivery: "file", TunnelEnroll: "hub:7443"}, true, true},
		{"enroll without token", config.RuntimeAgentEntrypoint{TunnelEnroll: "hub:7443"}, true, true},
		{"instance tunnel", config.RuntimeAgentEntrypoint{InstanceTunnel: true}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldRunIdentity(tc.cfg); got != tc.wantRun {
				t.Fatalf("shouldRunIdentity = %v, want %v", got, tc.wantRun)
			}
			if got := isFileTokenDelivery(tc.cfg); got != tc.wantFile {
				t.Fatalf("isFileTokenDelivery = %v, want %v", got, tc.wantFile)
			}
		})
	}

	dir := t.TempDir()
	pendingPath := filepath.Join(dir, runtimeagent.BootstrapTokenFile+".pending")
	if err := os.WriteFile(pendingPath, []byte("stale-rejected"), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var attempts atomic.Int32
	var enrolledCount atomic.Int32
	var clearedCount atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runner := &identityLifecycleRunner{
		cfg: config.RuntimeAgentEntrypoint{
			IdentityDir:         dir,
			TunnelEnroll:        "hub:7443",
			TunnelTokenDelivery: "file",
		},
		logger: logger,
		setIdentity: func(id *runtimeagent.Identity) {
			if id == nil {
				clearedCount.Add(1)
			} else {
				enrolledCount.Add(1)
			}
		},
		loadOrEnroll: func(context.Context, runtimeagent.IdentityConfig) (*runtimeagent.Identity, error) {
			n := attempts.Add(1)
			if n == 1 {
				return nil, errors.New("instance bootstrap token rejected: permission denied")
			}
			if n == 2 {
				if !needsTokenPresent(dir) {
					t.Error("expected .needs-token to be created before second poll")
				}
				if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
					t.Error("expected rejected bootstrap-token.pending to be removed")
				}
				return &runtimeagent.Identity{}, nil
			}
			if n == 3 {
				cancel()
				return &runtimeagent.Identity{}, nil
			}
			return nil, context.Canceled
		},
		now:           func() time.Time { return time.Now() },
		pollInitial:   5 * time.Millisecond,
		pollMax:       10 * time.Millisecond,
		watchInterval: 5 * time.Millisecond,
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.run(ctx)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("identity polling loop did not cycle through enroll and re-enroll")
	}

	if attempts.Load() < 3 {
		t.Fatalf("expected continuous polling across initial miss and expired re-enroll, got %d attempts", attempts.Load())
	}
	if enrolledCount.Load() < 2 {
		t.Fatalf("expected at least 2 enrollments, got %d", enrolledCount.Load())
	}
	if clearedCount.Load() < 1 {
		t.Fatalf("expected expired identity to be cleared before re-enroll, got %d", clearedCount.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, identityNeedsTokenFile)); !os.IsNotExist(err) {
		t.Fatalf("expected .needs-token removed after successful enroll, err=%v", err)
	}
}
