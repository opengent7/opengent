package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestWaitServerShutdownDrainsBeforeStoppingWorkers(t *testing.T) {
	for _, name := range []string{"http failure", "enrollment failure", "context cancellation"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancelRun := context.WithCancel(t.Context())
			defer cancelRun()
			started := make(chan struct{})
			finished := make(chan struct{})
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(started)
				<-release
				w.WriteHeader(http.StatusNoContent)
				close(finished)
			}))
			defer srv.Close()
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			requestDone := make(chan error, 1)
			go func() {
				resp, err := srv.Client().Get(srv.URL)
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusNoContent {
						err = errors.New("unexpected HTTP status")
					}
				}
				requestDone <- err
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("request did not reach handler")
			}

			httpErr := make(chan error, 1)
			enrollErr := make(chan error, 1)
			failure := errors.New("listener failed")
			switch name {
			case "http failure":
				httpErr <- failure
			case "enrollment failure":
				enrollErr <- failure
			case "context cancellation":
				cancelRun()
			}
			wantCanceled := name == "context cancellation"
			draining := make(chan struct{})
			srv.Config.RegisterOnShutdown(func() { close(draining) })
			stopped := make(chan error, 1)
			stopWorkers := func(stopCtx context.Context) error {
				var err error
				select {
				case <-finished:
				default:
					err = errors.New("workers stopped before HTTP request drained")
				}
				if (ctx.Err() != nil) != wantCanceled {
					err = errors.Join(err, errors.New("worker run context canceled before graceful stop"))
				}
				stopped <- errors.Join(err, stopCtx.Err())
				return nil
			}
			done := make(chan error, 1)
			go func() {
				defer cancelRun()
				done <- waitServerShutdown(ctx, srv.Config, time.Second, stopWorkers, httpErr, enrollErr, quietLogger)
			}()
			select {
			case <-draining:
			case <-time.After(time.Second):
				t.Fatal("HTTP shutdown did not begin")
			}
			if (ctx.Err() != nil) != wantCanceled {
				t.Fatal("worker run context canceled before HTTP drain completed")
			}
			select {
			case <-stopped:
				t.Fatal("workers stopped while HTTP request was active")
			default:
			}
			close(release)
			select {
			case err := <-done:
				if wantCanceled {
					if err != nil {
						t.Fatalf("normal shutdown: %v", err)
					}
				} else if !errors.Is(err, failure) || !strings.Contains(err.Error(), strings.TrimSuffix(name, " failure")) {
					t.Fatalf("shutdown error = %v, want wrapped %s", err, name)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("shutdown did not finish")
			}
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-requestDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("HTTP request did not complete")
			}
		})
	}
}

func TestServeLifecycleMetricsExposesRegisteredHistograms(t *testing.T) {
	m := lifecycle.NewStartupMetrics()
	m.ObserveConfigureStep("scrub", 0)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	stop, err := serveLifecycleMetrics(m, addr, quietLogger)
	if err != nil {
		t.Fatalf("serveLifecycleMetrics: %v", err)
	}
	defer stop()

	resp, err := http.Get("http://" + addr + "/metrics") //nolint:gosec,noctx // local test listener
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `opengent_lifecycle_configure_step_duration_seconds_count{step="scrub"} 1`) {
		t.Fatalf("expected lifecycle histogram in /metrics output, got:\n%s", body)
	}
}

func TestGatewayModelSourceACPFailureAndRetry(t *testing.T) {
	failure := errors.New("failed ACP transaction")
	source := func(context.Context, sqlc.AgentInstance, lifecycle.ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
		return runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{{Gateway: adapter.GatewayChat, Type: "openai"}}}, true, nil
	}
	var resolveErr error
	var agents []adapter.ACPAgent
	models := gatewayModelSource(source, func(_ context.Context, _ sqlc.AgentInstance, cfg runtimeagent.ConfigRequest) ([]adapter.ACPAgent, error) {
		if !cfg.ModelGatewayOnly || len(cfg.ModelProviders) != 1 {
			t.Fatal("missing gateway routes")
		}
		return agents, resolveErr
	})
	opts := lifecycle.ConfigOptions{ProviderHotReload: true}
	agents = []adapter.ACPAgent{{Key: "qwen-code"}}
	first, ok, err := models(t.Context(), sqlc.AgentInstance{}, opts)
	if err != nil || !ok || !first.ACPAgentsSet || len(first.ACPAgents) != 1 {
		t.Fatal("initial ACP not delivered")
	}
	agents, resolveErr = nil, failure
	failed, ok, err := models(t.Context(), sqlc.AgentInstance{}, opts)
	if !errors.Is(err, failure) || ok || len(failed.ModelProviders) > 0 {
		t.Fatal("partial result after ACP failure")
	}
	resolveErr = nil
	retry, ok, err := models(t.Context(), sqlc.AgentInstance{}, opts)
	if err != nil || !ok || !retry.ACPAgentsSet || len(retry.ACPAgents) != 0 {
		t.Fatal("retry did not explicitly revoke ACP")
	}
}
