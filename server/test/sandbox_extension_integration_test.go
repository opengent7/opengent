//go:build integration

package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	acmeKey          = "acme-v2"
	acmeEndpoint     = "https://acme.test"
	acmeFirst        = "test-acme-first-1111"
	acmeRotated      = "test-acme-rotated-2222"
	acmeSecondTenant = "test-acme-other-3333"
	acmeSettings     = "/platform/sandbox-driver-settings"
)

type acmePlatform struct {
	*fakeSandboxPlatform
	tenantA, tenantB string
	pauseNextCheck   chan chan struct{}
}

func (d *acmePlatform) Descriptor() domain.SandboxDriverDescriptor {
	return domain.SandboxDriverDescriptor{
		Driver: acmeKey, DisplayName: "Acme v2", Hostings: []string{domain.SandboxSelfHosted},
		DefaultEgressModes: []string{provider.EgressTunnel}, AllowsClusterEgress: true,
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, UserIsolation: true,
		OptionSpecs: []domain.SandboxDriverOptionSpec{
			{Key: "workspace", Label: "Workspace", Storage: domain.SandboxOptionStorageExtraOptions, Format: "identifier", MaxLength: 20, Required: true, Addressing: true},
			{Key: "zone", Label: "Zone", Storage: domain.SandboxOptionStorageExtraOptions, Format: "identifier", MaxLength: 12, Addressing: true},
			{Key: "pool", Label: "Pool", Storage: domain.SandboxOptionStorageExtraOptions, Format: "identifier", MaxLength: 12, Addressing: true},
		},
	}
}

func (d *acmePlatform) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Hosting: provider.HostingSelfHosted,
		Access: provider.AccessInstanceTunnel, Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, UserIsolation: true,
	}
}

func (d *acmePlatform) Limits(target sandbox.Target) provider.ResourceLimits {
	if target.ID != "" && target.ExtraOptions["workspace"] != "shared" {
		return provider.ResourceLimits{MaxCPUMillis: 1}
	}
	return provider.ResourceLimits{MaxCPUMillis: 8000, MaxMemoryBytes: 32 << 30, MaxDiskBytes: 256 << 30}
}

func (d *acmePlatform) IsStopped(_ context.Context, _ sandbox.Target, inst provider.Instance) (bool, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.running[inst.ID] == nil, d.dirs[inst.ID] != "", nil
}

func (d *acmePlatform) Check(ctx context.Context, target sandbox.Target) provider.SandboxCheck {
	d.mu.Lock()
	d.calls["check"]++
	if target.Endpoint != acmeEndpoint {
		d.calls["other-endpoint"]++
	}
	if target.ExtraOptions["zone"] == "west" {
		d.calls["west"]++
	}
	gate := d.pauseNextCheck
	d.pauseNextCheck = nil
	d.mu.Unlock()
	if gate != nil {
		release := make(chan struct{})
		gate <- release
		select {
		case <-release:
		case <-ctx.Done():
			return provider.SandboxCheck{Error: "check cancelled"}
		}
	}
	valid := target.Driver == acmeKey && target.Hosting == domain.SandboxSelfHosted && target.ExtraOptions["workspace"] == "shared" && len(target.Options) == 0
	authorized := target.TenantID == d.tenantA && (target.APIKey == acmeFirst || target.APIKey == acmeRotated) || target.TenantID == d.tenantB && target.APIKey == acmeSecondTenant
	return provider.SandboxCheck{Reachable: true, Authorized: valid && authorized}
}

func (d *acmePlatform) Ensure(ctx context.Context, target sandbox.Target, r provider.EnsureRequest) error {
	if target.ID != r.Instance.TargetID || target.TenantID != r.Instance.TenantID || target.TenantID != d.tenantA || target.Driver != acmeKey ||
		target.APIKey != acmeRotated || target.Endpoint != acmeEndpoint || target.ExtraOptions["workspace"] != "shared" || !target.ClusterEgress {
		return errors.New("wrong tenant, target, extension options or credential generation")
	}
	target.APIKey = "good-key"
	return d.fakeSandboxPlatform.Ensure(ctx, target, r)
}

func (d *acmePlatform) Delete(ctx context.Context, target sandbox.Target, r provider.DeleteRequest) error {
	if target.ID != r.Instance.TargetID || target.TenantID != r.Instance.TenantID || target.APIKey != acmeRotated || r.KeepData {
		return errors.New("unexpected deletion scope")
	}
	d.mu.Lock()
	d.calls["delete-attempt"]++
	first := d.calls["delete-attempt"] == 1
	d.mu.Unlock()
	if first {
		return errors.New("transient delete failure")
	}
	if err := d.fakeSandboxPlatform.Delete(ctx, target, r); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if dir := d.dirs[r.Instance.ID]; dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		delete(d.dirs, r.Instance.ID)
	}
	return nil
}

func newAcmeDriver(t *testing.T) *acmePlatform {
	return &acmePlatform{fakeSandboxPlatform: &fakeSandboxPlatform{
		t: t, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{},
	}}
}

type changingAcmeDriver struct {
	*acmePlatform
	expanded      atomic.Bool
	lostIsolation atomic.Bool
}

func (d *changingAcmeDriver) Descriptor() domain.SandboxDriverDescriptor {
	desc := d.acmePlatform.Descriptor()
	desc.DefaultMaxRun = time.Hour
	if d.expanded.Load() {
		desc.SupportsFork, desc.SupportsWarmPool, desc.SupportsEphemeral = true, true, true
		desc.SupportsPortPreview, desc.SupportsExec, desc.DefaultCustomImage = true, true, true
		desc.DefaultMaxRun = 0
	}
	return desc
}

func (d *changingAcmeDriver) Capabilities() provider.Capabilities {
	caps := d.acmePlatform.Capabilities()
	caps.UserIsolation = !d.lostIsolation.Load()
	caps.MaxRun = time.Hour
	if d.expanded.Load() {
		caps.Fork, caps.WarmPool, caps.Ephemeral = true, true, true
		caps.PortPreview, caps.Exec, caps.CustomImage = true, true, true
		caps.MaxRun = 0
	}
	return caps
}

func TestSandboxExtensionFrozenCapabilities(t *testing.T) {
	d := &changingAcmeDriver{acmePlatform: newAcmeDriver(t)}
	c, built := newNodeClientWith(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey }, sandbox.Registration{Descriptor: d.Descriptor(), Driver: d})
	t.Cleanup(func() { _ = built.Close() })
	w := setupWorld(t, c)
	d.tenantA = w.tenantA
	d.expanded.Store(true)
	a, h := bearer(w.adminA), tenantHeader(w.slugA)
	check := func(source string, item map[string]any) {
		t.Helper()
		caps, ok := item["capabilities"].(map[string]any)
		if !ok || caps["max_run_seconds"] != float64(3600) {
			t.Errorf("%s lost the registered session limit", source)
		}
		for _, key := range []string{"fork", "warm_pool", "ephemeral", "port_preview", "exec", "custom_image"} {
			if caps[key] != false {
				t.Errorf("%s exceeded the registered %s capability", source, key)
			}
		}
	}
	listed := acmeRequest(t, c, 200, http.MethodGet, "/sandbox-drivers", nil, a, h)
	items, _ := listed.body["extension_items"].([]any)
	if len(items) != 1 {
		t.Fatal("expected one extension")
	}
	check("discovery", items[0].(map[string]any))
	created := acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("frozen", acmeFirst), a, h)
	check("creation", acmeView(t, created))
	path := "/targets/" + created.str("id")
	check("read", acmeView(t, acmeRequest(t, c, 200, http.MethodGet, path, nil, a, h)))
	d.lostIsolation.Store(true)
	closed := acmeView(t, acmeRequest(t, c, 200, http.MethodGet, path, nil, a, h))
	caps, _ := closed["capabilities"].(map[string]any)
	if caps["user_isolation"] != false || caps["egress"] != "none" || caps["custom_image"] != false ||
		caps["persistence"] != "disk" || caps["hibernate"] != "pause" {
		t.Error("driver lost isolation but still advertised capabilities or broke the target response")
	}
	acmeRequest(t, c, 204, http.MethodDelete, path, nil, a, h)
}

func newAcmePlatform(t *testing.T) (*lifecyclePlatform, *acmePlatform) {
	t.Helper()
	d := newAcmeDriver(t)
	lp := startLifecyclePlatformWithDrivers(t, []sandbox.Registration{{Driver: d, Descriptor: d.Descriptor()}})
	d.tenantA, d.tenantB = lp.w.tenantA, lp.w.tenantB
	d.enroll, d.hub = lp.enrollAddr, lp.hubAddr
	t.Cleanup(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, cancel := range d.running {
			cancel()
		}
	})
	return lp, d
}

func acmeConfig() map[string]any {
	return map[string]any{
		"driver": acmeKey, "hosting": "self-hosted", "endpoint": acmeEndpoint, "max_concurrency": 1, "egress_policy": "cluster",
		"extra_options": map[string]any{"workspace": "shared", "zone": "east", "pool": "blue"},
	}
}

func acmeCreate(name, key string) map[string]any {
	return map[string]any{"name": name, "type": "sandbox", "sandbox": acmeConfig(), "sandbox_credential": map[string]any{"api_key": key}}
}

func acmeRequest(t *testing.T, c *client, status int, method, path string, body any, opts ...opt) response {
	t.Helper()
	r := c.do(method, path, body, opts...)
	if r.status != status {
		t.Fatalf("%s %s: HTTP %d (%s), want %d", method, path, r.status, r.code(), status)
	}
	raw, _ := json.Marshal(r.body)
	for _, key := range []string{acmeFirst, acmeRotated, acmeSecondTenant} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("%s %s exposed a credential", method, path)
		}
	}
	return r
}

func acmeView(t *testing.T, r response) map[string]any {
	t.Helper()
	sb, ok := r.body["extension_sandbox"].(map[string]any)
	if _, legacy := r.body["sandbox"]; legacy || !ok || sb["driver"] != acmeKey || r.str("type") != "sandbox" {
		t.Fatal("expected extension_sandbox only on an extension target")
	}
	if _, ok := sb["configuration_revision"].(float64); !ok {
		t.Fatal("missing configuration revision")
	}
	return sb
}

func acmeCAS(sb map[string]any, field string, value any) map[string]any {
	return map[string]any{"expected_driver": acmeKey, "if_configuration_revision": sb["configuration_revision"], field: value}
}

func TestSandboxExtensionInput(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	a, h := bearer(w.adminA), tenantHeader(w.slugA)
	for _, name := range []string{"credential", "sandbox_credential"} {
		path := "/sandbox-drivers:check"
		if name == "sandbox_credential" {
			path = "/targets"
		}
		for i, conditions := range []string{
			`"expected_driver":null`, `"if_configuration_revision":null`,
			`"expected_driver":""`, `"if_configuration_revision":0`,
			`"expected_driver":"acme-v2","if_configuration_revision":0`,
			`"expected_driver":null,"expected_\u0064river":null`,
		} {
			credential := json.RawMessage(fmt.Sprintf(`{"api_key":%q,%s}`, acmeFirst, conditions))
			body := map[string]any{"sandbox": acmeConfig(), name: credential}
			if name == "sandbox_credential" {
				body["type"], body["name"] = "sandbox", fmt.Sprintf("invalid-%d", i)
			}
			before := d.count("check")
			r := c.do(http.MethodPost, path, body, a, h)
			if r.status != 400 || r.code() != "INVALID_ARGUMENT" || d.count("check") != before {
				t.Errorf("%s conditional input %d: HTTP %d (%s), probes %d, want 400 INVALID_ARGUMENT and zero probes", path, i, r.status, r.code(), d.count("check")-before)
			}
		}
	}
	for i, extra := range []any{
		nil,
		map[string]any{},
		map[string]any{"workspace": ""},
		map[string]any{"workspace": false},
		map[string]any{"workspace": "shared", "api_key": "x"},
		map[string]any{"workspace": strings.Repeat("a", 21)},
		map[string]any{"workspace": "shared", "zone": nil},
		map[string]any{"workspace": "shared", "region": "r"},
		json.RawMessage(`{"workspace":"shared","work\u0073pace":"shared"}`),
	} {
		cfg := acmeConfig()
		cfg["extra_options"] = extra
		before := d.count("check")
		r := c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{"sandbox": cfg, "credential": map[string]any{"api_key": acmeFirst}}, a, h)
		if r.status != 400 || d.count("check") != before {
			t.Errorf("malformed options %d: HTTP %d, probes %d", i, r.status, d.count("check")-before)
		}
	}
	for _, patch := range []map[string]any{{"driver": "not-installed"}, {"hosting": "saas"}, {"endpoint": "http://acme.test"}, {"sandbox_url": "https://traffic.test"}, {"options": map[string]any{"workspace": "shared"}}} {
		cfg := acmeConfig()
		maps.Copy(cfg, patch)
		before := d.count("check")
		r := c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{"sandbox": cfg, "credential": map[string]any{"api_key": acmeFirst}}, a, h)
		if r.status != 400 || d.count("check") != before {
			t.Errorf("invalid %v: HTTP %d, probes %d", slices.Collect(maps.Keys(patch)), r.status, d.count("check")-before)
		}
	}
	if len(acmeRequest(t, c, 200, http.MethodGet, "/targets", nil, a, h).body["items"].([]any)) != 0 {
		t.Fatal("invalid input persisted a target")
	}
}

func TestSandboxExtensionOptions(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	a, h := bearer(w.adminA), tenantHeader(w.slugA)
	created := acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("acme", acmeFirst), a, h)
	path := "/targets/" + created.str("id")
	var revision int64
	if err := db.WithScope(context.Background(), store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		cfg, err := q.GetTargetSandboxConfig(context.Background(), sqlc.GetTargetSandboxConfigParams{TenantID: w.tenantA, TargetID: created.str("id")})
		revision = cfg.ConfigurationRevision
		return err
	}); err != nil {
		t.Fatal(err)
	}
	patch := map[string]any{"expected_driver": acmeKey, "if_configuration_revision": revision, "sandbox": map[string]any{"extra_options": map[string]string{"zone": "west", "pool": ""}}}
	updated := acmeRequest(t, c, 200, http.MethodPatch, path, patch, a, h)
	if d.count("west") != 1 {
		t.Fatal("changed resource options must be checked once against the same trusted endpoint")
	}
	sb := acmeView(t, updated)
	if !maps.Equal(sb["extra_options"].(map[string]any), map[string]any{"workspace": "shared", "zone": "west"}) {
		t.Fatal("partial update lost or retained incorrect options")
	}
	before := d.count("check")
	for _, fields := range []map[string]any{{"max_concurrency": 2}, {"extra_options": nil}, {"extra_options": map[string]string{}}} {
		next := acmeView(t, acmeRequest(t, c, 200, http.MethodPatch, path, acmeCAS(sb, "sandbox", fields), a, h))
		if !reflect.DeepEqual(next["extra_options"], sb["extra_options"]) {
			t.Fatal("absent, null or empty patch lost existing options")
		}
		sb = next
	}
	for _, key := range []string{"workspace", "unknown"} {
		acmeRequest(t, c, 400, http.MethodPatch, path, acmeCAS(sb, "sandbox", map[string]any{"extra_options": map[string]string{key: ""}}), a, h)
	}
	acmeRequest(t, c, 409, http.MethodPatch, path, patch, a, h)
	if before != d.count("check") {
		t.Fatal("unchanged, invalid or stale options were probed")
	}
	toBuiltin := map[string]any{"driver": "e2b", "options": map[string]string{"session_cap": "2h"}}
	builtin := acmeRequest(t, c, 200, http.MethodPatch, path, acmeCAS(sb, "sandbox", toBuiltin), a, h)
	legacy := builtin.body["sandbox"].(map[string]any)
	extra, _ := legacy["extra_options"].(map[string]any)
	if builtin.body["extension_sandbox"] != nil || legacy["driver"] != "e2b" || len(extra) != 0 || legacy["key_last4"] != "" || legacy["check"] != nil || legacy["egress_policy"] != "sandbox" {
		t.Fatal("driver switch retained extension state")
	}
	acmeRequest(t, c, 400, http.MethodPatch, path, map[string]any{"sandbox": acmeConfig()}, a, h)
	back := map[string]any{"expected_driver": "e2b", "if_configuration_revision": legacy["configuration_revision"], "sandbox": acmeConfig()}
	sb = acmeView(t, acmeRequest(t, c, 200, http.MethodPatch, path, back, a, h))
	if len(sb["options"].(map[string]any)) != 0 || sb["key_last4"] != "" || d.count("check") != before {
		t.Fatal("extension inherited built-in options or credential")
	}
}

func TestSandboxExtensionLifecycle(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	admin, member, h := bearer(w.adminA), bearer(w.memberA), tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	addr, rt := startFakeRuntimeAgent(t, lp.nodePlatform)
	d.runtime = addr
	check := acmeRequest(t, c, 200, http.MethodPost, "/sandbox-drivers:check", map[string]any{"sandbox": acmeConfig(), "credential": map[string]string{"api_key": acmeFirst}}, admin, h)
	if check.body["ok"] != true || len(targetIDs(acmeRequest(t, c, 200, http.MethodGet, "/targets", nil, admin, h))) != 0 {
		t.Fatal("preflight must succeed without creating a target")
	}
	created := acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("lifecycle", acmeFirst), admin, h)
	target := created.str("id")
	path := "/targets/" + target
	sb := acmeView(t, created)
	if created.str("status") != "ready" || sb["key_last4"] != "1111" || sb["egress_policy"] != "cluster" {
		t.Fatal("initial credential or cluster egress missing")
	}
	acmeRequest(t, c, 400, http.MethodPut, path+"/sandbox-credential", acmeCAS(sb, "api_key", "invalid"), admin, h)
	rotated := acmeRequest(t, c, 200, http.MethodPut, path+"/sandbox-credential", acmeCAS(sb, "api_key", acmeRotated), admin, h)
	if rotated.str("key_last4") != "2222" {
		t.Fatal("new credential was not saved")
	}
	super := bearer(w.super)
	setHidden := func(hidden bool) {
		t.Helper()
		current := acmeRequest(t, c, 200, http.MethodGet, acmeSettings, nil, super)
		result := acmeRequest(t, c, 200, http.MethodPut, acmeSettings, map[string]any{
			"hidden_drivers": current.body["hidden_drivers"], "if_revision": current.body["revision"],
			"extension_changes": map[string]bool{acmeKey: hidden},
		}, super)
		acmeSettingsView(t, result, true, hidden)
	}
	t.Cleanup(func() { setHidden(false) })
	setHidden(true)
	sb = acmeView(t, acmeRequest(t, c, 200, http.MethodGet, path, nil, admin, h))
	if sb["driver_offered"] != false {
		t.Fatal("hidden driver is still offered")
	}
	acmeSandboxClasses(t, lp)
	accepted := acmeRequest(t, c, 202, http.MethodPost, "/instances", map[string]any{"name": "acme-instance", "project_id": w.p1}, member, h)
	id := instOf(accepted)["id"].(string)
	instance := "/instances/" + id
	var running response
	eventually(t, "acme scheduling", func() bool {
		running = lp.instance(w.adminA, id)
		return running.str("state") == "running" || running.str("state") == "failed"
	})
	if running.str("state") != "running" {
		t.Fatalf("acme placement failed: %s, effective CPU quota %v, ensure calls %d", running.str("status_reason"), sb["limits"].(map[string]any)["max_cpu_millis"], d.count("ensure"))
	}
	if running.str("target_id") != target || running.str("node_id") != "" || d.count("ensure") != 1 || !lp.hub.Connected(id) {
		t.Fatal("instance did not reach the registered target over its tunnel")
	}
	acmeRequest(t, c, 200, http.MethodPost, instance+":connect", nil, member, h)
	acmeRequest(t, c, 404, http.MethodPost, instance+":connect", nil, bearer(w.memberB), tenantHeader(w.slugB))
	before := d.count("check")
	for _, fields := range []map[string]any{{"endpoint": "https://new.test"}, {"extra_options": map[string]string{"zone": "west"}}, {"extra_options": map[string]string{"pool": ""}}} {
		r := acmeRequest(t, c, 409, http.MethodPatch, path, acmeCAS(sb, "sandbox", fields), admin, h)
		if r.code() != "INVALID_STATE" {
			t.Fatalf("live target edit: %s", r.code())
		}
	}
	if d.count("check") != before {
		t.Fatal("live addressing change was probed before rejection")
	}
	acmeRequest(t, c, 202, http.MethodPost, instance+":hibernate", nil, member, h)
	lp.waitState(t, id, "hibernated")
	eventually(t, "acme tunnel to close", func() bool { return !lp.hub.Connected(id) })
	if d.count("stop") != 1 {
		t.Fatal("pause did not stop exactly once")
	}
	acmeRequest(t, c, 202, http.MethodPost, instance+":wake", nil, member, h)
	lp.waitState(t, id, "running")
	if d.count("ensure") != 2 || !lp.hub.Connected(id) {
		t.Fatal("wake did not reconnect")
	}
	acmeRequest(t, c, 200, http.MethodPost, instance+":connect", nil, member, h)
	if r := acmeRequest(t, c, 503, http.MethodPost, instance+":snapshot", nil, member, h); r.code() != "UNAVAILABLE" {
		t.Fatal("missing object storage must reject snapshots explicitly")
	}
	calls := rt.revokeCalls.Load()
	revoked := acmeRequest(t, c, 200, http.MethodPost, instance+":revoke-sessions", nil, member, h)
	if revoked.str("status") != "revoked" || rt.revokeCalls.Load() != calls+1 {
		t.Fatal("runtime session revocation was not confirmed")
	}
	d.mu.Lock()
	dir := d.dirs[id]
	d.mu.Unlock()
	if dir == "" {
		t.Fatal("missing instance data before delete")
	}
	acmeRequest(t, c, 403, http.MethodDelete, instance+"?force=true", nil, member, h)
	acmeRequest(t, c, 202, http.MethodDelete, instance, nil, member, h)
	eventually(t, "acme purge after transient provider failure", func() bool { return lp.instance(w.adminA, id).status == 404 && !lp.hub.Connected(id) })
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) || d.count("delete-attempt") != 2 || d.count("delete") != 1 {
		t.Fatalf("unconfirmed cleanup, attempts %d, deletions %d", d.count("delete-attempt"), d.count("delete"))
	}
	if acmeView(t, acmeRequest(t, c, 200, http.MethodGet, path, nil, admin, h))["running_instances"] != float64(0) {
		t.Fatal("purge did not release capacity")
	}
	acmeRequest(t, c, 204, http.MethodDelete, path, nil, admin, h)
	acmeRequest(t, c, 404, http.MethodGet, path, nil, admin, h)
}

func (d *acmePlatform) raceProbe(t *testing.T, probe func() response, concurrent func()) response {
	t.Helper()
	entered := make(chan chan struct{}, 1)
	done := make(chan response, 1)
	d.mu.Lock()
	d.pauseNextCheck = entered
	d.mu.Unlock()
	go func() { done <- probe() }()
	select {
	case release := <-entered:
		func() { defer close(release); concurrent() }()
	case r := <-done:
		t.Fatalf("probe returned before entering driver: HTTP %d (%s)", r.status, r.code())
	case <-time.After(10 * time.Second):
		t.Fatal("driver probe did not start")
	}
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("driver probe did not finish")
	}
	return response{}
}

func TestSandboxExtensionCredentialCAS(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	a, h := bearer(w.adminA), tenantHeader(w.slugA)
	r := acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("cas", acmeFirst), a, h)
	path := "/targets/" + r.str("id")
	keyPath := path + "/sandbox-credential"
	get := func() map[string]any { return acmeView(t, acmeRequest(t, c, 200, http.MethodGet, path, nil, a, h)) }
	initial := acmeView(t, r)
	before := d.count("check")
	for _, body := range []map[string]any{{"api_key": acmeRotated}, {"api_key": acmeRotated, "expected_driver": acmeKey}, {"api_key": acmeRotated, "if_configuration_revision": initial["configuration_revision"]}} {
		acmeRequest(t, c, 400, http.MethodPut, keyPath, body, a, h)
	}
	for field, value := range map[string]any{
		"platform_entry": "direct", "sandbox_settings": map[string]bool{"custom_images": false},
		"egress_mode": "tunnel", "sandbox": map[string]int{"max_concurrency": 2},
	} {
		acmeRequest(t, c, 400, http.MethodPatch, path, map[string]any{field: value}, a, h)
	}
	if d.count("check") != before || !reflect.DeepEqual(initial, get()) {
		t.Fatal("unconditional legacy writes changed the extension target or reached the driver")
	}
	rotate := acmeCAS(initial, "api_key", acmeRotated)
	loser := d.raceProbe(t, func() response { return c.do(http.MethodPut, keyPath, acmeCAS(initial, "api_key", acmeFirst), a, h) }, func() {
		opts := []opt{a, h, idempotencyKey("acme-rotate-" + r.str("id"))}
		win := acmeRequest(t, c, 200, http.MethodPut, keyPath, rotate, opts...)
		replay := acmeRequest(t, c, 200, http.MethodPut, keyPath, rotate, opts...)
		if replay.header.Get("Idempotent-Replayed") != "true" || !reflect.DeepEqual(win.body, replay.body) {
			t.Error("lost credential response was not replayed")
		}
	})
	current := get()
	if loser.status != 409 || loser.code() != "CONFLICT" || d.count("check") != before+2 || current["key_last4"] != "2222" || current["configuration_revision"] == initial["configuration_revision"] {
		t.Fatalf("concurrent credential CAS: stale response %d (%s), probes %d", loser.status, loser.code(), d.count("check")-before)
	}
	before = d.count("check")
	acmeRequest(t, c, 409, http.MethodPut, keyPath, rotate, a, h)
	if d.count("check") != before {
		t.Fatal("outdated rotation sent to the driver")
	}
	if v := acmeRequest(t, c, 200, http.MethodPost, keyPath+":verify", nil, a, h); v.str("key_last4") != "2222" || v.body["check"].(map[string]any)["ok"] != true {
		t.Fatal("direct verification lost the winning credential")
	}
	verified := d.raceProbe(t, func() response { return c.do(http.MethodPost, keyPath+":verify", nil, a, h) }, func() {
		for _, limit := range []int{2, 1} {
			current = acmeView(t, acmeRequest(t, c, 200, http.MethodPatch, path, acmeCAS(current, "sandbox", map[string]int{"max_concurrency": limit}), a, h))
		}
	})
	if verified.status != 200 || !reflect.DeepEqual(verified.body["check"], current["check"]) || !reflect.DeepEqual(get(), current) {
		t.Fatal("a delayed verification overwrote the current configuration")
	}
	stale := d.raceProbe(t, func() response {
		return c.do(http.MethodPatch, path, acmeCAS(current, "sandbox", map[string]any{"extra_options": map[string]string{"zone": "west"}}), a, h)
	}, func() {
		for _, endpoint := range []string{"https://other.test", acmeEndpoint} {
			current = acmeView(t, acmeRequest(t, c, 200, http.MethodPatch, path, acmeCAS(current, "sandbox", map[string]any{"endpoint": endpoint}), a, h))
			if current["key_last4"] != "" || current["check"] != nil {
				t.Error("endpoint change retained credential or health")
			}
		}
	})
	if stale.status != 409 || d.count("other-endpoint") != 0 || !reflect.DeepEqual(get(), current) {
		t.Fatalf("stale options after endpoint change: HTTP %d, other destination probes %d", stale.status, d.count("other-endpoint"))
	}
	acmeRequest(t, c, 404, http.MethodGet, keyPath, nil, a, h)
	acmeRequest(t, c, 200, http.MethodPut, keyPath, acmeCAS(current, "api_key", "invalid"), a, h)
	if get()["check"].(map[string]any)["ok"] != false {
		t.Fatal("first unhealthy credential not marked unhealthy")
	}
	acmeRequest(t, c, 200, http.MethodPut, keyPath, acmeCAS(get(), "api_key", acmeRotated), a, h)
	if get()["key_last4"] != "2222" {
		t.Fatal("unhealthy target did not recover")
	}
}

func TestSandboxExtensionTenantViews(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	super, a, b := bearer(w.super), tenantHeader(w.slugA), tenantHeader(w.slugB)
	idem := idempotencyKey("acme-" + w.tenantA)
	create := func(h opt, key string) response {
		return acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("same-name", key), super, h, idem)
	}
	first := create(a, acmeFirst)
	replay := create(a, acmeFirst)
	second := create(b, acmeSecondTenant)
	if replay.header.Get("Idempotent-Replayed") != "true" || !reflect.DeepEqual(first.body, replay.body) || first.str("id") == second.str("id") || d.count("check") != 2 {
		t.Fatal("create replay crossed tenant scope or re-probed")
	}
	if auditCount(t, "createTarget", first.str("id"), "success") != 1 {
		t.Fatal("create side effects repeated")
	}
	for _, tc := range []struct {
		own, other               opt
		created                  response
		last4, tenant, foreignID string
	}{
		{a, b, first, "1111", w.tenantA, second.str("id")}, {b, a, second, "3333", w.tenantB, first.str("id")},
	} {
		id := tc.created.str("id")
		path := "/targets/" + id
		sb := acmeView(t, tc.created)
		if sb["key_last4"] != tc.last4 || sb["configuration_schema"] == nil {
			t.Fatal("wrong credential or missing schema")
		}
		list := acmeRequest(t, c, 200, http.MethodGet, "/targets", nil, super, tc.own)
		if !slices.Equal(targetIDs(list), []string{id}) {
			t.Fatal("tenant list lost or exposed a target")
		}
		row := list.body["items"].([]any)[0].(map[string]any)
		for _, view := range []response{
			{body: row},
			acmeRequest(t, c, 200, http.MethodGet, path, nil, super, tc.own),
			acmeRequest(t, c, 200, http.MethodPatch, path, map[string]string{"name": "legacy-name"}, super, tc.own),
			acmeRequest(t, c, 200, http.MethodPut, path+"/visibility", map[string]string{"mode": "tenant"}, super, tc.own),
		} {
			if !reflect.DeepEqual(acmeView(t, view), sb) {
				t.Fatal("legacy read, rename or visibility update changed sandbox configuration")
			}
		}
		acmeRequest(t, c, 404, http.MethodGet, path, nil, super, tc.other)
		acmeRequest(t, c, 404, http.MethodGet, path+"/sandbox-credential", nil, super, tc.other)
		acmeRequest(t, c, 404, http.MethodPut, path+"/sandbox-credential", acmeCAS(sb, "api_key", acmeRotated), super, tc.other)
		acmeRequest(t, c, 404, http.MethodPost, path+"/sandbox-credential:verify", nil, super, tc.other)
		ctx := context.Background()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tc.tenant, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var own, foreign int
			err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE target_id=$1 AND driver='acme-v2'
				AND extra_options->>'workspace'='shared' AND key_last4=$3 AND healthy),
				count(*) FILTER (WHERE target_id=$2) FROM target_sandbox_configs`, id, tc.foreignID, tc.last4).Scan(&own, &foreign)
			if err == nil && (own != 1 || foreign != 0) {
				return errors.New("tenant-scoped config rows violate isolation")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if d.count("check") != 2 {
		t.Fatal("legacy metadata or cross-tenant requests probed a target")
	}
}

func TestSandboxExtensionVisibilityBeyondFirstPage(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	admin, member, h := bearer(w.adminA), bearer(w.memberA), tenantHeader(w.slugA)
	user := mustUserID(t, c, w.memberA)
	projects := make([]string, 1001)
	for i := range projects {
		projects[i] = ids.New(ids.Project)
	}
	last := slices.Max(projects)
	ctx := t.Context()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `WITH added AS (
			INSERT INTO projects (id, tenant_id, name, slug)
			SELECT id, $1, 'project-' || n, 'project-' || n FROM unnest($2::text[]) WITH ORDINALITY AS p(id, n)
			RETURNING id, tenant_id
		)
		INSERT INTO project_members (project_id, tenant_id, user_id, role)
		SELECT id, tenant_id, $3, 'project_member' FROM added`, w.tenantA, projects, user)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	target := acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("page-two", acmeFirst), admin, h)
	path := "/targets/" + target.str("id")
	assign := func(projects ...string) {
		t.Helper()
		acmeRequest(t, c, 200, http.MethodPut, path+"/visibility", map[string]any{
			"mode": "projects", "project_ids": projects,
		}, admin, h)
	}
	assign(last, w.p3)
	list := acmeRequest(t, c, 200, http.MethodGet, "/targets", nil, member, h)
	if !slices.Equal(targetIDs(list), []string{target.str("id")}) {
		t.Fatal("extension target missing beyond first page of project memberships")
	}
	detail := acmeRequest(t, c, 200, http.MethodGet, path, nil, member, h)
	for _, row := range []response{detail, {body: list.body["items"].([]any)[0].(map[string]any)}} {
		if !slices.Equal(anyStrings(row.body["project_ids"]), []string{last}) ||
			!reflect.DeepEqual(acmeView(t, row), acmeView(t, target)) {
			t.Fatal("member view lost extension metadata or exposed an unrelated project")
		}
	}
	acmeRequest(t, c, 403, http.MethodGet, path+"/sandbox-credential", nil, member, h)
	acmeRequest(t, c, 403, http.MethodPost, path+"/sandbox-credential:verify", nil, member, h)
	acmeRequest(t, c, 403, http.MethodPut, path+"/sandbox-credential", acmeCAS(acmeView(t, target), "api_key", acmeRotated), member, h)
	assign(w.p3)
	acmeRequest(t, c, 404, http.MethodGet, path, nil, member, h)
	if len(targetIDs(acmeRequest(t, c, 200, http.MethodGet, "/targets", nil, member, h))) != 0 || d.count("check") != 1 {
		t.Fatal("revoked assignment remained visible or unauthorized caller reached driver")
	}
}

func acmeSettingsView(t *testing.T, r response, registered, hidden bool) int64 {
	t.Helper()
	for _, field := range []string{"hidden_drivers", "registered_drivers"} {
		if slices.Contains(anyStrings(r.body[field]), acmeKey) {
			t.Fatalf("extension leaked into %s", field)
		}
	}
	if r.body["extension_changes"] != nil || r.body["if_revision"] != nil {
		t.Fatal("settings response leaked write-only fields")
	}
	for _, item := range r.body["extension_drivers"].([]any) {
		ext := item.(map[string]any)
		if ext["key"] == acmeKey {
			if ext["registered"] != registered || ext["hidden"] != hidden {
				t.Fatalf("unexpected extension state: registered=%v hidden=%v", ext["registered"], ext["hidden"])
			}
			return int64(r.body["revision"].(float64))
		}
	}
	t.Fatal("extension missing in settings")
	return 0
}

func TestSandboxExtensionGovernance(t *testing.T) {
	lp, d := newAcmePlatform(t)
	c, w := lp.c, lp.w
	super, a, h := bearer(w.super), bearer(w.adminA), tenantHeader(w.slugA)
	get := func(c *client) response { return acmeRequest(t, c, 200, http.MethodGet, acmeSettings, nil, super) }
	initial := get(c)
	rev := acmeSettingsView(t, initial, true, false)
	change := func(rev int64, hidden bool) map[string]any {
		return map[string]any{"hidden_drivers": initial.body["hidden_drivers"], "if_revision": rev, "extension_changes": map[string]bool{acmeKey: hidden}}
	}
	t.Cleanup(func() {
		current := get(c)
		acmeRequest(t, c, 200, http.MethodPut, acmeSettings, change(int64(current.body["revision"].(float64)), false), super)
	})
	listed := func(visible bool) {
		t.Helper()
		r := acmeRequest(t, c, 200, http.MethodGet, "/sandbox-drivers", nil, a, h)
		var builtin []string
		for _, raw := range r.body["items"].([]any) {
			builtin = append(builtin, raw.(map[string]any)["driver"].(string))
		}
		if !sameSet(builtin, "opensandbox", "e2b", "cubesandbox", "space", "vercel", "daytona") {
			t.Fatal("legacy catalog must contain the six built-in drivers")
		}
		extensions, _ := r.body["extension_items"].([]any)
		if !visible {
			if len(extensions) != 0 {
				t.Fatal("hidden extension remains in discovery")
			}
			return
		}
		if len(extensions) != 1 {
			t.Fatal("expected one discoverable extension")
		}
		item := extensions[0].(map[string]any)
		schema := item["configuration_schema"].(map[string]any)
		if item["driver"] != acmeKey || schema["allows_cluster_egress"] != true || len(schema["option_specs"].([]any)) != 3 || item["capabilities"].(map[string]any)["fork"] != false {
			t.Fatal("discovery lost driver, capabilities or option declarations")
		}
	}
	listed(true)
	r := acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("before-hide", acmeFirst), a, h)
	path := "/targets/" + r.str("id")
	acmeRequest(t, c, 403, http.MethodPut, acmeSettings, change(rev, true), a)
	acmeRequest(t, c, 400, http.MethodPut, acmeSettings, map[string]any{"hidden_drivers": []string{acmeKey}}, super)
	for _, key := range []string{"opensandbox", "unregistered", " bad", strings.Repeat("x", 33)} {
		invalid := change(rev, true)
		invalid["extension_changes"].(map[string]bool)[key] = false
		acmeRequest(t, c, 400, http.MethodPut, acmeSettings, invalid, super)
	}
	missing := change(rev, true)
	delete(missing, "if_revision")
	acmeRequest(t, c, 400, http.MethodPut, acmeSettings, missing, super)
	for _, raw := range []string{
		`{"hidden_drivers":[],"if_revision":%d,"extension_changes":{"acme-v2":false,"acme-\u00762":true}}`,
		`{"hidden_drivers":[],"if_revision":%d,"extension_changes":{},"extension_\u0063hanges":{}}`,
		`{"hidden_drivers":[],"if_revision":%d,"extension_changes":{"acme-v2":null}}`,
	} {
		acmeRequest(t, c, 400, http.MethodPut, acmeSettings, json.RawMessage(fmt.Sprintf(raw, rev)), super)
	}
	concurrentWrites := func(first, second map[string]any) (response, response) {
		start := make(chan struct{})
		put := func(body map[string]any) <-chan response {
			result := make(chan response, 1)
			go func() {
				<-start
				result <- c.do(http.MethodPut, acmeSettings, body, super)
			}()
			return result
		}
		left, right := put(first), put(second)
		close(start)
		return <-left, <-right
	}
	hidden, conflict := concurrentWrites(change(rev, true), change(rev, true))
	if hidden.status == 409 {
		hidden, conflict = conflict, hidden
	}
	if hidden.status != 200 || conflict.status != 409 || conflict.code() != "CONFLICT" {
		t.Fatalf("competing settings writes returned %d and %d", hidden.status, conflict.status)
	}
	if acmeSettingsView(t, hidden, true, true) != rev+1 {
		t.Fatal("rejected changes advanced revision")
	}
	listed(false)
	before := d.count("check")
	acmeRequest(t, c, 400, http.MethodPost, "/targets", acmeCreate("hidden", acmeFirst), a, h)
	acmeRequest(t, c, 400, http.MethodPost, "/sandbox-drivers:check", map[string]any{"sandbox": acmeConfig(), "credential": map[string]string{"api_key": acmeFirst}}, a, h)
	if before != d.count("check") {
		t.Fatal("hidden driver received a new-target probe")
	}
	sb := acmeView(t, acmeRequest(t, c, 200, http.MethodGet, path, nil, a, h))
	if sb["driver_offered"] != false || sb["configuration_schema"] == nil {
		t.Fatal("hidden registered target lost its schema or remains offered")
	}
	acmeRequest(t, c, 200, http.MethodPut, path+"/sandbox-credential", acmeCAS(sb, "api_key", acmeRotated), a, h)
	echoed := acmeRequest(t, c, 200, http.MethodPut, acmeSettings, initial.body, super)
	if acmeSettingsView(t, echoed, true, true) != rev+2 {
		t.Fatal("legacy settings PUT failed to advance revision")
	}
	acmeRequest(t, c, 409, http.MethodPut, acmeSettings, change(rev+1, false), super)
	acmeRequest(t, c, 409, http.MethodPut, acmeSettings, map[string]any{"hidden_drivers": []string{}, "if_revision": rev}, super)
	without, built := newNodeClient(t)
	t.Cleanup(func() { _ = built.Close() })
	absent := get(without)
	rev = acmeSettingsView(t, absent, false, true)
	acmeRequest(t, without, 400, http.MethodPut, acmeSettings, change(rev, false), super)
	legacy := acmeRequest(t, without, 200, http.MethodPut, acmeSettings, map[string]any{"hidden_drivers": initial.body["hidden_drivers"]}, super)
	if acmeSettingsView(t, legacy, false, true) != rev+1 {
		t.Fatal("legacy PUT discarded an undeployed driver")
	}
	stored := acmeView(t, acmeRequest(t, without, 200, http.MethodGet, path, nil, a, h))
	if stored["driver_offered"] != false || stored["configuration_schema"] != nil || !reflect.DeepEqual(stored["extra_options"], sb["extra_options"]) {
		t.Fatal("undeployed driver options lost or capabilities fabricated")
	}
	acmeRequest(t, without, 400, http.MethodPatch, path, acmeCAS(stored, "sandbox", map[string]int{"max_concurrency": 3}), a, h)
	if acmeSettingsView(t, get(c), true, true) != rev+1 {
		t.Fatal("hidden state lost after re-registration")
	}
	restored := acmeRequest(t, c, 200, http.MethodPut, acmeSettings, change(rev+1, false), super)
	rev = acmeSettingsView(t, restored, true, false)
	listed(true)
	acmeRequest(t, c, 201, http.MethodPost, "/targets", acmeCreate("restored", acmeFirst), a, h)

	old, modern := concurrentWrites(initial.body, change(rev, true))
	if old.status != 200 {
		t.Fatalf("legacy settings PUT returned %d", old.status)
	}
	switch modern.status {
	case 200:
		if acmeSettingsView(t, modern, true, true) != rev+1 || acmeSettingsView(t, old, true, true) != rev+2 ||
			acmeSettingsView(t, get(c), true, true) != rev+2 {
			t.Fatal("legacy write lost the committed extension change")
		}
		listed(false)
	case 409:
		if modern.code() != "CONFLICT" || acmeSettingsView(t, old, true, false) != rev+1 ||
			acmeSettingsView(t, get(c), true, false) != rev+1 {
			t.Fatal("stale extension write changed the legacy result")
		}
		listed(true)
	default:
		t.Fatalf("conditional settings PUT returned %d", modern.status)
	}
}

func acmeSandboxClasses(t *testing.T, lp *lifecyclePlatform) {
	t.Helper()
	w := lp.w
	acmeRequest(t, lp.c, 200, http.MethodGet, "/instance-classes", nil, bearer(w.adminA), tenantHeader(w.slugA))
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types=ARRAY['sandbox'] WHERE tenant_id=$1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxExtensionUnavailablePlacement(t *testing.T) {
	lp := startLifecyclePlatform(t)
	w := lp.w
	h := tenantHeader(w.slugA)
	d := newAcmeDriver(t)
	d.tenantA = w.tenantA
	writer, built := newNodeClientWith(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey }, sandbox.Registration{Descriptor: d.Descriptor(), Driver: d})
	t.Cleanup(func() { _ = built.Close() })
	created := acmeRequest(t, writer, 201, http.MethodPost, "/targets", acmeCreate("previously-installed", acmeFirst), bearer(w.adminA), h)
	if created.str("status") != "ready" {
		t.Fatal("expected a persisted healthy target")
	}
	useDefaultRuntime(t, lp.c, w.super, fakeDigestImage())
	acmeSandboxClasses(t, lp)
	accepted := acmeRequest(t, lp.c, 202, http.MethodPost, "/instances", map[string]any{"name": "unavailable", "project_id": w.p1}, bearer(w.memberA), h)
	id := instOf(accepted)["id"].(string)
	eventually(t, "unavailable driver placement rejection", func() bool {
		instance := lp.instance(w.adminA, id)
		if instance.str("target_id") != "" {
			t.Fatalf("scheduler placed on an unregistered driver: state %s", instance.str("state"))
		}
		return instance.str("state") == "failed" && instance.str("status_reason") == "NO_CAPACITY"
	})
	acmeRequest(t, lp.c, 204, http.MethodDelete, "/targets/"+created.str("id"), nil, bearer(w.adminA), h)
}

func TestSandboxExtensionDuplicateRegistration(t *testing.T) {
	d := newAcmeDriver(t)
	registration := sandbox.Registration{Descriptor: d.Descriptor(), Driver: d}
	built, err := app.BuildServer(context.Background(), testConfig(), db, fastArgon, discard, registration, registration)
	if built != nil {
		_ = built.Close()
	}
	if err == nil || !strings.Contains(err.Error(), acmeKey) || !strings.Contains(err.Error(), "more than once") {
		t.Fatal("BuildServer did not reject duplicate extension registration")
	}
}
