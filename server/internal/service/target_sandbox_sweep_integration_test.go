//go:build integration

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type templateSweepStore struct {
	Store
	afterScan func()
}

func (s *templateSweepStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	err := s.Store.WithScope(ctx, scope, fn)
	if err == nil && scope.Platform && s.afterScan != nil {
		hook := s.afterScan
		s.afterScan = nil
		hook()
	}
	return err
}

type templateSweepDriver struct {
	healthStubDriver
	endpoints []string
	remove    func() error
	changed   bool
}

func (d *templateSweepDriver) RemoveTemplate(_ context.Context, target sandbox.Target, tpl sandbox.Template) error {
	d.endpoints = append(d.endpoints, target.Endpoint)
	d.changed = tpl.ConfigurationChanged
	if d.remove != nil {
		return d.remove()
	}
	return nil
}

type sweepFixture struct {
	db         *store.Store
	owner      providerPolicyFixture
	target     string
	box        *secret.Box
	run        func(t *testing.T, statement string, args ...any)
	credential func() []byte
}

const (
	sweepImage          = "registry.example.com/image@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	sweepFirstEndpoint  = "https://a.example.test"
	sweepSecondEndpoint = "https://b.example.test"
)

func newSweepFixture(t *testing.T) sweepFixture {
	t.Helper()
	db := openRuntimeRegistrationTestStore(t)
	fixture := seedProviderPolicyFixture(t, db)
	tenantID := fixture.tenantA
	targetID := ids.New(ids.Target)
	box, err := secret.New(bytes.Repeat([]byte{0x41}, 32))
	require.NoError(t, err)
	credential := func() []byte {
		v, err := box.Seal([]byte("fixture"), sandboxCredentialPurpose(tenantID, targetID))
		require.NoError(t, err)
		return v
	}
	run := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(t.Context(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), statement, args...)
			return err
		}))
	}
	run(t, `INSERT INTO runtime_versions (id,version,image_ref,t3_version,runtime_agent_version,status)
		VALUES ('rv1','v1.0.0',$1,'1.0.0','1.0.0','published')`, sweepImage)
	run(t, `INSERT INTO custom_images (id,tenant_id,key,name) VALUES ('ci1',$1,'image','Image')`, tenantID)
	run(t, `INSERT INTO custom_image_revisions (tenant_id,custom_image_id,revision,spec,spec_hash,dockerfile,approval_status)
		VALUES ($1,'ci1',1,'{}',repeat('1',64),'FROM scratch','not_required')`, tenantID)
	run(t, `INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,trigger,status,image_ref)
		VALUES ('build1',$1,'ci1',1,'rv1',$2,'manual','pruned',$2)`, tenantID, sweepImage)
	run(t, `INSERT INTO execution_targets (id,tenant_id,name,type) VALUES ($1,$2,'cleanup','sandbox')`, targetID, tenantID)
	run(t, `INSERT INTO target_sandbox_configs (target_id,tenant_id,driver,hosting,endpoint,region,data_processor,max_concurrency,credential_enc)
		VALUES ($1,$2,'e2b','self-hosted',$3,'us','self',2,$4)`, targetID, tenantID, sweepFirstEndpoint, credential())

	return sweepFixture{db: db, owner: fixture, target: targetID, box: box, run: run, credential: credential}
}

func TestSandboxTemplateAccountRotation(t *testing.T) {
	f := newSweepFixture(t)
	tenantID, targetID := f.owner.tenantA, f.target
	for _, tc := range []struct {
		name       string
		rotation   []string
		replaced   bool
		wantDelete bool
	}{
		{"different account", []string{"other"}, false, false},
		{"unrelated account with missing alias", []string{"empty"}, false, false},
		{"same account key rotation", []string{"renewed"}, false, true},
		{"return to original account", []string{"other", "renewed"}, false, true},
		{"external replacement", nil, true, false},
		{"return to replaced template", []string{"other", "renewed"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tenantUserCtx(t.Context(), tenantID, f.owner.adminA, "tenant_admin")
			var published, prepared atomic.Bool
			var deletes, wrongDeletes atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.Header.Get(e2bwire.APIKeyHeader)
				switch {
				case r.URL.Path == "/v2/sandboxes":
					_, _ = w.Write([]byte("[]"))
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					if !published.Load() || key == "empty" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					id := "original"
					if tc.replaced && prepared.Load() || key == "other" {
						id = "different"
					}
					_, _ = fmt.Fprintf(w, `{"templateID":%q}`, id)
				case r.URL.Path == "/v3/templates" && r.Method == http.MethodPost:
					_, _ = w.Write([]byte(`{"templateID":"original","buildID":"build1"}`))
				case r.URL.Path == "/v2/templates/original/builds/build1":
					w.WriteHeader(http.StatusNoContent)
				case r.URL.Path == "/templates/original/builds/build1/status":
					published.Store(true)
					_, _ = w.Write([]byte(`{"status":"ready"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/templates/original" && deletes.Load() == 1:
					w.WriteHeader(http.StatusNotFound)
				case r.Method == http.MethodDelete:
					deletes.Add(1)
					if key == "other" || key == "empty" || r.URL.Path != "/templates/original" {
						wrongDeletes.Add(1)
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected template request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer remote.Close()
			f.run(t, `DELETE FROM sandbox_templates WHERE target_id=$1`, targetID)
			f.run(t, `UPDATE target_sandbox_configs SET driver='e2b',endpoint=$2,credential_enc=$3 WHERE target_id=$1`, targetID, remote.URL, f.credential())
			svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
			svc.box = f.box
			driver := &e2b.Driver{HTTP: remote.Client(), Templates: svc}
			svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": struct {
				SandboxDriver
				sandbox.TemplateRemover
			}{driver, driver}})
			dest, err := svc.SandboxTarget(ctx, tenantID, targetID)
			require.NoError(t, err)
			require.NoError(t, driver.Prepare(ctx, dest, sweepImage, provider.Resources{}))
			prepared.Store(true)
			for _, key := range tc.rotation {
				view, err := svc.SetSandboxCredentialWithRevision(ctx, targetID, key, nil, nil)
				require.NoError(t, err)
				require.True(t, view.Check.OK())
			}
			require.NoError(t, svc.SweepSandboxTemplates(ctx, time.Now()))
			require.Zero(t, wrongDeletes.Load())
			var rows []sqlc.SandboxTemplate
			require.NoError(t, f.db.WithTenant(ctx, tenantID, "", func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListSandboxTemplates(ctx, sqlc.ListSandboxTemplatesParams{TenantID: tenantID, TargetID: targetID})
				return err
			}))
			if tc.wantDelete {
				require.EqualValues(t, 1, deletes.Load())
				require.Empty(t, rows)
			} else {
				require.Zero(t, deletes.Load())
				require.Len(t, rows, 1)
				require.Contains(t, rows[0].Error, "cleanup:")
			}
		})
	}
}

type templateRegistrationFault struct {
	Store
	beforeRetry func()
	committed   bool
}

func (s *templateRegistrationFault) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if s.beforeRetry == nil {
		return s.Store.WithScope(ctx, scope, fn)
	}
	retry := s.beforeRetry
	s.beforeRetry = nil
	defer retry()
	lost := errors.New("fixture: lost registration acknowledgement")
	if s.committed {
		return errors.Join(s.Store.WithScope(ctx, scope, fn), lost)
	}
	return s.Store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return errors.Join(fn(q), lost)
	})
}

func TestSandboxTemplateRegistrationRetry(t *testing.T) {
	f := newSweepFixture(t)
	for _, tc := range []struct {
		name              string
		committed, rotate bool
	}{
		{"transaction rollback", false, false},
		{"lost reply", true, false},
		{"target updated before retry", false, true},
		{"lost reply then target updated", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f.run(t, `DELETE FROM sandbox_templates WHERE target_id=$1`, f.target)
			db := &templateRegistrationFault{Store: f.db, committed: tc.committed}
			svc := NewTargetService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
			svc.box = f.box
			svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": &templateSweepDriver{}})
			target, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
			require.NoError(t, err)
			db.beforeRetry = func() {
				if tc.rotate {
					f.run(t, `UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1`, f.target, f.credential())
				}
			}
			tpl := sandbox.Template{Name: "original", Image: sweepImage, ResourceID: "created-id", Status: "building"}
			err = sandbox.RecordTemplate(ctx, svc, target, tpl)
			if tc.rotate {
				require.ErrorContains(t, err, "reconciliation required")
				require.ErrorContains(t, err, target.ID)
				require.NotContains(t, err.Error(), target.APIKey)
			} else {
				require.NoError(t, err)
			}
			var rows []sqlc.SandboxTemplate
			require.NoError(t, f.db.WithTenant(ctx, target.TenantID, "", func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListSandboxTemplates(ctx, sqlc.ListSandboxTemplatesParams{TenantID: target.TenantID, TargetID: target.ID})
				return err
			}))
			if tc.rotate && !tc.committed {
				require.Empty(t, rows)
				return
			}
			require.Len(t, rows, 1)
			require.Equal(t, tpl.ResourceID, rows[0].ResourceID)
			require.Equal(t, target.ConfigurationRevision, rows[0].RegisteredRevision)
			require.Equal(t, svc.templateScope(target, tpl.Name, tpl.Image), rows[0].ResourceScope)
		})
	}
}

func TestSandboxTemplateSweepProgress(t *testing.T) {
	f := newSweepFixture(t)
	tenantID := f.owner.tenantA
	ctx := t.Context()
	driver := &templateSweepDriver{}
	svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
	svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": driver, "cubesandbox": driver})
	svc.box = f.box
	f.run(t, `INSERT INTO custom_images (id,tenant_id,key,name) VALUES ('ci2',$1,'image','Image')`, f.owner.tenantB)
	f.run(t, `INSERT INTO custom_image_revisions (tenant_id,custom_image_id,revision,spec,spec_hash,dockerfile,approval_status)
			VALUES ($1,'ci2',1,'{}',repeat('1',64),'FROM scratch','not_required')`, f.owner.tenantB)
	f.run(t, `INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,trigger,status,image_ref)
			VALUES ('build2',$1,'ci2',1,'rv1',$2,'manual','pruned',$2)`, f.owner.tenantB, sweepImage)
	add := func(owner, driverName, endpoint string, n int) (string, []byte) {
		t.Helper()
		id := ids.New(ids.Target)
		enc, err := f.box.Seal([]byte("fixture"), sandboxCredentialPurpose(owner, id))
		require.NoError(t, err)
		f.run(t, `INSERT INTO execution_targets (id,tenant_id,name,type) VALUES ($1,$2,$1,'sandbox')`, id, owner)
		f.run(t, `INSERT INTO target_sandbox_configs (target_id,tenant_id,driver,hosting,endpoint,region,data_processor,max_concurrency,credential_enc)
				VALUES ($1,$2,$3,'self-hosted',$4,'us','self',2,$5)`, id, owner, driverName, endpoint, enc)
		dest, err := svc.SandboxTarget(ctx, owner, id)
		require.NoError(t, err)
		for i := range n {
			name := fmt.Sprintf("item-%d", i)
			require.NoError(t, svc.RecordSandboxTemplate(ctx, dest, sandbox.Template{Name: name, ResourceID: name, Image: sweepImage, Status: "ready"}))
		}
		return id, enc
	}
	add(f.owner.tenantA, "cubesandbox", sweepFirstEndpoint, 14)
	invalid, _ := add(tenantID, "e2b", sweepFirstEndpoint, 12)
	missing, original := add(tenantID, "e2b", sweepFirstEndpoint, 12)
	corrupt, repaired := add(tenantID, "e2b", sweepFirstEndpoint, 12)
	add(f.owner.tenantB, "e2b", sweepSecondEndpoint, 1)
	svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": driver})
	f.run(t, `UPDATE target_sandbox_configs SET options='{"undeclared":"value"}' WHERE target_id=$1`, invalid)
	f.run(t, `UPDATE target_sandbox_configs SET credential_enc=NULL WHERE target_id=$1`, missing)
	f.run(t, `UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1`, corrupt, []byte("bad envelope"))
	now := time.Now()
	require.NoError(t, svc.SweepSandboxTemplates(ctx, now))
	require.Empty(t, driver.endpoints)
	require.NoError(t, svc.SweepSandboxTemplates(ctx, now))
	require.Equal(t, []string{sweepSecondEndpoint}, driver.endpoints)
	var failed, audited int
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM sandbox_templates WHERE tenant_id=$1 AND status='failed' AND error LIKE 'cleanup:%'),
			(SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action='removeSandboxTemplate' AND result='failure')`, tenantID).Scan(&failed, &audited)
	}))
	require.Equal(t, sandboxTemplateCleanupBatch, failed)
	require.Equal(t, failed, audited)
	svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": driver, "cubesandbox": driver})
	f.run(t, `UPDATE target_sandbox_configs SET options='{}' WHERE target_id=$1`, invalid)
	f.run(t, `UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1`, missing, original)
	f.run(t, `UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1`, corrupt, repaired)
	require.NoError(t, svc.SweepSandboxTemplates(ctx, now.Add(time.Hour)))
	require.Len(t, driver.endpoints, 1)
	require.NoError(t, svc.SweepSandboxTemplates(ctx, now.Add(25*time.Hour)))
	require.Len(t, driver.endpoints, sandboxTemplateCleanupBatch+1)
}

func TestSandboxTemplateSweepFences(t *testing.T) {
	f := newSweepFixture(t)
	tenantID, targetID := f.owner.tenantA, f.target
	for _, tc := range []struct {
		name       string
		before     string
		during     string
		wantCall   bool
		wantStatus string
	}{
		{"destination change", "redirect", "", false, "ready"},
		{"destination round trip", "roundtrip", "", false, "ready"},
		{"credential rotation", "rotate", "", false, "ready"},
		{"settings before scan", "settings", "", true, ""},
		{"credential then settings", "credential-settings", "", true, "failed"},
		{"driver change", "driver", "", false, "ready"},
		{"legacy registration without identity", "legacy", "", false, "failed"},
		{"address changed before scan", "old-address", "", false, "failed"},
		{"unverified write after creation", "no-proof", "", true, ""},
		{"same name registered again", "replace", "", false, "ready"},
		{"build active again", "active", "", false, "ready"},
		{"registration gone", "delete", "", false, ""},
		{"new registration during success", "", "replace", true, "ready"},
		{"new registration during failure", "", "fail-replace", true, "ready"},
		{"redirect during success", "", "redirect", true, "ready"},
		{"failure", "", "fail", true, "failed"},
		{"normal", "", "", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ds := &templateSweepStore{Store: f.db}
			svc := NewTargetService(ds, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
			svc.box = f.box
			driver := &templateSweepDriver{}
			svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": driver, "cubesandbox": driver})
			move := func(to string) {
				f.run(t, `UPDATE target_sandbox_configs SET driver='e2b',endpoint=$2,credential_enc=$3 WHERE target_id=$1`, targetID, to, f.credential())
				f.run(t, `DELETE FROM sandbox_templates WHERE target_id=$1`, targetID)
			}
			record := func() {
				dest, err := svc.SandboxTarget(ctx, tenantID, targetID)
				require.NoError(t, err)
				require.NoError(t, svc.RecordSandboxTemplate(ctx, dest, sandbox.Template{Name: "same", ResourceID: "stable", Image: sweepImage, CPUCount: 2, MemoryMB: 1024, Status: "ready"}))
			}
			f.run(t, `UPDATE custom_image_builds SET status='pruned' WHERE id='build1'`)
			move(sweepFirstEndpoint)
			record()
			switch tc.before {
			case "settings", "credential-settings":
				if tc.before == "credential-settings" {
					f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", targetID, f.credential())
				}
				f.run(t, "UPDATE target_sandbox_configs SET max_concurrency=max_concurrency+1, settings='{}', region='eu', credential_enc=credential_enc WHERE target_id=$1", targetID)
			case "legacy":
				f.run(t, `UPDATE sandbox_templates SET resource_id='',resource_scope=NULL,registered_revision=0 WHERE target_id=$1`, targetID)
			case "old-address":
				f.run(t, `UPDATE target_sandbox_configs SET endpoint=$2 WHERE target_id=$1`, targetID, sweepSecondEndpoint)
			case "no-proof":
				dest, err := svc.SandboxTarget(ctx, tenantID, targetID)
				require.NoError(t, err)
				require.NoError(t, svc.RecordSandboxTemplate(ctx, dest, sandbox.Template{Name: "same", Image: "unrelated", Status: "failed"}))
			}
			ds.afterScan = func() {
				switch tc.before {
				case "redirect", "roundtrip":
					move(sweepSecondEndpoint)
					if tc.before == "roundtrip" {
						move(sweepFirstEndpoint)
					}
					record()
				case "rotate":
					f.run(t, `UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1`, targetID, f.credential())
				case "driver":
					f.run(t, `UPDATE target_sandbox_configs SET driver='cubesandbox' WHERE target_id=$1`, targetID)
				case "replace":
					record()
				case "active":
					f.run(t, `UPDATE custom_image_builds SET status='succeeded' WHERE id='build1'`)
				case "delete":
					f.run(t, `DELETE FROM sandbox_templates WHERE target_id=$1`, targetID)
				}
			}
			driver.remove = func() error {
				if driver.changed {
					return sandbox.ErrTemplateIdentity
				}
				switch tc.during {
				case "redirect":
					move(sweepSecondEndpoint)
					record()
				case "replace", "fail-replace":
					record()
				}
				if tc.during == "fail" || tc.during == "fail-replace" {
					return errors.New("retry later")
				}
				return nil
			}
			require.NoError(t, svc.SweepSandboxTemplates(ctx, time.Now()))
			if tc.wantCall {
				require.Equal(t, []string{sweepFirstEndpoint}, driver.endpoints)
			} else {
				require.Empty(t, driver.endpoints)
			}
			var rows []sqlc.SandboxTemplate
			require.NoError(t, f.db.WithTenant(ctx, tenantID, "", func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListSandboxTemplates(ctx, sqlc.ListSandboxTemplatesParams{TenantID: tenantID, TargetID: targetID})
				return err
			}))
			if tc.wantStatus == "" {
				require.Empty(t, rows)
			} else {
				require.Len(t, rows, 1)
				require.Equal(t, tc.wantStatus, rows[0].Status)
			}
		})
	}
}
