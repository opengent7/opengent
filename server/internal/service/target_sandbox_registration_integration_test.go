//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (f sweepFixture) registrationService(t *testing.T, db Store) (*TargetService, sandbox.Target) {
	t.Helper()
	svc := NewTargetService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
	svc.box = f.box
	svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": &templateSweepDriver{}})
	target, err := svc.SandboxTarget(t.Context(), f.owner.tenantA, f.target)
	require.NoError(t, err)
	return svc, target
}

func (f sweepFixture) registrations(t *testing.T) []sqlc.SandboxTemplate {
	t.Helper()
	var rows []sqlc.SandboxTemplate
	require.NoError(t, f.db.WithTenant(t.Context(), f.owner.tenantA, "", func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListSandboxTemplates(t.Context(), sqlc.ListSandboxTemplatesParams{TenantID: f.owner.tenantA, TargetID: f.target})
		return err
	}))
	return rows
}

func TestSandboxTemplateReplacementProof(t *testing.T) {
	for _, driver := range []string{"space", "e2b", "cubesandbox"} {
		t.Run(driver, func(t *testing.T) {
			testTemplateReplacementProof(t, driver)
		})
	}
}

func testTemplateReplacementProof(t *testing.T, driver string) {
	f := newSweepFixture(t)
	ctx := t.Context()
	f.run(t, "UPDATE target_sandbox_configs SET driver=$2 WHERE target_id=$1", f.target, driver)
	svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
	svc.box = f.box
	svc.SetSandboxDrivers(map[string]SandboxDriver{driver: &templateSweepDriver{}})
	target, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
	require.NoError(t, err)
	t.Run("missing_previous_job", func(t *testing.T) {
		f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
		rec := sandbox.Template{Name: "same", Image: sweepImage, ResourceID: "original", Status: "building"}
		require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
		require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
		rec.Status = "failed"
		require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
		require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
		rec.Status, rec.BuildID = "building", "next"
		require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
		require.Empty(t, f.registrations(t)[0].BuildID)
	})
	for _, status := range []string{"building", "ready", "failed"} {
		t.Run("same_id_"+status, func(t *testing.T) {
			f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
			rec := sandbox.Template{Name: "same", Image: sweepImage, ResourceID: "original", BuildID: "job", Status: "building"}
			require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			rec.Status = status
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
			rec.Status = "building"
			if status != "building" {
				require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
			}
			rec.BuildID = "next"
			if status == "failed" {
				require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
				require.Equal(t, "next", f.registrations(t)[0].BuildID)
			} else {
				require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
				require.Equal(t, "job", f.registrations(t)[0].BuildID)
			}
		})
	}
	for _, status := range []string{"failed", "ready"} {
		t.Run(status, func(t *testing.T) {
			f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
			rec := sandbox.Template{Name: "same", Image: sweepImage, ResourceID: "original", BuildID: "job", Status: "building"}
			require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			rec.Status = status
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
			rec.ResourceID, rec.BuildID, rec.Status = "replacement", "next", "building"
			require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
			require.Equal(t, "original", f.registrations(t)[0].ResourceID)
			rec.ConfirmedAbsentID = "other"
			require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
			rec.ConfirmedAbsentID = "original"
			stale := rec
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			require.Equal(t, "replacement", f.registrations(t)[0].ResourceID)
			stale.ResourceID = "third"
			require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, stale), sandbox.ErrTemplateIdentity)
			require.Equal(t, "replacement", f.registrations(t)[0].ResourceID)
		})
	}
}

func TestSandboxTemplateRegistrationFences(t *testing.T) {
	f := newSweepFixture(t)
	svc, target := f.registrationService(t, f.db)
	ctx := t.Context()
	rejected := clientinfo.With(ctx, clientinfo.Info{UserAgent: "invalid\x00"})
	create := func(id string) sandbox.Template {
		tpl := sandbox.Template{Name: "same", Image: sweepImage, ResourceID: id, BuildID: "build-" + id, Status: "building"}
		require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &tpl))
		return tpl
	}
	a := create("original")
	require.ErrorContains(t, svc.RecordSandboxTemplate(rejected, target, a), "insert audit log registerSandboxTemplate")
	require.Empty(t, f.registrations(t))

	lost := &templateRegistrationFault{Store: f.db, committed: true}
	first, _ := f.registrationService(t, lost)
	var b sandbox.Template
	lost.beforeRetry = func() {
		original := a
		original.Status = "failed"
		require.NoError(t, svc.RecordSandboxTemplate(ctx, target, original))
		b = create("replacement")
		b.ConfirmedAbsentID = original.ResourceID
		require.NoError(t, svc.RecordSandboxTemplate(ctx, target, b))
	}
	require.ErrorIs(t, sandbox.RecordTemplate(ctx, first, target, a), sandbox.ErrTemplateIdentity)
	require.Equal(t, "replacement", f.registrations(t)[0].ResourceID)
	require.NoError(t, sandbox.RecordTemplate(ctx, svc, target, b))
	ready := b
	ready.Status = "ready"
	require.ErrorContains(t, svc.RecordSandboxTemplate(rejected, target, ready), "insert audit log registerSandboxTemplate")
	require.Equal(t, "building", f.registrations(t)[0].Status)
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, ready))
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, ready))
	for _, stale := range []sandbox.Template{a, b, {Name: b.Name, Image: b.Image, ResourceID: b.ResourceID, BuildID: b.BuildID, Status: "failed"}} {
		require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, stale), sandbox.ErrTemplateIdentity)
	}
	require.Equal(t, "ready", f.registrations(t)[0].Status)
	attempted := create("fresh")
	altered := target
	altered.Endpoint = sweepSecondEndpoint
	require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, altered, attempted), sandbox.ErrTemplateIdentity)
	altered = target
	altered.TenantID = f.owner.tenantB
	require.Error(t, svc.RecordSandboxTemplate(ctx, altered, attempted))

	failed := create("fresh")
	failed.ConfirmedAbsentID = b.ResourceID
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, failed))
	require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, ready), sandbox.ErrTemplateIdentity)
	failed.Status, failed.Error = "failed", "sensitive provider error "+target.APIKey
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, failed))
	require.NotContains(t, f.registrations(t)[0].Error, target.APIKey)
	var count int
	var unsafe bool
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: target.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*),bool_or(params_digest - 'driver' - 'revision' - 'status' <> '{}'::jsonb OR params_digest->>'driver'<>'e2b')
            FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action='registerSandboxTemplate'`, target.TenantID, target.ID).Scan(&count, &unsafe)
	}))
	require.Equal(t, 6, count)
	require.False(t, unsafe)
	f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
	require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, failed), sandbox.ErrTemplateIdentity)
	require.Empty(t, f.registrations(t))
}

func TestSandboxTemplatePublicationLease(t *testing.T) {
	f := newSweepFixture(t)
	svc, target := f.registrationService(t, f.db)
	ctx := t.Context()
	publication := func(id string) sandbox.Template {
		t.Helper()
		rec := sandbox.Template{Name: "image", Image: sweepImage, Status: "building", BuildID: id, ResourceAccount: "account"}
		require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
		return rec
	}
	writer, stale := publication("first"), publication("stale")
	rejected := clientinfo.With(ctx, clientinfo.Info{UserAgent: "invalid\x00"})
	require.ErrorContains(t, svc.RecordSandboxTemplate(rejected, target, writer), "insert audit log registerSandboxTemplate")
	require.Empty(t, f.registrations(t))
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, writer))
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, writer))
	observer := publication("second")
	require.True(t, observer.Prior.Publishing)
	before := f.registrations(t)[0]
	for _, other := range []sandbox.Template{stale, observer, {Name: writer.Name, Image: sweepImage}} {
		for _, status := range []string{"building", "ready", "failed"} {
			other.Status = status
			require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, other), sandbox.ErrTemplateIdentity)
		}
	}
	require.Equal(t, before, f.registrations(t)[0])
	require.Equal(t, 1, f.templateRegistrationAudits(t))
	writer.ResourceID = "first-id"
	require.ErrorContains(t, svc.RecordSandboxTemplate(rejected, target, writer), "insert audit log registerSandboxTemplate")
	require.Equal(t, before, f.registrations(t)[0])

	f.run(t, "UPDATE sandbox_templates SET updated_at=now()-interval '11 minutes' WHERE target_id=$1", f.target)
	retry := publication("retry")
	require.False(t, retry.Prior.Publishing)
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, retry))
	require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, writer), sandbox.ErrTemplateIdentity)
	retry.ResourceID = "verified-id"
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, retry))
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, retry))
	retry.Status = "ready"
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, retry))
	require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, writer), sandbox.ErrTemplateIdentity)
	row := f.registrations(t)[0]
	require.Equal(t, retry.ResourceID, row.ResourceID)
	require.Equal(t, retry.BuildID, row.BuildID)
	require.Equal(t, retry.Status, row.Status)
	require.Equal(t, 4, f.templateRegistrationAudits(t))
}

type interruptedRegistration struct {
	*TargetService
	committed bool
}

func (r interruptedRegistration) RecordSandboxTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	if r.committed {
		if err := r.TargetService.RecordSandboxTemplate(ctx, t, tpl); err != nil {
			return err
		}
	}
	return errors.New("lost acknowledgement")
}

func TestSandboxTemplateWaitingRecovery(t *testing.T) {
	f := newSweepFixture(t)
	for _, mode := range []string{"committed", "concurrency changed", "unbound", "other build", "other template", "credential changed", "contradictory template", "contradictory job", "building", "ready", "failed", "error", "expired claim", "concurrent recovery"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var created, starts, polls atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					if created.Load() == 0 {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					id := "original"
					if mode == "other template" {
						id = "other"
					}
					_, _ = fmt.Fprintf(w, `{"templateID":%q}`, id)
				case r.Method == http.MethodPost && r.URL.Path == "/v3/templates":
					if created.Add(1) > 1 {
						w.WriteHeader(http.StatusConflict)
						return
					}
					_, _ = w.Write([]byte(`{"templateID":"original","buildID":"job"}`))
				case r.URL.Path == "/templates/original" || r.URL.Path == "/templates/other":
					if mode == "contradictory template" {
						_, _ = w.Write([]byte(`{"builds":[{"templateID":"other","buildID":"job","status":"waiting"}]}`))
						return
					}
					build, status := "job", "waiting"
					switch mode {
					case "other build":
						build = "other"
					case "building", "ready", "failed", "error":
						status = mode
					}
					_, _ = fmt.Fprintf(w, `{"builds":[{"buildID":%q,"status":%q}]}`, build, status)
				case r.Method == http.MethodPost && r.URL.Path == "/v2/templates/original/builds/job":
					if starts.Add(1) == 1 && mode == "concurrent recovery" {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
						}
					}
					w.WriteHeader(http.StatusNoContent)
				case r.URL.Path == "/templates/original/builds/job/status":
					polls.Add(1)
					if mode == "error" || mode == "failed" {
						_, _ = fmt.Fprintf(w, `{"status":%q,"buildID":"job","reason":{"message":"original failure"}}`, mode)
						return
					}
					if mode == "contradictory job" {
						_, _ = w.Write([]byte(`{"status":"ready","buildID":"other"}`))
						return
					}
					_, _ = w.Write([]byte(`{"status":"ready","buildID":"job","templateID":"original"}`))
				default:
					t.Errorf("unexpected template request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer remote.Close()
			f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
			f.run(t, "UPDATE target_sandbox_configs SET endpoint=$2 WHERE target_id=$1", f.target, remote.URL)
			svc, target := f.registrationService(t, f.db)
			d := &e2b.Driver{HTTP: remote.Client(), Templates: interruptedRegistration{svc, mode != "unbound"}, PollInterval: time.Millisecond}
			require.ErrorContains(t, d.Prepare(ctx, target, sweepImage, provider.Resources{}), "reconciliation required")
			require.Zero(t, starts.Load())
			switch mode {
			case "credential changed":
				f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", f.target, f.credential())
			case "concurrency changed":
				f.run(t, "UPDATE target_sandbox_configs SET max_concurrency=max_concurrency+1 WHERE target_id=$1", f.target)
			}
			second, fresh := f.registrationService(t, f.db)
			d.Templates = second
			if mode == "expired claim" {
				row := f.registrations(t)[0]
				rec := sandbox.Template{Name: row.Name, Image: sweepImage, ResourceID: row.ResourceID, BuildID: row.BuildID, CPUCount: int64(row.CpuCount), MemoryMB: int64(row.MemoryMb)}
				rejected := clientinfo.With(ctx, clientinfo.Info{UserAgent: "invalid\x00"})
				require.ErrorContains(t, svc.ClaimSandboxTemplateBuild(rejected, target, rec), "insert audit log startSandboxTemplateBuild")
				require.NoError(t, svc.ClaimSandboxTemplateBuild(ctx, target, rec))
				f.run(t, "UPDATE sandbox_templates SET build_start_until=now()-interval '1 second' WHERE target_id=$1", f.target)
			}
			var err error
			if mode == "concurrent recovery" {
				done := make(chan error, 1)
				go func() { done <- d.Prepare(ctx, fresh, sweepImage, provider.Resources{}) }()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				peer := &e2b.Driver{HTTP: remote.Client(), Templates: svc}
				peerErr := peer.Prepare(ctx, target, sweepImage, provider.Resources{})
				close(release)
				require.ErrorContains(t, peerErr, "already claimed")
				err = <-done
			} else {
				err = d.Prepare(ctx, fresh, sweepImage, provider.Resources{})
			}
			require.EqualValues(t, 1, created.Load())
			require.NoError(t, ctx.Err())
			switch mode {
			case "unbound", "other build", "other template", "credential changed":
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.ErrorContains(t, err, "reconciliation required")
				require.Zero(t, polls.Load())
				require.Zero(t, starts.Load())
				return
			case "contradictory template", "contradictory job":
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Equal(t, "building", f.registrations(t)[0].Status)
				if mode == "contradictory template" {
					require.Zero(t, starts.Load())
				}
				return
			case "failed", "error":
				require.ErrorContains(t, err, "original failure")
				require.Zero(t, starts.Load())
				failed := f.registrations(t)[0]
				require.Equal(t, "failed", failed.Status)
				require.Equal(t, "original", failed.ResourceID)
				require.Equal(t, "job", failed.BuildID)
				require.ErrorContains(t, d.Prepare(ctx, fresh, sweepImage, provider.Resources{}), "409")
				require.EqualValues(t, 2, created.Load())
				require.Equal(t, failed, f.registrations(t)[0])
				return
			case "building", "ready":
				require.Zero(t, starts.Load())
			default:
				require.EqualValues(t, 1, starts.Load())
			}
			require.NoError(t, err)
			row := f.registrations(t)[0]
			require.Equal(t, "ready", row.Status)
			require.Equal(t, "original", row.ResourceID)
			require.Equal(t, "job", row.BuildID)
		})
	}
}

func TestSandboxTemplateResumeAfterCommit(t *testing.T) {
	t.Run("same configuration", func(t *testing.T) { testTemplateResumeAfterCommit(t, false) })
	t.Run("settings updated", func(t *testing.T) { testTemplateResumeAfterCommit(t, true) })
}

func testTemplateResumeAfterCommit(t *testing.T, changeSettings bool) {
	t.Helper()
	f := newSweepFixture(t)
	for _, driver := range []string{"cubesandbox", "space", "daytona"} {
		t.Run(driver, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var created, starts, polls, cubeAliases atomic.Int32
			snapshotName, _, _, _ := daytona.SnapshotName(sweepImage, "", provider.Resources{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case driver == "daytona" && r.URL.Path == "/api-keys/current":
					_, _ = w.Write([]byte(`{"organizationId":"org"}`))
				case r.Method == http.MethodPost && (r.URL.Path == "/templates" || r.URL.Path == "/v3/templates" || r.URL.Path == "/snapshots"):
					created.Add(1)
					if driver == "daytona" {
						_, _ = fmt.Fprintf(w, `{"name":%q,"id":"resource","state":"pending"}`, snapshotName)
					} else {
						_, _ = w.Write([]byte(`{"templateID":"resource","jobID":"job","buildID":"job"}`))
					}
				case driver == "space" && r.Method == http.MethodPost && r.URL.Path == "/v2/templates/resource/builds/job":
					starts.Add(1)
					w.WriteHeader(http.StatusAccepted)
				case driver == "space" && r.URL.Path == "/templates/resource/builds/job/status" && starts.Load() == 0:
					_, _ = w.Write([]byte(`{"templateID":"resource","buildID":"job","status":"waiting"}`))
				case created.Load() == 0 || driver == "space" && starts.Load() == 0:
					w.WriteHeader(http.StatusNotFound)
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					if driver == "cubesandbox" && cubeAliases.Add(1) == 1 {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(`{"templateID":"resource"}`))
				case r.URL.Path == "/templates/resource" || r.URL.Path == "/templates/resource/builds/job/status":
					_, _ = w.Write([]byte(`{"templateID":"resource","buildID":"job","status":"ready"}`))
				case r.URL.Path == "/snapshots/"+snapshotName && r.Method == http.MethodGet:
					state := "active"
					if polls.Add(1) == 1 {
						state = "pending"
					}
					_, _ = fmt.Fprintf(w, `{"name":%q,"id":"resource","state":%q}`, snapshotName, state)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			hosting := "self-hosted"
			if driver == "daytona" {
				hosting = "saas"
			}
			f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
			f.run(t, "UPDATE target_sandbox_configs SET driver=$2,endpoint=$3,hosting=$4 WHERE target_id=$1", f.target, driver, server.URL, hosting)
			prepare := func(interrupt bool) error {
				svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
				svc.box = f.box
				var recorder sandbox.TemplateRecorder = svc
				if interrupt {
					recorder = interruptedRegistration{svc, true}
				}
				drivers := map[string]SandboxDriver{
					"cubesandbox": &cubesandbox.Driver{HTTP: server.Client(), Templates: recorder, PollInterval: time.Millisecond},
					"space":       &space.Driver{HTTP: server.Client(), Templates: recorder, PollInterval: time.Millisecond},
					"daytona":     &daytona.Driver{HTTP: server.Client(), Templates: recorder, PollInterval: time.Millisecond},
				}
				svc.SetSandboxDrivers(drivers)
				target, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
				require.NoError(t, err)
				preparer, ok := drivers[driver].(sandbox.TemplatePreparer)
				require.True(t, ok)
				return preparer.Prepare(ctx, target, sweepImage, provider.Resources{})
			}
			require.ErrorContains(t, prepare(true), "reconciliation required")
			before := f.registrations(t)
			require.Len(t, before, 1)
			require.Equal(t, "building", before[0].Status)
			if changeSettings {
				f.run(t, "UPDATE target_sandbox_configs SET max_concurrency=max_concurrency+1 WHERE target_id=$1", f.target)
			}
			require.NoError(t, prepare(false))
			require.NoError(t, prepare(false))
			after := f.registrations(t)
			require.Len(t, after, 1)
			require.Equal(t, "ready", after[0].Status)
			require.Equal(t, "resource", after[0].ResourceID)
			require.Equal(t, before[0].BuildID, after[0].BuildID)
			require.Equal(t, before[0].ResourceScope, after[0].ResourceScope)
			require.EqualValues(t, 1, created.Load())
			if driver == "space" {
				require.EqualValues(t, 1, starts.Load())
			}
			var building, ready int
			require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: f.owner.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE params_digest->>'status'='building'),
					count(*) FILTER (WHERE params_digest->>'status'='ready')
					FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action='registerSandboxTemplate'
					AND params_digest->>'driver'=$3`, f.owner.tenantA, f.target, driver).Scan(&building, &ready)
			}))
			require.Equal(t, 1, building)
			require.Equal(t, 1, ready)
		})
	}
}

func TestSandboxTemplateDaytonaRotation(t *testing.T) {
	f := newSweepFixture(t)
	for _, state := range []string{"inactive", "build_failed", "pending", "cleanup"} {
		for _, change := range []string{"settings", "same organization", "other organization", "unknown organization"} {
			t.Run(state+"/"+change, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var created, activated, deleted, reads atomic.Int32
				var rotated atomic.Bool
				name, _, _, _ := daytona.SnapshotName(sweepImage, "", provider.Resources{})
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /api-keys/current":
						org := "a"
						if rotated.Load() && change == "other organization" {
							org = "b"
						}
						if rotated.Load() && change == "unknown organization" {
							org = ""
						}
						_, _ = fmt.Fprintf(w, `{"organizationId":%q}`, org)
					case "GET /snapshots/" + name:
						reads.Add(1)
						if created.Load() == deleted.Load() {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						status := "active"
						if rotated.Load() && created.Load() == 1 && activated.Load() == 0 && state != "pending" {
							status = state
						}
						_, _ = fmt.Fprintf(w, `{"name":%q,"imageName":%q,"id":"snap%d","state":%q}`, name, sweepImage, created.Load(), status)
					case "GET /snapshots/snap1":
						w.WriteHeader(http.StatusNotFound)
					case "GET /sandbox":
						_, _ = w.Write([]byte(`{"items":[]}`))
					case "POST /snapshots":
						_, _ = fmt.Fprintf(w, `{"name":%q,"imageName":%q,"id":"snap%d","state":"pending"}`, name, sweepImage, created.Add(1))
					case "POST /snapshots/snap1/activate":
						activated.Add(1)
						w.WriteHeader(http.StatusNoContent)
					case "DELETE /snapshots/snap1":
						deleted.Add(1)
						w.WriteHeader(http.StatusNoContent)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer remote.Close()
				f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
				f.run(t, "UPDATE target_sandbox_configs SET driver='daytona',endpoint=$2,hosting='saas', credential_enc=$3 WHERE target_id=$1", f.target, remote.URL, f.credential())
				svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
				svc.box = f.box
				driver := &daytona.Driver{HTTP: remote.Client(), Templates: svc, PollInterval: time.Millisecond}
				svc.SetSandboxDrivers(map[string]SandboxDriver{"daytona": driver})
				prepare := func() error {
					dest, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
					require.NoError(t, err)
					return driver.Prepare(ctx, dest, sweepImage, provider.Resources{})
				}
				require.NoError(t, prepare())
				if state == "cleanup" {
					f.run(t, "UPDATE sandbox_templates SET status='failed',error='cleanup: unavailable' WHERE target_id=$1", f.target)
					if change != "settings" {
						f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", f.target, f.credential())
					}
					before := reads.Load()
					require.ErrorIs(t, prepare(), sandbox.ErrTemplateIdentity)
					require.Equal(t, before, reads.Load())
					require.EqualValues(t, 1, created.Load())
					require.Zero(t, activated.Load())
					require.Zero(t, deleted.Load())
					return
				}
				switch state {
				case "build_failed":
					f.run(t, "UPDATE sandbox_templates SET status='failed' WHERE target_id=$1", f.target)
				case "pending":
					f.run(t, "UPDATE sandbox_templates SET status='building' WHERE target_id=$1", f.target)
				}
				rotated.Store(true)
				before := f.registrations(t)[0]
				if change != "settings" {
					f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", f.target, f.credential())
				}
				f.run(t, "UPDATE target_sandbox_configs SET max_concurrency=max_concurrency+1 WHERE target_id=$1", f.target)
				err := prepare()
				if change == "other organization" || change == "unknown organization" {
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
					require.Equal(t, before, f.registrations(t)[0])
					require.NoError(t, svc.SweepSandboxTemplates(ctx, time.Now()))
					require.Len(t, f.registrations(t), 1)
					require.Zero(t, activated.Load())
					require.Zero(t, deleted.Load())
					require.EqualValues(t, 1, created.Load())
					return
				}
				require.NoError(t, err)
				after := f.registrations(t)[0]
				require.Equal(t, "ready", after.Status)
				switch state {
				case "inactive":
					require.EqualValues(t, 1, activated.Load())
					require.Equal(t, "snap1", after.ResourceID)
				case "build_failed":
					require.EqualValues(t, 1, deleted.Load())
					require.Equal(t, "snap2", after.ResourceID)
				case "pending":
					require.Equal(t, "snap1", after.ResourceID)
					require.Greater(t, after.RegisteredRevision, before.RegisteredRevision)
				}
			})
		}
	}
}

func TestSandboxTemplateStartReplyLost(t *testing.T) {
	f := newSweepFixture(t)
	for _, driver := range []string{"space", "e2b"} {
		for _, reply := range []string{"EOF", "503"} {
			t.Run(driver+"/"+reply, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				var creates, starts atomic.Int32
				var published atomic.Bool
				var state atomic.Value
				state.Store("unavailable")
				polling := make(chan struct{}, 2)
				release := make(chan struct{})
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
						if !published.Load() {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						_, _ = w.Write([]byte(`{"templateID":"original"}`))
					case r.Method == http.MethodPost && r.URL.Path == "/v3/templates":
						if creates.Add(1) > 1 {
							_, _ = w.Write([]byte(`{"templateID":"replacement","buildID":"new-job"}`))
							return
						}
						_, _ = w.Write([]byte(`{"templateID":"original","buildID":"job"}`))
					case r.Method == http.MethodPost && r.URL.Path == "/v2/templates/original/builds/job":
						starts.Add(1)
						if reply == "EOF" {
							panic(http.ErrAbortHandler)
						}
						w.WriteHeader(http.StatusServiceUnavailable)
					case driver == "e2b" && r.Method == http.MethodGet && r.URL.Path == "/templates/original":
						_, _ = fmt.Fprintf(w, `{"templateID":"original","builds":[{"buildID":"job","status":%q}]}`, state.Load().(string))
					case r.URL.Path == "/templates/original/builds/job/status":
						status := state.Load().(string)
						switch status {
						case "unavailable":
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						case "building":
							polling <- struct{}{}
							select {
							case <-release:
							case <-r.Context().Done():
								return
							}
						}
						_, _ = fmt.Fprintf(w, `{"templateID":"original","buildID":"job","status":%q}`, status)
					default:
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer remote.Close()
				f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
				f.run(t, "UPDATE target_sandbox_configs SET driver=$2,endpoint=$3 WHERE target_id=$1", f.target, driver, remote.URL)
				prepare := func() error {
					svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
					svc.box = f.box
					drivers := map[string]SandboxDriver{
						"space": &space.Driver{HTTP: remote.Client(), Templates: svc, PollInterval: time.Millisecond},
						"e2b":   &e2b.Driver{HTTP: remote.Client(), Templates: svc, PollInterval: time.Millisecond},
					}
					svc.SetSandboxDrivers(drivers)
					target, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
					if err != nil {
						return err
					}
					return drivers[driver].(sandbox.TemplatePreparer).Prepare(ctx, target, sweepImage, provider.Resources{})
				}
				require.Error(t, prepare())
				before := f.registrations(t)
				require.Len(t, before, 1)
				require.Error(t, prepare())
				require.EqualValues(t, 1, creates.Load(), "duplicate create after lost %s, original registration was %s", reply, before[0].Status)
				require.Equal(t, "building", before[0].Status)
				state.Store("waiting")
				require.ErrorContains(t, prepare(), "already claimed")
				state.Store("ready")
				require.ErrorIs(t, prepare(), sandbox.ErrTemplateIdentity)
				require.Equal(t, "building", f.registrations(t)[0].Status)
				state.Store("building")
				results := make(chan error, 2)
				for range 2 {
					go func() { results <- prepare() }()
				}
				for range 2 {
					select {
					case <-polling:
					case err := <-results:
						t.Fatalf("returned before publication: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				published.Store(true)
				state.Store("ready")
				close(release)
				for range 2 {
					require.NoError(t, <-results)
				}
				rows := f.registrations(t)
				require.Len(t, rows, 1)
				row := rows[0]
				require.Equal(t, "ready", row.Status)
				require.Equal(t, "original", row.ResourceID)
				require.Equal(t, "job", row.BuildID)
				require.Equal(t, before[0].ResourceScope, row.ResourceScope)
				require.EqualValues(t, 1, creates.Load())
				require.EqualValues(t, 1, starts.Load())
				var building, ready, failed, claimed int
				require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: f.owner.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					return tx.QueryRow(ctx, `SELECT
						count(*) FILTER (WHERE action='registerSandboxTemplate' AND params_digest->>'status'='building'),
						count(*) FILTER (WHERE action='registerSandboxTemplate' AND params_digest->>'status'='ready'),
						count(*) FILTER (WHERE action='registerSandboxTemplate' AND params_digest->>'status'='failed'),
						count(*) FILTER (WHERE action='startSandboxTemplateBuild')
						FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND (params_digest->>'revision')::bigint=$3`,
						f.owner.tenantA, f.target, row.RegisteredRevision).Scan(&building, &ready, &failed, &claimed)
				}))
				require.Equal(t, []int{1, 1, 0, 1}, []int{building, ready, failed, claimed})
			})
		}
	}
}

func TestSandboxTemplateFailedBuildFences(t *testing.T) {
	f := newSweepFixture(t)
	for _, mode := range []string{"waiting", "building", "ready", "claim", "claim SQL", "late ready", "replay", "new job"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var starts, creates atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					_, _ = fmt.Fprint(w, `{"templateID":"original"}`)
				case r.URL.Path == "/templates/original":
					_, _ = fmt.Fprintf(w, `{"builds":[{"buildID":"job","status":%q}]}`, mode)
				case r.URL.Path == "/v2/templates/original/builds/job":
					starts.Add(1)
					w.WriteHeader(http.StatusAccepted)
				case r.URL.Path == "/v3/templates":
					creates.Add(1)
					w.WriteHeader(http.StatusConflict)
				case r.URL.Path == "/templates/original/builds/job/status":
					_, _ = fmt.Fprint(w, `{"status":"ready","buildID":"job"}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer remote.Close()
			f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
			f.run(t, "UPDATE target_sandbox_configs SET endpoint=$2 WHERE target_id=$1", f.target, remote.URL)
			svc, target := f.registrationService(t, f.db)
			name, cpu, memory := e2b.TemplateName(sweepImage, provider.Resources{})
			rec := sandbox.Template{Name: name, Image: sweepImage, CPUCount: cpu, MemoryMB: memory, ResourceID: "original", BuildID: "job", Status: "building"}
			require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &rec))
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			require.NoError(t, svc.ClaimSandboxTemplateBuild(ctx, target, rec))
			f.run(t, "UPDATE sandbox_templates SET build_start_until=now()-interval '1 second' WHERE target_id=$1", f.target)
			rec.Status = "failed"
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, rec))
			before := f.registrations(t)[0]
			switch mode {
			case "claim":
				require.ErrorIs(t, svc.ClaimSandboxTemplateBuild(ctx, target, rec), sandbox.ErrTemplateIdentity)
			case "claim SQL":
				var n int64
				require.NoError(t, f.db.WithTenant(ctx, target.TenantID, "", func(q *sqlc.Queries) error {
					var err error
					n, err = q.ClaimSandboxTemplateBuild(ctx, sqlc.ClaimSandboxTemplateBuildParams{TenantID: target.TenantID, TargetID: target.ID, Name: name, ResourceID: rec.ResourceID, BuildID: rec.BuildID})
					return err
				}))
				require.Zero(t, n)
			case "late ready":
				rec.Status = "ready"
				require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
			case "replay", "new job":
				next := rec
				require.NoError(t, sandbox.ObserveTemplate(ctx, svc, target, &next))
				next.Status = "building"
				if mode == "replay" {
					require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, next), sandbox.ErrTemplateIdentity)
					break
				}
				next.BuildID = "retry"
				require.NoError(t, svc.RecordSandboxTemplate(ctx, target, next))
				require.NoError(t, svc.ClaimSandboxTemplateBuild(ctx, target, next))
				rec.Status = "ready"
				require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, rec), sandbox.ErrTemplateIdentity)
				require.ErrorIs(t, svc.ClaimSandboxTemplateBuild(ctx, target, rec), sandbox.ErrTemplateIdentity)
				next.Status = "ready"
				require.NoError(t, svc.RecordSandboxTemplate(ctx, target, next))
				got := f.registrations(t)[0]
				require.Equal(t, "retry", got.BuildID)
				require.Equal(t, "ready", got.Status)
				return
			default:
				d := &e2b.Driver{HTTP: remote.Client(), Templates: svc}
				err := d.Prepare(ctx, target, sweepImage, provider.Resources{})
				require.Zero(t, starts.Load())
				require.Zero(t, creates.Load())
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			}
			require.Equal(t, before, f.registrations(t)[0])
		})
	}
}

func TestSandboxTemplatePublicationAndSweep(t *testing.T) {
	f := newSweepFixture(t)
	for _, driver := range []string{"e2b", "space", "cubesandbox"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			var creates, starts, deletes, foreignReads atomic.Int32
			f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
			var alias atomic.Value
			var gone atomic.Bool
			alias.Store("")
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					id := alias.Load().(string)
					if id == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = fmt.Fprintf(w, `{"templateID":%q}`, id)
				case r.Method == "POST" && (r.URL.Path == "/v3/templates" || r.URL.Path == "/templates"):
					if creates.Add(1) > 1 {
						w.WriteHeader(http.StatusConflict)
						return
					}
					_, _ = fmt.Fprint(w, `{"templateID":"original","buildID":"job","jobID":"job"}`)
				case r.Method == "POST" && r.URL.Path == "/v2/templates/original/builds/job":
					starts.Add(1)
					w.WriteHeader(http.StatusAccepted)
				case r.Method == "DELETE":
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				case r.Method == "GET" && r.URL.Path == "/templates/other":
					foreignReads.Add(1)
					_, _ = fmt.Fprint(w, `{"templateID":"other","buildID":"new","status":"ready","builds":[{"buildID":"new","status":"ready"}]}`)
				case r.Method == "GET" && (r.URL.Path == "/templates/original/builds/job/status" || r.URL.Path == "/templates/original" && driver != "space"):
					if gone.Load() {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = fmt.Fprint(w, `{"templateID":"original","buildID":"job","status":"ready","builds":[{"buildID":"job","status":"ready"}]}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer remote.Close()
			f.run(t, "UPDATE target_sandbox_configs SET endpoint=$2, driver=$3 WHERE target_id=$1", f.target, remote.URL, driver)
			svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
			svc.box = f.box
			drivers := map[string]SandboxDriver{
				"cubesandbox": &cubesandbox.Driver{HTTP: remote.Client(), Templates: svc},
				"e2b":         &e2b.Driver{HTTP: remote.Client(), Templates: svc},
				"space":       &space.Driver{HTTP: remote.Client(), Templates: svc},
			}
			svc.SetSandboxDrivers(drivers)
			target, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
			require.NoError(t, err)
			prepare := func() error {
				return drivers[driver].(sandbox.TemplatePreparer).Prepare(ctx, target, sweepImage, provider.Resources{})
			}
			for _, id := range []string{"", "", "other"} {
				alias.Store(id)
				require.ErrorIs(t, prepare(), sandbox.ErrTemplateIdentity)
				require.Equal(t, "building", f.registrations(t)[0].Status)
			}
			alias.Store("original")
			require.NoError(t, prepare())
			ready := f.registrations(t)[0]
			require.Equal(t, "ready", ready.Status)
			alias.Store("")
			require.ErrorIs(t, prepare(), sandbox.ErrTemplateIdentity)
			require.Equal(t, ready, f.registrations(t)[0])
			require.EqualValues(t, 1, creates.Load())
			if driver == "cubesandbox" {
				require.Zero(t, starts.Load())
			} else {
				require.EqualValues(t, 1, starts.Load())
			}
			now := time.Now()
			require.NoError(t, svc.SweepSandboxTemplates(ctx, now))
			rows := f.registrations(t)
			require.Len(t, rows, 1)
			require.Contains(t, rows[0].Error, "cleanup:")
			require.Equal(t, ready.ResourceID, rows[0].ResourceID)
			require.Equal(t, ready.BuildID, rows[0].BuildID)
			f.run(t, "UPDATE custom_image_builds SET status='succeeded' WHERE id='build1'")
			defer f.run(t, "UPDATE custom_image_builds SET status='pruned' WHERE id='build1'")
			for _, aliasID := range []string{"other", "original", ""} {
				alias.Store(aliasID)
				require.ErrorIs(t, prepare(), sandbox.ErrTemplateIdentity, aliasID)
				require.Equal(t, rows, f.registrations(t))
				require.EqualValues(t, 1, creates.Load())
			}
			f.run(t, "UPDATE custom_image_builds SET status='pruned' WHERE id='build1'")
			gone.Store(true)
			require.NoError(t, svc.SweepSandboxTemplates(ctx, now.Add(25*time.Hour)))
			require.Empty(t, f.registrations(t))
			require.Zero(t, deletes.Load())

			gone.Store(false)
			alias.Store("original")
			republished := sandbox.Template{
				Name: ready.Name, Image: ready.Image, CPUCount: int64(ready.CpuCount), MemoryMB: int64(ready.MemoryMb),
				ResourceID: ready.ResourceID, BuildID: ready.BuildID, Status: "ready",
			}
			require.NoError(t, svc.RecordSandboxTemplate(ctx, target, republished))
			proof := f.registrations(t)[0]
			f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", f.target, f.credential())
			target, err = svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
			require.NoError(t, err)
			require.NoError(t, prepare())
			for _, id := range []string{"other", ""} {
				alias.Store(id)
				require.ErrorIs(t, prepare(), sandbox.ErrTemplateIdentity)
			}
			require.Equal(t, proof, f.registrations(t)[0])
			require.Zero(t, foreignReads.Load())
			require.EqualValues(t, 1, creates.Load())
			require.Zero(t, deletes.Load())
		})
	}
}

type lostVercelReply struct {
	*TargetService
	calls atomic.Int32
}

func (r *lostVercelReply) RecordSandboxTemplate(ctx context.Context, target sandbox.Target, rec sandbox.Template) error {
	if err := r.TargetService.RecordSandboxTemplate(ctx, target, rec); err != nil {
		return err
	}
	if r.calls.Add(1) == 1 {
		return errors.New("lost cache acknowledgement")
	}
	return nil
}

func TestSandboxTemplateVercelRecovery(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{
		"cache parallel", "cache runtime", "republish ready", "republish failed", "republish error", "confirmation failed",
		"hidden tag", "status retry", "legacy retry", "late failure", "late success", "after retry",
		"unbound after failure", "unbound during retry", "cache lost reply", "cache after rotation", "cache reuse",
		"publication settings", "publication settings lost reply", "publication settings expired", "publication ready", "publication failed", "publication lost reply", "publication timeout",
		"rotation failed", "rotation building", "rotation settings",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newSweepFixture(t)
			cloud := verceltest.New(t.TempDir())
			t.Cleanup(cloud.Close)
			var hidden, missing, uploaded atomic.Bool
			pushing, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			var probes, deletes atomic.Int32
			vcr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/manifests/") {
					if missing.Load() && r.Method == http.MethodHead {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if r.Method == http.MethodPut && missing.CompareAndSwap(true, false) {
						close(pushing)
						<-resume
						if mode == "republish error" {
							w.WriteHeader(http.StatusForbidden)
							return
						}
					}
					if mode == "confirmation failed" {
						if r.Method == http.MethodPut {
							uploaded.Store(true)
						}
						if r.Method == http.MethodHead && uploaded.CompareAndSwap(true, false) {
							w.WriteHeader(http.StatusForbidden)
							return
						}
					}
				}
				if hidden.Load() && r.Method == http.MethodHead {
					if strings.Contains(r.URL.Path, "/manifests/ci-") {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if strings.Contains(r.URL.Path, "/manifests/sha256:") {
						probes.Add(1)
					}
				}
				if r.Method == http.MethodDelete {
					deletes.Add(1)
				}
				cloud.VCR.Config.Handler.ServeHTTP(w, r)
			}))
			defer vcr.Close()
			defer release()
			ctx := t.Context()
			cipher, err := f.box.Seal([]byte(cloud.Token), sandboxCredentialPurpose(f.owner.tenantA, f.target))
			require.NoError(t, err)
			f.run(t, `UPDATE target_sandbox_configs SET endpoint=$2, credential_enc=$3, driver='vercel', hosting='saas',
				options=jsonb_build_object('team_id', $4::text, 'project_id', $5::text) WHERE target_id=$1`,
				f.target, cloud.API.URL, cipher, cloud.TeamID, cloud.ProjectID)
			img, err := random.Image(256, 1)
			require.NoError(t, err)
			ref, err := name.ParseReference(verceltest.Host(cloud.Source)+"/tenant/image:test", name.Insecure)
			require.NoError(t, err)
			require.NoError(t, remote.Write(ref, img, remote.WithContext(ctx)))
			digest, err := img.Digest()
			require.NoError(t, err)
			image := ref.Context().Digest(digest.String()).Name()
			f.run(t, `UPDATE custom_image_builds SET status='succeeded',image_ref=$1 WHERE id='build1'`, image)
			svc := NewTargetService(f.db, audit.NewRecorder(clock.Real{}), clock.Real{}, InstallInfo{}, nil)
			svc.box = f.box
			newDriver := func() *vercel.Driver {
				return &vercel.Driver{Allow: []string{"hub.example.net:7446"}, HTTP: cloud.API.Client(), Registry: verceltest.Host(vcr), RegistryInsecure: true, PollInterval: time.Millisecond, Templates: svc}
			}
			d := newDriver()
			svc.SetSandboxDrivers(map[string]SandboxDriver{"vercel": d})
			dest, err := svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
			require.NoError(t, err)
			req := provider.EnsureRequest{
				Instance: provider.Instance{ID: "ins_test", TenantID: f.owner.tenantA, TargetID: f.target},
				Image:    image, AllowCreateData: true, RegistryAuth: &provider.RegistryAuth{Username: "test", Password: "fixture"},
			}
			if strings.HasPrefix(mode, "publication ") || strings.HasPrefix(mode, "rotation ") {
				testVercelPublication(t, mode, f, cloud, svc, dest, req, newDriver)
				require.EqualValues(t, 1, deletes.Load())
				return
			}
			switch mode {
			case "late failure", "late success", "after retry", "unbound after failure", "unbound during retry":
				testVercelConcurrentPreparation(t, mode, f, cloud, svc, dest, req, newDriver)
				return
			}
			if mode == "confirmation failed" {
				require.ErrorContains(t, d.Ensure(ctx, dest, req), provider.CodeImagePrepareFailed)
				prior := f.registrations(t)
				require.Len(t, prior, 1)
				require.Empty(t, prior[0].ResourceID)
				require.Equal(t, "failed", prior[0].Status)
				require.ErrorContains(t, newDriver().Ensure(ctx, dest, req), provider.CodeImagePrepareFailed)
				require.Nil(t, cloud.Get(vercel.SandboxName(req.Instance.ID)))
				require.Equal(t, prior, f.registrations(t))
				return
			}
			if mode == "cache runtime" {
				req.RegistryAuth = nil
				require.NoError(t, d.Prepare(ctx, dest, image, provider.Resources{}))
				testParallelVercelCache(t, f, svc, dest, req, newDriver)
				return
			}
			var published string
			if mode == "status retry" || mode == "legacy retry" {
				cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusForbidden, "forbidden", 1)
				require.ErrorContains(t, d.Ensure(ctx, dest, req), provider.CodeImagePrepareFailed)
				require.Nil(t, cloud.Get(vercel.SandboxName(req.Instance.ID)))
				rows := f.registrations(t)
				require.Len(t, rows, 1)
				require.Equal(t, "failed", rows[0].Status)
				published = rows[0].ResourceID
				require.Contains(t, published, digest.String())
				if mode == "legacy retry" {
					f.run(t, "UPDATE sandbox_templates SET build_id='' WHERE target_id=$1", f.target)
				}
			}
			require.NoError(t, d.Ensure(ctx, dest, req))
			rows := f.registrations(t)
			require.Len(t, rows, 1)
			ready := rows[0]
			require.Equal(t, "ready", ready.Status)
			require.NotEmpty(t, ready.BuildID)
			require.Contains(t, ready.ResourceID, digest.String())
			require.Equal(t, dest.ConfigurationRevision, ready.RegisteredRevision)
			if published != "" {
				require.Equal(t, published, ready.ResourceID)
			}
			require.NoError(t, d.Delete(ctx, dest, provider.DeleteRequest{Instance: req.Instance}))
			if mode == "cache parallel" {
				f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
				testParallelVercelCache(t, f, svc, dest, req, newDriver)
				return
			}
			if strings.HasPrefix(mode, "republish ") {
				if mode == "republish failed" {
					f.run(t, "UPDATE sandbox_templates SET status='failed' WHERE target_id=$1", f.target)
				}
				missing.Store(true)
				done := make(chan error, 1)
				go func() { done <- newDriver().Ensure(ctx, dest, req) }()
				select {
				case <-pushing:
				case result := <-done:
					t.Fatalf("expected registry write, got %v", result)
				case <-time.After(5 * time.Second):
					t.Fatal("publication did not start")
				}
				during := f.registrations(t)[0]
				peer := req
				peer.Instance.ID = "ins_peer"
				peerErr := newDriver().Ensure(ctx, dest, peer)
				release()
				result := <-done
				require.Equal(t, "building", during.Status)
				require.Equal(t, ready.ResourceID, during.ResourceID)
				require.NotEqual(t, ready.BuildID, during.BuildID)
				require.ErrorContains(t, peerErr, provider.CodeImagePrepareFailed)
				require.Nil(t, cloud.Get(vercel.SandboxName(peer.Instance.ID)))
				after := f.registrations(t)[0]
				require.Equal(t, during.BuildID, after.BuildID)
				require.Equal(t, ready.ResourceID, after.ResourceID)
				if mode == "republish error" {
					require.ErrorContains(t, result, provider.CodeImagePrepareFailed)
					require.Equal(t, "failed", after.Status)
					require.NoError(t, newDriver().Ensure(ctx, dest, req))
				} else {
					require.NoError(t, result)
					require.Equal(t, "ready", after.Status)
				}
				require.NoError(t, d.Delete(ctx, dest, provider.DeleteRequest{Instance: req.Instance}))
			}
			if strings.HasPrefix(mode, "cache ") {
				reader := newDriver()
				replies := &lostVercelReply{TargetService: svc}
				switch mode {
				case "cache lost reply":
					f.run(t, "DELETE FROM sandbox_templates WHERE target_id=$1", f.target)
					reader.Templates = replies
				case "cache after rotation":
					renewed, err := f.box.Seal([]byte(cloud.Token), sandboxCredentialPurpose(f.owner.tenantA, f.target))
					require.NoError(t, err)
					f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", f.target, renewed)
					dest, err = svc.SandboxTarget(ctx, f.owner.tenantA, f.target)
					require.NoError(t, err)
					require.Greater(t, dest.ConfigurationRevision, ready.RegisteredRevision)
				}
				req.Instance.ID = "ins_cached"
				require.NoError(t, reader.Ensure(ctx, dest, req))
				require.NotNil(t, cloud.Get(vercel.SandboxName(req.Instance.ID)))
				after := f.registrations(t)
				require.Len(t, after, 1)
				expectedAudits := 3
				if mode == "cache lost reply" {
					require.EqualValues(t, 2, replies.calls.Load())
					require.Empty(t, after[0].ResourceID)
					require.Equal(t, "ready", after[0].Status)
					expectedAudits++
				} else {
					require.Equal(t, ready, after[0])
				}
				require.Equal(t, expectedAudits, f.templateRegistrationAudits(t))
				require.NoError(t, reader.Delete(ctx, dest, provider.DeleteRequest{Instance: req.Instance}))
				return
			}
			f.run(t, `UPDATE custom_image_builds SET status='pruned' WHERE id='build1'`)
			now := time.Now()
			hidden.Store(true)
			require.NoError(t, svc.SweepSandboxTemplates(ctx, now))
			rows = f.registrations(t)
			require.Len(t, rows, 1)
			require.Equal(t, ready.ResourceID, rows[0].ResourceID)
			require.Contains(t, rows[0].Error, "cleanup:")
			require.Positive(t, probes.Load())
			require.Zero(t, deletes.Load())
			hidden.Store(false)
			require.NoError(t, svc.SweepSandboxTemplates(ctx, now.Add(25*time.Hour)))
			require.Empty(t, f.registrations(t))
			require.EqualValues(t, 1, deletes.Load())
			var failed, success, total int
			require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: dest.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE result='failure' AND params_digest->>'removed_on_platform'='false'),
					count(*) FILTER(WHERE result='success' AND params_digest->>'removed_on_platform'='true'),count(*)
					FROM audit_logs WHERE tenant_id=$1 AND action='removeSandboxTemplate' AND resource_id=$2`, dest.TenantID, dest.ID).Scan(&failed, &success, &total)
			}))
			require.Equal(t, []int{1, 1, 2}, []int{failed, success, total})
		})
	}
}

type heldTemplateResult struct {
	*TargetService
	pending   chan sandbox.Template
	release   chan struct{}
	binding   bool
	lostReply bool
	held      atomic.Bool
}

func (r *heldTemplateResult) RecordSandboxTemplate(ctx context.Context, target sandbox.Target, rec sandbox.Template) error {
	pause := rec.Status != "building"
	if r.binding {
		pause = rec.Status == "building" && rec.ResourceID != ""
	}
	if pause && r.held.CompareAndSwap(false, true) {
		select {
		case r.pending <- rec:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-r.release:
			if r.lostReply {
				if err := r.TargetService.RecordSandboxTemplate(ctx, target, rec); err != nil {
					return err
				}
				return errors.New("lost binding acknowledgement")
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.TargetService.RecordSandboxTemplate(ctx, target, rec)
}

func testVercelPublication(t *testing.T, mode string, f sweepFixture, cloud *verceltest.Server, svc *TargetService, target sandbox.Target, req provider.EnsureRequest, newDriver func() *vercel.Driver) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	writer, observer := newDriver(), newDriver()
	hold := &heldTemplateResult{
		TargetService: svc, pending: make(chan sandbox.Template, 1), release: make(chan struct{}),
		binding: strings.HasPrefix(mode, "publication "), lostReply: strings.HasSuffix(mode, "lost reply"),
	}
	writer.Templates = hold
	release := sync.OnceFunc(func() { close(hold.release) })
	defer release()
	if mode == "rotation failed" {
		cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusForbidden, "forbidden", 1)
	}
	done := make(chan error, 1)
	go func() { done <- writer.Ensure(ctx, target, req) }()
	var pending sandbox.Template
	select {
	case pending = <-hold.pending:
	case err := <-done:
		t.Fatalf("expected pending registration, got %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.NotEmpty(t, pending.ResourceID)
	peer := req
	peer.Instance.ID = "ins_peer"
	if hold.binding {
		before := f.registrations(t)[0]
		require.Equal(t, pending.BuildID, before.BuildID)
		require.Empty(t, before.ResourceID)
		if strings.HasPrefix(mode, "publication settings") {
			f.run(t, "UPDATE target_sandbox_configs SET max_concurrency=max_concurrency+1 WHERE target_id=$1", f.target)
			fresh, err := svc.SandboxTarget(ctx, target.TenantID, target.ID)
			require.NoError(t, err)
			require.ErrorContains(t, observer.Ensure(ctx, fresh, peer), provider.CodeImagePrepareFailed)
			if strings.HasSuffix(mode, "expired") {
				f.run(t, "UPDATE sandbox_templates SET updated_at=now()-interval '11 minutes' WHERE target_id=$1", f.target)
				require.ErrorContains(t, observer.Ensure(ctx, fresh, peer), provider.CodeImagePrepareFailed)
				require.Equal(t, pending.BuildID, f.registrations(t)[0].BuildID)
			}
			release()
			require.ErrorContains(t, <-done, provider.CodeImagePrepareFailed)
			require.Equal(t, pending.ResourceID, f.registrations(t)[0].ResourceID)
			require.Equal(t, pending.BuildID, f.registrations(t)[0].BuildID)
			require.Equal(t, "building", f.registrations(t)[0].Status)
			require.NoError(t, observer.Ensure(ctx, fresh, peer))
			require.Error(t, svc.RecordSandboxTemplate(ctx, target, pending))
			require.NoError(t, observer.Delete(ctx, fresh, provider.DeleteRequest{Instance: peer.Instance}))
		} else {
			if mode == "publication failed" {
				cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusForbidden, "forbidden", 1)
			}
			if mode == "publication timeout" {
				cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusRequestTimeout, "timeout", 1)
			}
			err := observer.Ensure(ctx, target, peer)
			cloud.ClearFailures()
			release()
			result := <-done
			require.ErrorContains(t, err, provider.CodeImagePrepareFailed)
			require.Nil(t, cloud.Get(vercel.SandboxName(peer.Instance.ID)))
			require.NoError(t, result)
			require.Equal(t, 3, f.templateRegistrationAudits(t))
			require.Equal(t, pending.BuildID, f.registrations(t)[0].BuildID)
			require.NoError(t, writer.Delete(ctx, target, provider.DeleteRequest{Instance: req.Instance}))
		}
	} else {
		if mode == "rotation failed" {
			release()
			require.ErrorContains(t, <-done, provider.CodeImagePrepareFailed)
			require.Equal(t, "failed", f.registrations(t)[0].Status)
		}
		if mode == "rotation settings" {
			f.run(t, "UPDATE target_sandbox_configs SET max_concurrency=max_concurrency+1 WHERE target_id=$1", f.target)
		} else {
			cipher, err := f.box.Seal([]byte(cloud.Token), sandboxCredentialPurpose(f.owner.tenantA, f.target))
			require.NoError(t, err)
			f.run(t, "UPDATE target_sandbox_configs SET credential_enc=$2 WHERE target_id=$1", f.target, cipher)
		}
		fresh, err := svc.SandboxTarget(ctx, target.TenantID, target.ID)
		require.NoError(t, err)
		require.Greater(t, fresh.ConfigurationRevision, target.ConfigurationRevision)
		err = observer.Ensure(ctx, fresh, peer)
		if mode != "rotation failed" {
			release()
			require.ErrorContains(t, <-done, provider.CodeImagePrepareFailed)
		}
		require.NoError(t, err)
		require.Error(t, svc.RecordSandboxTemplate(ctx, target, pending))
		row := f.registrations(t)[0]
		require.Equal(t, fresh.ConfigurationRevision, row.RegisteredRevision)
		if mode == "rotation settings" {
			require.Equal(t, pending.BuildID, row.BuildID)
			require.Equal(t, 3, f.templateRegistrationAudits(t))
		} else {
			require.NotEqual(t, pending.BuildID, row.BuildID)
			expectedAudits := 4
			if mode == "rotation failed" {
				expectedAudits++
			}
			require.Equal(t, expectedAudits, f.templateRegistrationAudits(t))
		}
		require.NoError(t, observer.Delete(ctx, fresh, provider.DeleteRequest{Instance: peer.Instance}))
	}
	ready := f.registrations(t)[0]
	require.Equal(t, "ready", ready.Status)
	require.Equal(t, pending.ResourceID, ready.ResourceID)
	f.run(t, "UPDATE custom_image_builds SET status='pruned' WHERE id='build1'")
	require.NoError(t, svc.SweepSandboxTemplates(ctx, time.Now()))
	require.Empty(t, f.registrations(t))
}

func testVercelConcurrentPreparation(t *testing.T, mode string, f sweepFixture, cloud *verceltest.Server, svc *TargetService, target sandbox.Target, req provider.EnsureRequest, newDriver func() *vercel.Driver) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	hold := func(d *vercel.Driver, instance string) (sandbox.Template, func() error) {
		t.Helper()
		recorder := &heldTemplateResult{TargetService: svc, pending: make(chan sandbox.Template, 1), release: make(chan struct{})}
		d.Templates = recorder
		started := req
		started.Instance.ID = instance
		done := make(chan error, 1)
		go func() { done <- d.Ensure(ctx, target, started) }()
		var terminal sandbox.Template
		select {
		case terminal = <-recorder.pending:
		case err := <-done:
			t.Fatalf("missing terminal registration: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		release := sync.OnceFunc(func() { close(recorder.release) })
		t.Cleanup(release)
		return terminal, func() error {
			release()
			return <-done
		}
	}
	if strings.HasPrefix(mode, "unbound ") {
		testUnboundVercelObserver(t, mode, f, cloud, svc, target, req, newDriver, hold)
		return
	}
	if mode != "late success" {
		cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusForbidden, "forbidden", 1)
	}
	old, finishOld := hold(newDriver(), "ins_old")
	if mode == "late success" {
		require.Equal(t, "ready", old.Status)
	} else {
		require.Equal(t, "failed", old.Status)
	}
	retry := newDriver()
	cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusForbidden, "forbidden", 1)
	require.ErrorContains(t, retry.Ensure(ctx, target, req), provider.CodeImagePrepareFailed)
	failed := f.registrations(t)[0]
	require.Equal(t, "failed", failed.Status)
	require.Equal(t, old.ResourceID, failed.ResourceID)
	require.Equal(t, old.BuildID, failed.BuildID)
	fresh, finishNew := hold(retry, req.Instance.ID)
	require.Equal(t, old.ResourceID, fresh.ResourceID)
	require.Equal(t, "ready", fresh.Status)
	if mode == "after retry" {
		require.NoError(t, finishNew())
	}
	oldErr := finishOld()
	before := f.registrations(t)[0]
	if mode != "after retry" {
		require.Equal(t, "building", before.Status)
		require.NoError(t, finishNew())
	}
	require.ErrorContains(t, oldErr, provider.CodeImagePrepareFailed)
	require.Nil(t, cloud.Get(vercel.SandboxName("ins_old")))
	require.NotEmpty(t, fresh.BuildID)
	require.NotEqual(t, old.BuildID, fresh.BuildID)
	require.NoError(t, svc.RecordSandboxTemplate(ctx, target, fresh))
	require.ErrorIs(t, svc.RecordSandboxTemplate(ctx, target, old), sandbox.ErrTemplateIdentity)
	ready := f.registrations(t)[0]
	require.Equal(t, "ready", ready.Status)
	require.Equal(t, fresh.BuildID, ready.BuildID)
	var building, failures, successes int
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: target.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE params_digest->>'status'='building'),
            count(*) FILTER(WHERE params_digest->>'status'='failed'), count(*) FILTER(WHERE params_digest->>'status'='ready')
            FROM audit_logs WHERE tenant_id=$1 AND action='registerSandboxTemplate' AND resource_id=$2`, target.TenantID, target.ID).Scan(&building, &failures, &successes)
	}))
	require.Equal(t, []int{3, 1, 1}, []int{building, failures, successes})
	require.NoError(t, retry.Delete(ctx, target, provider.DeleteRequest{Instance: req.Instance}))
}

type unboundTemplateObserver struct {
	*heldTemplateResult
	observed chan sandbox.TemplateRegistration
	resume   chan struct{}
}

func (r *unboundTemplateObserver) LookupSandboxTemplate(ctx context.Context, target sandbox.Target, rec sandbox.Template) (sandbox.TemplateRegistration, error) {
	prior, err := r.TargetService.LookupSandboxTemplate(ctx, target, rec)
	if err != nil {
		return prior, err
	}
	r.observed <- prior
	select {
	case <-r.resume:
		return prior, nil
	case <-ctx.Done():
		return prior, ctx.Err()
	}
}

func testUnboundVercelObserver(t *testing.T, mode string, f sweepFixture, cloud *verceltest.Server, svc *TargetService, target sandbox.Target, req provider.EnsureRequest, newDriver func() *vercel.Driver, hold func(*vercel.Driver, string) (sandbox.Template, func() error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	recorder := &unboundTemplateObserver{
		heldTemplateResult: &heldTemplateResult{TargetService: svc, pending: make(chan sandbox.Template, 1), release: make(chan struct{})},
		observed:           make(chan sandbox.TemplateRegistration, 1), resume: make(chan struct{}),
	}
	unblockLookup := sync.OnceFunc(func() { close(recorder.resume) })
	unblockResult := sync.OnceFunc(func() { close(recorder.release) })
	defer unblockLookup()
	defer unblockResult()
	driver := newDriver()
	driver.Templates = recorder
	done := make(chan error, 1)
	go func() { done <- driver.Ensure(ctx, target, req) }()
	select {
	case prior := <-recorder.observed:
		require.False(t, prior.Bound)
	case err := <-done:
		t.Fatalf("expected initial observation, got %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cloud.Fail(http.MethodGet, "/v1/vcr/", http.StatusForbidden, "forbidden", 1)
	writer := newDriver()
	failed, finishFailed := hold(writer, "ins_writer")
	require.Equal(t, "failed", failed.Status)
	require.NotEmpty(t, failed.BuildID)
	unblockLookup()
	select {
	case old := <-recorder.pending:
		require.Equal(t, "ready", old.Status)
		require.Empty(t, old.ResourceID)
	case err := <-done:
		t.Fatalf("expected cached template result, got %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.ErrorContains(t, finishFailed(), provider.CodeImagePrepareFailed)
	var finishRetry func() error
	expectedAudits := 3
	if mode == "unbound during retry" {
		var retry sandbox.Template
		retry, finishRetry = hold(writer, "ins_writer")
		require.NotEqual(t, failed.BuildID, retry.BuildID)
		expectedAudits++
	}
	before := f.registrations(t)
	require.Len(t, before, 1)
	unblockResult()
	err := <-done
	require.ErrorContains(t, err, provider.CodeImagePrepareFailed)
	require.Nil(t, cloud.Get(vercel.SandboxName(req.Instance.ID)))
	require.Equal(t, before, f.registrations(t))
	require.Equal(t, expectedAudits, f.templateRegistrationAudits(t))
	if finishRetry != nil {
		require.NoError(t, finishRetry())
		require.Equal(t, "ready", f.registrations(t)[0].Status)
		inst := req.Instance
		inst.ID = "ins_writer"
		require.NoError(t, writer.Delete(ctx, target, provider.DeleteRequest{Instance: inst}))
	}
}

func (f sweepFixture) templateRegistrationAudits(t *testing.T) int {
	t.Helper()
	ctx := t.Context()
	var count int
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: f.owner.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action='registerSandboxTemplate' AND resource_id=$2`, f.owner.tenantA, f.target).Scan(&count)
	}))
	return count
}

func testParallelVercelCache(t *testing.T, f sweepFixture, svc *TargetService, target sandbox.Target, req provider.EnsureRequest, newDriver func() *vercel.Driver) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := func(d *vercel.Driver, id string) error {
		if req.RegistryAuth == nil {
			return d.Prepare(ctx, target, req.Image, provider.Resources{})
		}
		r := req
		r.Instance.ID = id
		if err := d.Ensure(ctx, target, r); err != nil {
			return err
		}
		return d.Delete(ctx, target, provider.DeleteRequest{Instance: r.Instance})
	}
	for range 2 {
		d := newDriver()
		hold := &heldTemplateResult{TargetService: svc, pending: make(chan sandbox.Template, 1), release: make(chan struct{})}
		d.Templates = hold
		done := make(chan error, 1)
		go func() { done <- run(d, "ins_first") }()
		select {
		case <-hold.pending:
		case err := <-done:
			t.Fatalf("missing cache read: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		before := f.registrations(t)
		count := f.templateRegistrationAudits(t)
		other := run(newDriver(), "ins_second")
		close(hold.release)
		require.NoError(t, <-done)
		require.NoError(t, other)
		if len(before) == 0 {
			count++
		} else {
			require.Equal(t, before, f.registrations(t))
		}
		require.Equal(t, count, f.templateRegistrationAudits(t))
	}
}
