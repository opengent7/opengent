//go:build integration

package test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
)

type delayedEgressDriver struct {
	*platformEgressDriver
	instance        string
	started         chan struct{}
	resume          chan struct{}
	lateErr         error
	unavailableOnce bool
	lock            sync.Mutex
	writes          []string
	revisions       []int64
}

func (d *delayedEgressDriver) Check(_ context.Context, target sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: target.APIKey != ""}
}

func (d *delayedEgressDriver) ReapplyTunnelEgress(ctx context.Context, target sandbox.Target, inst provider.Instance, addrs []string) error {
	if inst.ID != d.instance {
		return sandbox.ErrNoRunningSandbox
	}
	d.lock.Lock()
	first := len(d.revisions) == 0
	d.revisions = append(d.revisions, target.ConfigurationRevision)
	d.lock.Unlock()
	if first {
		close(d.started)
		select {
		case <-d.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	d.lock.Lock()
	defer d.lock.Unlock()
	mode := "tunnel"
	if slices.Contains(addrs, relayEntry.EnrollAddr) {
		mode = "relay"
	}
	if target.APIKey == "rotated-fixture" {
		mode = "rotated"
	}
	d.writes = append(d.writes, mode)
	if first {
		return d.lateErr
	}
	return nil
}

func (d *delayedEgressDriver) ApplyEgress(_ context.Context, _ sandbox.Target, inst provider.Instance, policy provider.NativeEgress) error {
	if inst.ID != d.instance || policy.Minimal || !slices.Contains(policy.AllowDomains, "github.com") {
		return errors.New("wrong instance or policy")
	}
	d.lock.Lock()
	defer d.lock.Unlock()
	if d.unavailableOnce {
		d.unavailableOnce = false
		return sandbox.ErrNoRunningSandbox
	}
	d.writes = append(d.writes, "platform")
	return nil
}

func (d *delayedEgressDriver) RefreshPlatformPins(ctx context.Context, target sandbox.Target, inst provider.Instance, addrs []string, check func(context.Context) error) error {
	if err := check(ctx); err != nil {
		return err
	}
	if inst.ID != d.instance || target.EgressMode != provider.EgressPlatform || !slices.Contains(addrs, relayEntry.EnrollAddr) {
		return errors.New("incorrect pin refresh")
	}
	d.lock.Lock()
	defer d.lock.Unlock()
	d.writes = append(d.writes, "relay-pins")
	return nil
}

func TestSandboxEgressReapplyRevision(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		cfg.Tunnel.RelayEntry = relayEntry
		cfg.Secrets.MasterKey = base64.StdEncoding.EncodeToString(key)
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	expect(t, c.do(http.MethodPatch, "/plans/pln_default", map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/pln_default", map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})
	expect(t, c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"egress_reapply_on_startup": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/platform/sandbox-instance-settings", map[string]any{"egress_reapply_on_startup": false}, bearer(w.super))
	})
	d := &delayedEgressDriver{platformEgressDriver: newPlatformEgressDriver(t, nil)}
	built.Lifecycle.Sandboxes.ReplaceFixtureDriver("e2b", d)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"e2b": d})
	for _, tc := range []struct {
		name, trigger, change string
		lateErr               error
		want                  []string
	}{
		{"manual-mode", "manual", "platform", nil, []string{"platform", "tunnel", "platform"}},
		{"startup-mode", "startup", "platform", context.DeadlineExceeded, []string{"platform", "tunnel", "platform"}},
		{"manual-aba", "manual", "aba", nil, []string{"tunnel", "tunnel"}},
		{"startup-rotation", "startup", "rotate", nil, []string{"tunnel", "rotated"}},
		{"manual-mode-entry", "manual", "mode-entry", nil, []string{"platform", "tunnel", "platform", "relay-pins"}},
		{"manual-entry", "manual", "entry", nil, []string{"tunnel", "relay"}},
		{"startup-stop", "startup", "stop", nil, []string{"tunnel"}},
		{"startup-unavailable", "startup", "unavailable", nil, []string{"platform", "tunnel", "platform"}},
		{"manual-busy", "manual", "busy", nil, []string{"platform", "tunnel", "platform"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.started, d.resume = make(chan struct{}), make(chan struct{})
			d.lateErr, d.unavailableOnce = tc.lateErr, false
			d.writes, d.revisions = nil, nil
			r := c.do(http.MethodPost, "/targets", map[string]any{"name": tc.name, "type": "sandbox", "sandbox": map[string]any{
				"driver": "e2b", "hosting": "saas", "endpoint": "https://api.e2b.dev", "max_concurrency": 2, "region": "us-west", "data_processor": "E2B Inc.", "acknowledge_data_processing": true,
			}}, bearer(w.adminA), h)
			expect(t, r, http.StatusCreated, "")
			target := r.str("id")
			rotate := func(key string) {
				expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": key}, bearer(w.adminA), h), http.StatusOK, "")
			}
			rotate("good-key")
			id := insertHibernatedInstance(t, &lifecyclePlatform{c: c, w: w}, target)
			d.instance = id
			if _, err := platformExec(`UPDATE agent_instances SET state='running', desired_state='running', actual_state='running' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			var reply response
			go func() {
				if tc.trigger == "startup" {
					done <- built.Targets.ReapplyEgressOnStartup(t.Context())
					return
				}
				reply = c.do(http.MethodPost, "/targets/"+target+":reapply-egress", nil, bearer(w.adminA), h)
				done <- nil
			}()
			release := sync.OnceFunc(func() { close(d.resume) })
			defer release()
			select {
			case <-d.started:
			case err := <-done:
				t.Fatalf("no driver call, err=%v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("no driver call")
			}
			setMode := func(mode string) {
				expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"egress_mode": mode, "acknowledge_egress_losses": true}, bearer(w.adminA), h), http.StatusOK, "")
			}
			switch tc.change {
			case "platform", "busy", "unavailable", "mode-entry":
				if tc.change == "mode-entry" {
					if _, err := platformExec(`UPDATE agent_instances SET platform_entry='relay' WHERE id=$1`, id); err != nil {
						t.Fatal(err)
					}
				}
				setMode("platform")
				if retry, err := built.Egress.SyncPlatformEgressInstance(t.Context(), w.tenantA, id, time.Now(), false); err != nil || retry != 0 {
					t.Fatalf("concurrent sync retry=%v err=%v", retry, err)
				}
				if tc.change == "unavailable" {
					d.lock.Lock()
					d.unavailableOnce = true
					d.lock.Unlock()
				}
				if tc.change == "busy" {
					if _, err := platformExec(`UPDATE instance_platform_egress SET lease_owner='another-worker',lease_until=now()+interval '60 seconds' WHERE instance_id=$1`, id); err != nil {
						t.Fatal(err)
					}
				}
			case "entry":
				if _, err := platformExec(`UPDATE agent_instances SET platform_entry='relay' WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			case "stop":
				if _, err := platformExec(`UPDATE agent_instances SET state='hibernated',desired_state='hibernated',actual_state='hibernated' WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			case "aba":
				setMode("platform")
				setMode("tunnel")
			case "rotate":
				rotate("rotated-fixture")
			}
			release()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("reapply blocked")
			}
			if tc.trigger == "manual" {
				expect(t, reply, http.StatusOK, "")
				if status := reply.body["items"].([]any)[0].(map[string]any)["status"]; status != "failed" {
					t.Errorf("stale status=%v", status)
				}
			}
			var applied, failed int
			var repair string
			if err := platformRow(`SELECT jsonb_array_length(params_digest->'applied_instance_ids'), (params_digest->'counts'->>'failed')::int,
                coalesce(params_digest->'reconciliation'->>$3,'') FROM audit_logs
                WHERE action='reapplyTargetSandboxEgress' AND resource_id=$1 AND params_digest->>'trigger'=$2
                ORDER BY created_at DESC LIMIT 1`, target, tc.trigger, id).Scan(&applied, &failed, &repair); err != nil {
				t.Fatal(err)
			}
			if applied != 0 || failed != 1 {
				t.Errorf("stale audit applied=%d failed=%d", applied, failed)
			}
			wantRepair := "tunnel"
			switch tc.change {
			case "stop":
				wantRepair = ""
			case "platform", "mode-entry":
				wantRepair = "synced"
			case "busy", "unavailable":
				wantRepair = "pending"
				assertCount(t, `SELECT count(*) FROM instance_platform_egress WHERE instance_id=$1 AND pending_digest<>''`, id, 1)
				if _, err := platformExec(`UPDATE instance_platform_egress SET lease_owner=NULL,lease_until=NULL WHERE instance_id=$1`, id); err != nil {
					t.Fatal(err)
				}
				if retry, err := built.Egress.SyncPlatformEgressInstance(t.Context(), w.tenantA, id, time.Now(), false); retry != 0 || err != nil {
					t.Fatalf("next sync retry=%v err=%v", retry, err)
				}
			}
			if repair != wantRepair {
				t.Errorf("audit reconciliation=%q want=%q", repair, wantRepair)
			}
			d.lock.Lock()
			defer d.lock.Unlock()
			if !slices.Equal(d.writes, tc.want) {
				t.Errorf("writes=%v want=%v", d.writes, tc.want)
			}
			if len(d.revisions) == 2 {
				var revision int64
				if err := platformRow(`SELECT configuration_revision FROM target_sandbox_configs WHERE target_id=$1`, target).Scan(&revision); err != nil {
					t.Fatal(err)
				}
				if d.revisions[1] != revision || (tc.change != "entry" && d.revisions[1] <= d.revisions[0]) {
					t.Errorf("revisions %v, current %d", d.revisions, revision)
				}
			}
		})
	}
}
