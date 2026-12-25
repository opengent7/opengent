package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fakeCreatePluginDB struct {
	now         pgtype.Timestamptz
	order       []string
	plugins     map[string]sqlc.AgentPlugin
	versions    map[string]sqlc.CreateAgentPluginVersionRow
	assignments []sqlc.CapabilityAssignment
}

func newFakeCreatePluginDB(now time.Time) *fakeCreatePluginDB {
	return &fakeCreatePluginDB{
		now:      pgtype.Timestamptz{Time: now, Valid: true},
		plugins:  map[string]sqlc.AgentPlugin{},
		versions: map[string]sqlc.CreateAgentPluginVersionRow{},
	}
}

func (d *fakeCreatePluginDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "INSERT INTO capability_assignments"):
		d.order = append(d.order, "UpsertCapabilityAssignment")
		d.assignments = append(d.assignments, sqlc.CapabilityAssignment{
			TenantID:       args[0].(string),
			ProjectID:      args[1].(string),
			CapabilityType: args[2].(string),
			CapabilityID:   args[3].(string),
			Mode:           args[4].(string),
			CreatedAt:      d.now,
			UpdatedAt:      d.now,
		})
	case strings.Contains(sql, "INSERT INTO audit_logs"):
		d.order = append(d.order, "InsertAuditLog")
	}
	return pgconn.CommandTag{}, nil
}

func (d *fakeCreatePluginDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "FROM capability_assignments"):
		d.order = append(d.order, "ListCapabilityAssignments")
		tenantID, projectID := args[0].(string), args[1].(string)
		var out []sqlc.CapabilityAssignment
		for _, a := range d.assignments {
			if a.TenantID == tenantID && (a.ProjectID == "" || a.ProjectID == projectID) {
				out = append(out, a)
			}
		}
		return &fakePluginAssignmentRows{items: out, idx: -1}, nil
	case strings.Contains(sql, "FROM agent_plugins p JOIN agent_plugin_versions v"):
		d.order = append(d.order, "PluginVersionNumbers")
		tenantID := args[0].(string)
		var out []sqlc.PluginVersionNumbersRow
		for _, p := range d.plugins {
			if p.TenantID != tenantID || !p.CurrentVersionID.Valid {
				continue
			}
			if v, ok := d.versions[p.CurrentVersionID.String]; ok && v.TenantID == p.TenantID {
				out = append(out, sqlc.PluginVersionNumbersRow{ID: p.ID, Version: v.Version})
			}
		}
		return &fakePluginVersionNumberRows{items: out, idx: -1}, nil
	default:
		return fakeEmptyRows{}, nil
	}
}

func (d *fakeCreatePluginDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "INSERT INTO agent_plugins"):
		d.order = append(d.order, "CreateAgentPlugin")
		row := sqlc.AgentPlugin{
			ID:          args[0].(string),
			TenantID:    args[1].(string),
			Name:        args[2].(string),
			Description: args[3].(string),
			Agent:       args[4].(string),
			Status:      domain.CapabilityActive,
			SecretRefs:  []byte("[]"),
			CreatedBy:   args[5].(pgtype.Text),
			CreatedAt:   d.now,
			UpdatedAt:   d.now,
		}
		d.plugins[row.ID] = row
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = row.ID
			*dest[1].(*string) = row.TenantID
			*dest[2].(*string) = row.Name
			*dest[3].(*string) = row.Description
			*dest[4].(*string) = row.Agent
			*dest[5].(*string) = row.Status
			*dest[6].(*pgtype.Text) = row.CurrentVersionID
			*dest[7].(*[]byte) = row.SecretRefs
			*dest[8].(*[]string) = row.SecretIds
			*dest[9].(*pgtype.Text) = row.CreatedBy
			*dest[10].(*pgtype.Timestamptz) = row.CreatedAt
			*dest[11].(*pgtype.Timestamptz) = row.UpdatedAt
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO agent_plugin_versions"):
		d.order = append(d.order, "CreateAgentPluginVersion")
		row := sqlc.CreateAgentPluginVersionRow{
			ID:        args[0].(string),
			TenantID:  args[1].(string),
			PluginID:  args[2].(string),
			Version:   args[3].(int32),
			Sha256:    args[4].(string),
			SizeBytes: args[5].(int64),
			Source:    args[6].([]byte),
			GitCommit: args[7].(string),
			Manifest:  args[8].([]byte),
			CreatedBy: args[10].(pgtype.Text),
			CreatedAt: d.now,
		}
		d.versions[row.ID] = row
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = row.ID
			*dest[1].(*string) = row.TenantID
			*dest[2].(*string) = row.PluginID
			*dest[3].(*int32) = row.Version
			*dest[4].(*string) = row.Sha256
			*dest[5].(*int64) = row.SizeBytes
			*dest[6].(*[]byte) = row.Source
			*dest[7].(*string) = row.GitCommit
			*dest[8].(*[]byte) = row.Manifest
			*dest[9].(*pgtype.Text) = row.ApprovedBy
			*dest[10].(*pgtype.Timestamptz) = row.ApprovedAt
			*dest[11].(*pgtype.Text) = row.CreatedBy
			*dest[12].(*pgtype.Timestamptz) = row.CreatedAt
			return nil
		}}
	default:
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	}
}

type fakePluginAssignmentRows struct {
	fakeEmptyRows
	items []sqlc.CapabilityAssignment
	idx   int
}

func (r *fakePluginAssignmentRows) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *fakePluginAssignmentRows) Scan(dest ...any) error {
	row := r.items[r.idx]
	*dest[0].(*string) = row.TenantID
	*dest[1].(*string) = row.ProjectID
	*dest[2].(*string) = row.CapabilityType
	*dest[3].(*string) = row.CapabilityID
	*dest[4].(*string) = row.Mode
	*dest[5].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[6].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[7].(*pgtype.Text) = row.ProjectRefID
	return nil
}

type fakePluginVersionNumberRows struct {
	fakeEmptyRows
	items []sqlc.PluginVersionNumbersRow
	idx   int
}

func (r *fakePluginVersionNumberRows) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *fakePluginVersionNumberRows) Scan(dest ...any) error {
	row := r.items[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*int32) = row.Version
	return nil
}

func makeTestPluginZip(t *testing.T) []byte {
	t.Helper()
	files := capability.Files{
		".claude-plugin/plugin.json": {Data: []byte(`{"name":"demo-plugin","version":"1.0.0"}`)},
	}
	data, _, err := files.Zip()
	if err != nil {
		t.Fatalf("zip plugin fixture: %v", err)
	}
	return data
}

func pluginAdminCtx() context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", IsSuperAdmin: true})
	return tenant.With(ctx, tenant.Scope{TenantID: "ten_1", SuperAdmin: true})
}

func TestCreateAgentPluginWithPackageComputesViewAfterVersionInsert(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	db := newFakeCreatePluginDB(now)
	svc := NewCapabilityService(&fakeDBStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil, nil, nil)

	pluginOut, verOut, err := svc.createAgentPluginWithPackage(
		pluginAdminCtx(),
		PluginInput{Name: "demo-plugin", Agent: "claude-code", Mode: domain.ModeOptional},
		PackageInput{Zip: makeTestPluginZip(t)},
		"createAgentPlugin",
		nil,
	)
	if err != nil {
		t.Fatalf("createAgentPluginWithPackage failed: %v", err)
	}

	createIdx := slices.Index(db.order, "CreateAgentPlugin")
	versionIdx := slices.Index(db.order, "CreateAgentPluginVersion")
	listModesIdx := slices.Index(db.order, "ListCapabilityAssignments")
	versionNumbersIdx := slices.Index(db.order, "PluginVersionNumbers")
	auditIdx := slices.Index(db.order, "InsertAuditLog")
	if createIdx < 0 || versionIdx <= createIdx || listModesIdx <= versionIdx || versionNumbersIdx <= versionIdx || auditIdx <= versionNumbersIdx {
		t.Fatalf("unexpected query order: %v", db.order)
	}
	if verOut.Version != 1 || verOut.ApprovedAt != nil || verOut.ApprovedBy != "" {
		t.Fatalf("unexpected version view: %+v", verOut)
	}
	if pluginOut.CurrentVersion != 0 {
		t.Fatalf("pluginOut.CurrentVersion = %d, want 0 while v1 is pending review (current_version_id is NULL)", pluginOut.CurrentVersion)
	}
	if pluginOut.Mode != domain.ModeOptional || pluginOut.Status != domain.CapabilityActive {
		t.Fatalf("unexpected plugin view: %+v", pluginOut)
	}
	if db.plugins[pluginOut.ID].CurrentVersionID.Valid {
		t.Fatalf("expected agent_plugins.current_version_id to stay NULL before approval")
	}
}

func TestCreateAgentPluginComputesViewAfterInsert(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	db := newFakeCreatePluginDB(now)
	svc := NewCapabilityService(&fakeDBStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil, nil, nil)

	pluginOut, err := svc.CreateAgentPlugin(pluginAdminCtx(), PluginInput{
		Name: "demo-plugin", Agent: "codex", Mode: domain.ModeOptional,
	})
	if err != nil {
		t.Fatalf("CreateAgentPlugin failed: %v", err)
	}
	createIdx := slices.Index(db.order, "CreateAgentPlugin")
	versionNumbersIdx := slices.Index(db.order, "PluginVersionNumbers")
	auditIdx := slices.Index(db.order, "InsertAuditLog")
	if createIdx < 0 || versionNumbersIdx <= createIdx || auditIdx <= versionNumbersIdx {
		t.Fatalf("unexpected query order: %v", db.order)
	}
	if pluginOut.CurrentVersion != 0 || pluginOut.Mode != domain.ModeOptional || pluginOut.Status != domain.CapabilityActive {
		t.Fatalf("unexpected plugin view: %+v", pluginOut)
	}
}
