package service

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestValidateSandboxConfigurationCAS(t *testing.T) {
	cfg := sqlc.TargetSandboxConfig{Driver: "acme-v2", ConfigurationRevision: 7}
	current := "acme-v2"
	revision := int64(7)
	if err := validateSandboxConfigurationCAS(cfg, &current, &revision); err != nil {
		t.Fatalf("matching CAS rejected: %v", err)
	}
	if err := validateSandboxConfigurationCAS(cfg, nil, nil); err == nil {
		t.Fatal("extension configuration accepted without CAS")
	}
	stale := int64(6)
	err := validateSandboxConfigurationCAS(cfg, &current, &stale)
	var appErr *errs.Error
	if !errors.As(err, &appErr) || appErr.Code != errs.CodeConflict {
		t.Fatalf("stale revision error = %v", err)
	}
	builtIn := sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverE2B, ConfigurationRevision: 2}
	if err := validateSandboxConfigurationCAS(builtIn, nil, nil); err != nil {
		t.Fatalf("legacy built-in request rejected: %v", err)
	}
}

func TestMergeSandboxExtraOptions(t *testing.T) {
	previous := map[string]string{"workspace": "prod", "region": "iad1"}
	patch := map[string]string{"workspace": "staging", "region": ""}
	got := mergeSandboxExtraOptions(previous, patch)
	if got["workspace"] != "staging" {
		t.Fatalf("updated option missing: %+v", got)
	}
	if _, ok := got["region"]; ok {
		t.Fatalf("empty value did not clear optional option: %+v", got)
	}
	if previous["workspace"] != "prod" {
		t.Fatalf("merge mutated prior map: %+v", previous)
	}
}

func TestSandboxConfigTargetCarriesExtraOptions(t *testing.T) {
	target := sandboxConfigTarget(sqlc.TargetSandboxConfig{
		TargetID: "target-1", TenantID: "tenant-1", Driver: "extension-driver",
		Options: []byte(`{"region":"old"}`), ExtraOptions: []byte(`{"workspace":"team-a"}`),
	}, "")
	if target.ExtraOptions["workspace"] != "team-a" {
		t.Fatalf("provider target lost registered extra options: %+v", target.ExtraOptions)
	}
	if target.Options["region"] != "old" {
		t.Fatalf("provider target changed ordinary options: %+v", target.Options)
	}
}

type sandboxUpdateDB struct {
	sqlc.DBTX
	cfg  sqlc.TargetSandboxConfig
	live int64
}

func (db *sandboxUpdateDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetTarget "), strings.Contains(query, "-- name: LockTarget "):
		return structSingleRow[sqlc.ExecutionTarget]{val: sqlc.ExecutionTarget{ID: db.cfg.TargetID, TenantID: db.cfg.TenantID, Type: "sandbox"}}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig"):
		return structSingleRow[sqlc.TargetSandboxConfig]{val: db.cfg}
	case strings.Contains(query, "-- name: CountTargetLiveInstances "):
		return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = db.live; return nil }}
	default:
		return errRow{err: errors.New("unexpected query: " + query)}
	}
}

type sandboxUpdateStore struct {
	Store
	db sqlc.DBTX
}

func (s sandboxUpdateStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func sandboxUpdateFixture(t *testing.T) (*TargetService, *sandboxUpdateDB, *healthStubDriver) {
	t.Helper()
	box, err := secret.New(bytes.Repeat([]byte{0x41}, 32))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Seal([]byte("fixture"), sandboxCredentialPurpose("tnt_a", "tgt_1"))
	if err != nil {
		t.Fatal(err)
	}
	db := &sandboxUpdateDB{cfg: sqlc.TargetSandboxConfig{
		TargetID: "tgt_1", TenantID: "tnt_a", Driver: "e2b", Hosting: "self-hosted", Endpoint: "https://example.test",
		MaxConcurrency: 2, CredentialEnc: enc, Options: []byte(`{"session_cap":"1h"}`), ExtraOptions: []byte("{}"), ConfigurationRevision: 4,
	}}
	svc := NewTargetService(sandboxUpdateStore{db: db}, nil, clocktest.New(time.Now()), InstallInfo{}, nil)
	svc.box = box
	driver := &healthStubDriver{}
	svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": driver})
	return svc, db, driver
}

func TestSandboxPrecheckOptionChanges(t *testing.T) {
	for _, tc := range []struct {
		value string
		probe bool
	}{{"1h", false}, {"2h", true}} {
		t.Run(tc.value, func(t *testing.T) {
			svc, db, d := sandboxUpdateFixture(t)
			result, err := svc.precheckSandboxUpdate(gatewayCtx(authz.TenantAdmin), db.cfg.TargetID, SandboxTargetUpdate{Options: map[string]string{"session_cap": tc.value}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.probed != tc.probe || (len(d.checked) == 1) != tc.probe {
				t.Fatalf("probed=%t calls=%d want probe=%t", result.probed, len(d.checked), tc.probe)
			}
		})
	}
}

type sandboxExtensionProbe struct{ *healthStubDriver }

func (sandboxExtensionProbe) Descriptor() domain.SandboxDriverDescriptor {
	return domain.SandboxDriverDescriptor{Driver: "acme-v2", Hostings: []string{domain.SandboxSelfHosted}, OptionSpecs: []domain.SandboxDriverOptionSpec{
		{Key: "workspace", Storage: "extra_options", Required: true, MaxLength: 16, Addressing: true},
		{Key: "pool", Storage: "extra_options", MaxLength: 16, Addressing: true},
	}}
}

func TestSandboxExtensionPrecheckBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		patch    map[string]string
		live     int64
		revision int64
		code     errs.Code
		probe    bool
	}{
		{"changed", map[string]string{"pool": "east"}, 0, 4, "", true},
		{"unchanged", map[string]string{"pool": "west"}, 1, 4, "", false},
		{"clear optional", map[string]string{"pool": ""}, 0, 4, "", true},
		{"live instance", map[string]string{"pool": ""}, 1, 4, errs.CodeInvalidState, false},
		{"clear required", map[string]string{"workspace": ""}, 0, 4, errs.CodeInvalidArgument, false},
		{"clear unknown", map[string]string{"unknown": ""}, 0, 4, errs.CodeInvalidArgument, false},
		{"invalid key", map[string]string{"token": "x"}, 0, 4, errs.CodeInvalidArgument, false},
		{"stale", map[string]string{"pool": "east"}, 0, 3, errs.CodeConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, db, d := sandboxUpdateFixture(t)
			db.live = tc.live
			db.cfg.Driver = "acme-v2"
			db.cfg.Options = []byte("{}")
			db.cfg.ExtraOptions = []byte(`{"workspace":"org","pool":"west"}`)
			svc.SetSandboxDrivers(map[string]SandboxDriver{db.cfg.Driver: sandboxExtensionProbe{d}})
			if !tc.probe {
				db.cfg.CredentialEnc = []byte("invalid ciphertext must not be opened")
			}
			_, err := svc.precheckSandboxUpdate(gatewayCtx(authz.TenantAdmin), db.cfg.TargetID, SandboxTargetUpdate{ExtraOptions: &tc.patch}, &db.cfg.Driver, &tc.revision)
			if errCode(err) != tc.code || (err != nil && tc.code == "") || (len(d.checked) == 1) != tc.probe {
				t.Fatalf("calls=%d err=%v", len(d.checked), err)
			}
		})
	}
}

func TestSandboxRevisionFencesAndLegacyWrites(t *testing.T) {
	svc, db, d := sandboxUpdateFixture(t)
	ctx := gatewayCtx(authz.TenantAdmin)
	ext := "acme-v2"
	stale := int64(3)
	if _, err := svc.Update(ctx, db.cfg.TargetID, TargetUpdate{Sandbox: &SandboxTargetUpdate{Driver: &ext}}); errCode(err) != errs.CodeInvalidArgument {
		t.Fatalf("unconditional switch: %v", err)
	}
	if _, err := svc.Update(ctx, db.cfg.TargetID, TargetUpdate{ExpectedDriver: &db.cfg.Driver, IfConfigurationRevision: &stale}); errCode(err) != errs.CodeConflict {
		t.Fatalf("metadata CAS: %v", err)
	}
	if _, err := svc.SetSandboxCredentialWithRevision(ctx, db.cfg.TargetID, "fixture", &db.cfg.Driver, &stale); errCode(err) != errs.CodeConflict || len(d.checked) > 0 {
		t.Fatalf("stale credential was probed or accepted: %v", err)
	}
	snapshot := db.cfg
	target := sandboxConfigTarget(snapshot, "")
	db.cfg.ConfigurationRevision += 2
	if sandboxPrecheckMatches(snapshot, db.cfg) {
		t.Fatal("A to B to A accepted")
	}
	if _, err := lockTemplateConfiguration(ctx, sqlc.New(db), target); errCode(err) != errs.CodeConflict {
		t.Fatalf("stale template accepted: %v", err)
	}
	db.cfg = snapshot
	if _, err := lockTemplateConfiguration(ctx, sqlc.New(db), target); err != nil {
		t.Fatalf("current template: %v", err)
	}
	db.cfg.CredentialEnc = []byte("different")
	if sandboxPrecheckMatches(snapshot, db.cfg) {
		t.Fatal("credential rotation accepted")
	}
}

func TestSandboxSettingsPreserveUndeployedDrivers(t *testing.T) {
	svc := NewPlatformService(nil, nil, DeploymentInfo{SandboxDrivers: []string{"e2b", "acme-v2"}})
	before := domain.StoredSandboxDriverSettings([]byte(`{"hidden_drivers":["old-v1","acme-v2","e2b"]}`))
	view := svc.sandboxDriverView(before, 7)
	if !slices.Equal(view.Hidden, []string{"e2b"}) || !slices.Equal(view.Registered, []string{"e2b"}) || !slices.Equal(view.ExtensionDrivers, []SandboxExtensionDriver{{Key: "acme-v2", Hidden: true, Registered: true}, {Key: "old-v1", Hidden: true}}) {
		t.Fatalf("bad split: %+v", view)
	}
	legacy, err := svc.mergeSandboxDriverSettings(before, domain.SandboxDriverSettings{Hidden: []string{}}, 7)
	if err != nil || !slices.Equal(legacy.Hidden, []string{"acme-v2", "old-v1"}) {
		t.Fatalf("legacy update: %+v, %v", legacy, err)
	}
	rev := int64(8)
	modern := domain.SandboxDriverSettings{IfRevision: &rev, ExtensionChanges: map[string]bool{"acme-v2": false}}
	restored, err := svc.mergeSandboxDriverSettings(legacy, modern, 8)
	if err != nil || !slices.Equal(restored.Hidden, []string{"old-v1"}) {
		t.Fatalf("restore: %+v, %v", restored, err)
	}
	for _, bad := range []string{`null`, `[]`, `{"hidden_drivers":null}`, `{"hidden_drivers":["bad key"]}`, `{"hidden_drivers":["e2b","e2b"]}`, `{"hidden_drivers":[3]}`} {
		broken := domain.StoredSandboxDriverSettings([]byte(bad))
		if broken.Offered("acme-v2") {
			t.Errorf("corrupt settings offered extension: %s", bad)
		}
		if _, err := svc.mergeSandboxDriverSettings(broken, modern, 8); errCode(err) != errs.CodeInvalidState {
			t.Errorf("corrupt settings overwritten: %v", err)
		}
	}
}

func TestSandboxNoProbeForDestinationChangeOrInvalidWindow(t *testing.T) {
	svc, db, d := sandboxUpdateFixture(t)
	db.cfg.CredentialEnc = []byte("invalid ciphertext")
	endpoint := "https://other.test"
	svc.SetSessionRestartWindow(30 * time.Minute)
	ctx := gatewayCtx(authz.TenantAdmin)
	plan, err := svc.precheckSandboxUpdate(ctx, db.cfg.TargetID, SandboxTargetUpdate{Endpoint: &endpoint, Options: map[string]string{"session_cap": "2h"}}, nil, nil)
	if err != nil || plan.probed {
		t.Fatalf("destination change probed with old credential: %v", err)
	}
	_, err = svc.precheckSandboxUpdate(ctx, db.cfg.TargetID, SandboxTargetUpdate{Options: map[string]string{"session_cap": "30m"}}, nil, nil)
	if errCode(err) != errs.CodeInvalidArgument || len(d.checked) > 0 {
		t.Fatalf("invalid window reached credential or probe: %v", err)
	}
}

func TestSandboxProbeRedactsAdapterDiagnostics(t *testing.T) {
	svc, db, d := sandboxUpdateFixture(t)
	d.results = map[string]provider.SandboxCheck{db.cfg.TargetID: {Error: "adapter echoed fixture", Warnings: []string{"fixture"}}}
	check := svc.checkSandbox(context.Background(), db.cfg, "fixture")
	if strings.Contains(check.Error, "fixture") || strings.Contains(strings.Join(check.Warnings, " "), "fixture") {
		t.Fatal("credential survived adapter diagnostics")
	}
	if d.results[db.cfg.TargetID].Warnings[0] != "fixture" {
		t.Fatal("mutated driver warning slice")
	}
}
