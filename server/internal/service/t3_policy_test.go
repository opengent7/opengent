package service

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type t3PolicyTestDB struct {
	inScope           bool
	ownerRevoked      bool
	sessionRevoked    bool
	platformPolicy    []byte
	platformProvider  []byte
	tenantPolicies    map[string][]byte
	tenantSecPolicies map[string][]byte
	policyTenants     []string
	instances         map[string]sqlc.AgentInstance
	memberships       map[string]sqlc.Membership
	mcps              []sqlc.McpServer
	runtimeVersion    sqlc.RuntimeVersion
	overrides         []sqlc.RuntimeCliOverride
	agents            []sqlc.AgentDefinition
	agentVersions     []sqlc.AgentVersion
	tenantAgents      []sqlc.TenantAgent
	packageSettings   []byte
	variants          []sqlc.RuntimeVersionVariant
	providers         []sqlc.ListModelProvidersWithKeysRow

	auditActions       []string
	auditResourceTypes []string
	auditResourceIDs   []string
	markedRestart      map[string]string
	clearedRestart     map[string]bool
}

func newT3PolicyTestDB() *t3PolicyTestDB {
	return &t3PolicyTestDB{
		tenantPolicies:    map[string][]byte{},
		tenantSecPolicies: map[string][]byte{},
		instances:         map[string]sqlc.AgentInstance{},
		memberships:       map[string]sqlc.Membership{},
		markedRestart:     map[string]string{},
		clearedRestart:    map[string]bool{},
	}
}

func (d *t3PolicyTestDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: AdvanceTenantPolicyGeneration") {
		for id, inst := range d.instances {
			if inst.TenantID == args[1] && inst.State != "purged" {
				inst.PolicyGeneration++
				inst.PolicyRemotePending = inst.PolicyRemotePending || args[0].(bool)
				d.instances[id] = inst
			}
		}
	}
	if strings.Contains(query, "-- name: BatchMarkInstancePolicyRestartRequired") {
		tid, _ := args[0].(string)
		ids, _ := args[1].([]string)
		desireds, _ := args[2].([]string)
		for i, id := range ids {
			inst := d.instances[id]
			inst.TenantID = tid
			inst.ID = id
			if desireds[i] != "" {
				inst.DesiredManagedPolicyDigest = desireds[i]
			}
			inst.PolicyRestartRequiredAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
			d.instances[id] = inst
			d.markedRestart[id] = desireds[i]
		}
	}
	if strings.Contains(query, "-- name: BatchSetInstanceManagedPolicyStateClearRestart") {
		tid, _ := args[0].(string)
		ids, _ := args[1].([]string)
		desireds, _ := args[2].([]string)
		applieds, _ := args[3].([]string)
		for i, id := range ids {
			inst := d.instances[id]
			inst.TenantID = tid
			inst.ID = id
			inst.DesiredManagedPolicyDigest = desireds[i]
			inst.AppliedManagedPolicyDigest = applieds[i]
			inst.PolicyRestartRequiredAt = pgtype.Timestamptz{}
			d.instances[id] = inst
			d.clearedRestart[id] = true
		}
	}
	if strings.Contains(query, "INSERT INTO audit_logs") {
		if len(args) >= 10 {
			if act, ok := args[7].(string); ok {
				d.auditActions = append(d.auditActions, act)
			}
			if rt, ok := args[8].(string); ok {
				d.auditResourceTypes = append(d.auditResourceTypes, rt)
			}
			if rid, ok := args[9].(string); ok {
				d.auditResourceIDs = append(d.auditResourceIDs, rid)
			}
		}
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (d *t3PolicyTestDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "FROM tenants") && strings.Contains(query, "-- name: ListPolicyTenantIDs"):
		return &t3StringRows{vals: d.policyTenants}, nil
	case strings.Contains(query, "FROM agent_instances") && strings.Contains(query, "state = 'running'"):
		var tid string
		if len(args) > 0 {
			tid, _ = args[0].(string)
		}
		var out []sqlc.AgentInstance
		for _, inst := range d.instances {
			if inst.TenantID == tid && inst.State == string(domain.StateRunning) {
				out = append(out, inst)
			}
		}
		return &t3StructRows[sqlc.AgentInstance]{rows: out}, nil
	case strings.Contains(query, "-- name: ListRuntimeCLIOverrides"):
		return &t3StructRows[sqlc.RuntimeCliOverride]{rows: d.overrides}, nil
	case strings.Contains(query, "-- name: ListTenantAgents"):
		return &t3StructRows[sqlc.TenantAgent]{rows: d.tenantAgents}, nil
	case strings.Contains(query, "-- name: ListAgentDefinitions"):
		return &t3StructRows[sqlc.AgentDefinition]{rows: d.agents}, nil
	case strings.Contains(query, "-- name: ListAllAgentVersions"):
		return &t3StructRows[sqlc.AgentVersion]{rows: d.agentVersions}, nil
	case strings.Contains(query, "-- name: ListRuntimeVersionsByIDs"):
		reqIDs, _ := args[0].([]string)
		var out []sqlc.RuntimeVersion
		for _, id := range reqIDs {
			if id == d.runtimeVersion.ID && d.runtimeVersion.ID != "" {
				out = append(out, d.runtimeVersion)
			}
		}
		return &t3StructRows[sqlc.RuntimeVersion]{rows: out}, nil
	case strings.Contains(query, "-- name: ListRuntimeVersionVariants"):
		return &t3StructRows[sqlc.RuntimeVersionVariant]{rows: d.variants}, nil
	case strings.Contains(query, "-- name: ListModelProvidersWithKeys"):
		return &t3StructRows[sqlc.ListModelProvidersWithKeysRow]{rows: d.providers}, nil
	case strings.Contains(query, "FROM mcp_servers"):
		return &t3StructRows[sqlc.McpServer]{rows: d.mcps}, nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (d *t3PolicyTestDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetActiveSessionUser"):
		if d.sessionRevoked {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.User]{val: sqlc.User{ID: args[1].(string), Status: "active"}}
	case strings.Contains(query, "-- name: GetInstanceAccessRow"):
		inst, ok := d.instances[args[1].(string)]
		if !ok || args[0] != inst.TenantID {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.GetInstanceAccessRowRow]{val: sqlc.GetInstanceAccessRowRow{
			ID: inst.ID, TenantID: inst.TenantID, OwnerID: inst.OwnerID, ProjectID: inst.ProjectID, State: inst.State,
			TenantStatus: "active", ProjectStatus: "active", MembershipStatus: "active", OwnerInProject: !d.ownerRevoked,
		}}
	case strings.Contains(query, "-- name: GetRuntimeVersionByID"):
		if args[0] != d.runtimeVersion.ID {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.RuntimeVersion]{val: d.runtimeVersion}
	case strings.Contains(query, "SELECT t3_policy FROM platform_settings"):
		return t3BytesRow{b: d.platformPolicy}
	case strings.Contains(query, "UPDATE platform_settings SET t3_policy"):
		if len(args) > 0 {
			if b, ok := args[0].([]byte); ok {
				d.platformPolicy = append([]byte(nil), b...)
			}
		}
		return t3BytesRow{b: d.platformPolicy}
	case strings.Contains(query, "-- name: GetAgentPackageSettings") && d.packageSettings != nil:
		return t3BytesRow{b: d.packageSettings}
	case strings.Contains(query, "-- name: GetAgentPackageSettings"), strings.Contains(query, "-- name: GetTenantAgentPackagePolicy"):
		return t3BytesRow{b: []byte("{}")}
	case strings.Contains(query, "SELECT provider_policy FROM platform_settings"):
		return t3BytesRow{b: d.platformProvider}
	case strings.Contains(query, "SELECT t3_policy FROM tenants"):
		tid, _ := args[0].(string)
		raw, ok := d.tenantPolicies[tid]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3BytesRow{b: raw}
	case strings.Contains(query, "UPDATE tenants SET t3_policy"):
		tid, _ := args[0].(string)
		raw, _ := args[1].([]byte)
		d.tenantPolicies[tid] = append([]byte(nil), raw...)
		return t3BytesRow{b: d.tenantPolicies[tid]}
	case strings.Contains(query, "SELECT security_policy FROM tenants"):
		tid, _ := args[0].(string)
		return t3BytesRow{b: d.tenantSecPolicies[tid]}
	case strings.Contains(query, "FROM agent_instances") && strings.Contains(query, "WHERE tenant_id = $1 AND id = $2"):
		tid, _ := args[0].(string)
		id, _ := args[1].(string)
		inst, ok := d.instances[id]
		if !ok || inst.TenantID != tid {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return sandboxRenewInstanceRow{inst: inst}
	case strings.Contains(query, "FROM memberships"):
		tid, _ := args[0].(string)
		uid, _ := args[1].(string)
		m, ok := d.memberships[tid+":"+uid]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3StructRow[sqlc.Membership]{val: m}
	case strings.Contains(query, "policy_restart_required_at = coalesce(policy_restart_required_at, now())"):
		desired, _ := args[0].(string)
		tid, _ := args[1].(string)
		id, _ := args[2].(string)
		inst := d.instances[id]
		inst.TenantID = tid
		inst.ID = id
		if desired != "" {
			inst.DesiredManagedPolicyDigest = desired
		}
		inst.PolicyRestartRequiredAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		d.instances[id] = inst
		d.markedRestart[id] = desired
		return sandboxRenewInstanceRow{inst: inst}
	case strings.Contains(query, "SET desired_managed_policy_digest = $1"):
		desired, _ := args[0].(string)
		applied, _ := args[1].(string)
		clearFlag, _ := args[2].(bool)
		markFlag, _ := args[3].(bool)
		tid, _ := args[4].(string)
		id, _ := args[5].(string)
		inst := d.instances[id]
		inst.TenantID = tid
		inst.ID = id
		inst.DesiredManagedPolicyDigest = desired
		inst.AppliedManagedPolicyDigest = applied
		if clearFlag {
			inst.PolicyRestartRequiredAt = pgtype.Timestamptz{}
			d.clearedRestart[id] = true
		} else if markFlag {
			inst.PolicyRestartRequiredAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		}
		d.instances[id] = inst
		return sandboxRenewInstanceRow{inst: inst}
	case strings.Contains(query, "SELECT EXISTS") && strings.Contains(query, "pool"):
		return t3BoolRow{val: false}
	default:
		return secretSingleRow{err: pgx.ErrNoRows}
	}
}

type t3BytesRow struct{ b []byte }

func (r t3BytesRow) Scan(dest ...any) error {
	*dest[0].(*[]byte) = append([]byte(nil), r.b...)
	return nil
}

type t3BoolRow struct{ val bool }

func (r t3BoolRow) Scan(dest ...any) error {
	*dest[0].(*bool) = r.val
	return nil
}

type t3StructRow[T any] struct{ val T }

func (r t3StructRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.val)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type t3StringRows struct {
	pgx.Rows
	vals []string
	idx  int
}

func (r *t3StringRows) Close()                        {}
func (r *t3StringRows) Err() error                    { return nil }
func (r *t3StringRows) CommandTag() pgconn.CommandTag { return pgconn.NewCommandTag("") }
func (r *t3StringRows) FieldDescriptions() []pgconn.FieldDescription {
	return nil
}

func (r *t3StringRows) Next() bool {
	if r.idx >= len(r.vals) {
		return false
	}
	r.idx++
	return true
}

func (r *t3StringRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.vals[r.idx-1]
	return nil
}
func (r *t3StringRows) Values() ([]any, error) { return nil, nil }
func (r *t3StringRows) RawValues() [][]byte    { return nil }
func (r *t3StringRows) Conn() *pgx.Conn        { return nil }

type t3StructRows[T any] struct {
	pgx.Rows
	rows []T
	idx  int
}

func (r *t3StructRows[T]) Close()                        {}
func (r *t3StructRows[T]) Err() error                    { return nil }
func (r *t3StructRows[T]) CommandTag() pgconn.CommandTag { return pgconn.NewCommandTag("") }
func (r *t3StructRows[T]) FieldDescriptions() []pgconn.FieldDescription {
	return nil
}

func (r *t3StructRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *t3StructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.rows[r.idx-1])
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}
func (r *t3StructRows[T]) Values() ([]any, error) { return nil, nil }
func (r *t3StructRows[T]) RawValues() [][]byte    { return nil }
func (r *t3StructRows[T]) Conn() *pgx.Conn        { return nil }

type t3PolicyTestStore struct{ db *t3PolicyTestDB }

func (s *t3PolicyTestStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *t3PolicyTestStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *t3PolicyTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.db.inScope = true
	defer func() { s.db.inScope = false }()
	return fn(sqlc.New(s.db))
}

func (s *t3PolicyTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func t3HumanCtx(userID string, superAdmin bool, tenantID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		SessionID:    "ses_" + userID,
		IsSuperAdmin: superAdmin,
	})
	if tenantID != "" {
		ctx = tenant.With(ctx, tenant.Scope{TenantID: tenantID, Role: role})
	}
	return ctx
}

func hasErrCode(err error, code errs.Code) bool {
	return err != nil && errs.From(err).Code == code
}

func TestT3PolicyServicePlatformUpdateValidationAuditAndRestartMarking(t *testing.T) {
	db := newT3PolicyTestDB()
	db.policyTenants = []string{"tnt_1"}
	db.tenantPolicies["tnt_1"] = []byte(`{}`)
	db.instances["ins_1"] = sqlc.AgentInstance{
		ID:        "ins_1",
		TenantID:  "tnt_1",
		ProjectID: "prj_1",
		OwnerID:   "usr_owner",
		State:     string(domain.StateRunning),
	}
	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))

	apiTokenCtx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       "usr_super",
		IsSuperAdmin: true,
		TokenID:      "tok_api_1",
	})
	org := "Acme Platform"
	if _, err := svc.UpdatePlatformPolicy(apiTokenCtx, UpdatePlatformT3PolicyInput{Organization: &org}); !hasErrCode(err, errs.CodePermissionDenied) {
		t.Fatalf("API token must be rejected from UpdatePlatformPolicy, got %v", err)
	}

	memberCtx := t3HumanCtx("usr_member", false, "", "")
	if _, err := svc.GetPlatformPolicy(memberCtx); !hasErrCode(err, errs.CodePermissionDenied) {
		t.Fatalf("non-super-admin must be rejected from GetPlatformPolicy, got %v", err)
	}

	superCtx := t3HumanCtx("usr_super", true, "", "")
	badURL := "http://insecure.example"
	if _, err := svc.UpdatePlatformPolicy(superCtx, UpdatePlatformT3PolicyInput{SupportURL: &badURL}); !hasErrCode(err, errs.CodeInvalidArgument) {
		t.Fatalf("http support_url must be rejected, got %v", err)
	}

	mode := domain.T3RuntimeModeAuto
	support := "https://help.acme.example"
	linked := false
	ms := map[string]T3ManagedSettingRuleView{
		"workflowsEnabled": {Value: false, Locked: true},
	}
	got, err := svc.UpdatePlatformPolicy(superCtx, UpdatePlatformT3PolicyInput{
		Organization:            &org,
		SupportURL:              &support,
		MaxRuntimeModeCeiling:   &mode,
		AllowLinkedEnvironments: &linked,
		ManagedSettings:         &ms,
	})
	if err != nil {
		t.Fatalf("UpdatePlatformPolicy: %v", err)
	}
	if got.Organization != "Acme Platform" || got.MaxRuntimeModeCeiling != domain.T3RuntimeModeAuto {
		t.Fatalf("unexpected platform policy view: %+v", got)
	}
	if len(db.auditActions) != 1 || db.auditActions[0] != "updatePlatformT3Policy" {
		t.Fatalf("expected updatePlatformT3Policy audit, got %v", db.auditActions)
	}
	if db.markedRestart["ins_1"] == "" || !db.instances["ins_1"].PolicyRestartRequiredAt.Valid {
		t.Fatalf("expected running instance ins_1 to be marked policy_restart_required_at with desired digest, got %+v", db.instances["ins_1"])
	}
}

func TestT3PolicyServiceTenantUpdateCeilingCheckAndRevertClearsRestart(t *testing.T) {
	db := newT3PolicyTestDB()
	plat := domain.DefaultPlatformT3Policy()
	plat.MaxRuntimeModeCeiling = domain.T3RuntimeModeAuto
	plat.AllowWebhookTasks = false
	plat.ManagedSettings = map[string]domain.T3ManagedSettingRule{
		"workflowsEnabled": {Value: false, Locked: true},
	}
	platRaw, err := plat.JSON()
	if err != nil {
		t.Fatal(err)
	}
	db.platformPolicy = platRaw
	db.tenantPolicies["tnt_1"] = []byte(`{}`)
	db.instances["ins_1"] = sqlc.AgentInstance{
		ID:        "ins_1",
		TenantID:  "tnt_1",
		ProjectID: "prj_1",
		OwnerID:   "usr_owner",
		State:     string(domain.StateRunning),
	}

	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
	adminCtx := t3HumanCtx("usr_admin", false, "tnt_1", authz.TenantAdmin)

	initialPreview, err := svc.PreviewTenantPolicy(adminCtx, PreviewTenantT3PolicyInput{InstanceID: ""})
	if err != nil {
		t.Fatalf("initial template preview: %v", err)
	}
	if initialPreview.Scope != "template" || initialPreview.EffectiveDigest == "" {
		t.Fatalf("unexpected template preview: %+v", initialPreview)
	}

	expanded, err := svc.projectInstancePolicy(context.Background(), sqlc.New(db), db.instances["ins_1"], domain.ResolveEffectiveT3Policy(plat, domain.DefaultTenantT3Policy()), nil)
	if err != nil {
		t.Fatal(err)
	}
	baseDigest := expanded.ManagedPolicyDigest()
	inst := db.instances["ins_1"]
	inst.AppliedManagedPolicyDigest = baseDigest
	inst.DesiredManagedPolicyDigest = baseDigest
	db.instances["ins_1"] = inst

	tooBroad := domain.T3RuntimeModeFullAccess
	if _, err := svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{MaxRuntimeMode: &tooBroad}); !hasErrCode(err, errs.CodeInvalidArgument) {
		t.Fatalf("tenant relaxing platform ceiling must fail with InvalidArgument, got %v", err)
	}
	unlock := map[string]T3ManagedSettingRuleView{"workflowsEnabled": {Value: false, Locked: false}}
	if _, err := svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{ManagedSettings: &unlock}); !hasErrCode(err, errs.CodeInvalidArgument) {
		t.Fatalf("tenant unlocking platform setting must fail with InvalidArgument, got %v", err)
	}

	stricter := domain.T3RuntimeModeAutoAcceptEdits
	v, err := svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{MaxRuntimeMode: &stricter})
	if err != nil {
		t.Fatalf("UpdateTenantPolicy: %v", err)
	}
	if v.EffectiveMaxRuntimeMode != domain.T3RuntimeModeAutoAcceptEdits {
		t.Fatalf("effective mode = %q, want auto-accept-edits", v.EffectiveMaxRuntimeMode)
	}
	if !db.instances["ins_1"].PolicyRestartRequiredAt.Valid || db.instances["ins_1"].DesiredManagedPolicyDigest == baseDigest {
		t.Fatalf("expected restart required with updated digest, got %+v", db.instances["ins_1"])
	}

	inherit := domain.T3PolicyInherit
	if _, err := svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{MaxRuntimeMode: &inherit}); err != nil {
		t.Fatalf("revert UpdateTenantPolicy: %v", err)
	}
	if !db.clearedRestart["ins_1"] || db.instances["ins_1"].PolicyRestartRequiredAt.Valid {
		t.Fatalf("reverting to applied digest must clear policy_restart_required_at: %+v", db.instances["ins_1"])
	}
}

func TestT3PolicyServiceInstancePreviewAuthzAndSensitiveReadAudit(t *testing.T) {
	db := newT3PolicyTestDB()
	db.tenantPolicies["tnt_1"] = []byte(`{}`)
	db.tenantSecPolicies["tnt_1"] = []byte(`{"allow_member_capabilities":false}`)
	db.instances["ins_1"] = sqlc.AgentInstance{
		ID:                         "ins_1",
		TenantID:                   "tnt_1",
		ProjectID:                  "prj_1",
		OwnerID:                    "usr_owner",
		State:                      string(domain.StateRunning),
		AppliedManagedPolicyDigest: "old_applied_digest",
		DesiredManagedPolicyDigest: "old_desired_digest",
	}
	db.memberships["tnt_1:usr_real_admin"] = sqlc.Membership{
		TenantID: "tnt_1", UserID: "usr_real_admin", Role: authz.TenantAdmin, Status: "active",
	}
	db.memberships["tnt_1:usr_other_member"] = sqlc.Membership{
		TenantID: "tnt_1", UserID: "usr_other_member", Role: authz.Member, Status: "active",
	}
	db.memberships["tnt_1:usr_disabled_admin"] = sqlc.Membership{
		TenantID: "tnt_1", UserID: "usr_disabled_admin", Role: authz.TenantAdmin, Status: "disabled",
	}

	svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))

	otherMemberCtx := t3HumanCtx("usr_other_member", false, "tnt_1", authz.Member)
	if _, err := svc.PreviewTenantPolicy(otherMemberCtx, PreviewTenantT3PolicyInput{InstanceID: "ins_1"}); !hasErrCode(err, errs.CodeNotFound) {
		t.Fatalf("non-owner member must get NotFound, got %v", err)
	}

	impersonatedAdminCtx := t3HumanCtx("usr_super_no_membership", true, "tnt_1", authz.TenantAdmin)
	if _, err := svc.PreviewTenantPolicy(impersonatedAdminCtx, PreviewTenantT3PolicyInput{InstanceID: "ins_1"}); !hasErrCode(err, errs.CodeNotFound) {
		t.Fatalf("super-admin without real memberships tenant_admin row must get NotFound, got %v", err)
	}

	disabledAdminCtx := t3HumanCtx("usr_disabled_admin", false, "tnt_1", authz.TenantAdmin)
	if _, err := svc.PreviewTenantPolicy(disabledAdminCtx, PreviewTenantT3PolicyInput{InstanceID: "ins_1"}); !hasErrCode(err, errs.CodeNotFound) {
		t.Fatalf("disabled tenant_admin membership must get NotFound, got %v", err)
	}

	ownerCtx := t3HumanCtx("usr_owner", false, "tnt_1", authz.Member)
	draftMode := domain.T3RuntimeModeApprovalRequired
	prevOwner, err := svc.PreviewTenantPolicy(ownerCtx, PreviewTenantT3PolicyInput{
		InstanceID:  "ins_1",
		DraftPolicy: &UpdateTenantT3PolicyInput{MaxRuntimeMode: &draftMode},
	})
	if err != nil {
		t.Fatalf("owner PreviewTenantPolicy: %v", err)
	}
	if prevOwner.Scope != "instance" || prevOwner.InstanceID != "ins_1" || !prevOwner.RestartRequired || prevOwner.AppliedDigest != "old_applied_digest" {
		t.Fatalf("unexpected owner preview: %+v", prevOwner)
	}
	if !strings.Contains(mustJSON(t, prevOwner.PolicyJSON), `"mcpServers"`) {
		t.Fatalf("managed_only tenant must include locked mcpServers in instance preview: %v", prevOwner.PolicyJSON)
	}

	realAdminCtx := t3HumanCtx("usr_real_admin", false, "tnt_1", authz.TenantAdmin)
	prevAdmin, err := svc.PreviewTenantPolicy(realAdminCtx, PreviewTenantT3PolicyInput{InstanceID: "ins_1"})
	if err != nil {
		t.Fatalf("real tenant_admin PreviewTenantPolicy: %v", err)
	}
	if prevAdmin.Scope != "instance" || prevAdmin.InstanceID != "ins_1" {
		t.Fatalf("unexpected real admin preview: %+v", prevAdmin)
	}
	if len(db.auditActions) != 2 ||
		db.auditActions[0] != "previewTenantT3Policy" || db.auditResourceTypes[0] != "instance" || db.auditResourceIDs[0] != "ins_1" ||
		db.auditActions[1] != "previewTenantT3Policy" || db.auditResourceTypes[1] != "instance" || db.auditResourceIDs[1] != "ins_1" {
		t.Fatalf("expected 2 sensitive-read instance audits, got actions=%v types=%v ids=%v",
			db.auditActions, db.auditResourceTypes, db.auditResourceIDs)
	}
}

func TestPolicyApplicationViewRequiresCurrentGeneration(t *testing.T) {
	inst := currentPolicyInstance(t)
	view := policyApplicationView(inst)
	if view.State != "loaded" || view.PolicyGeneration != 8 || view.ConfigSeq != 14 {
		t.Fatalf("current generation receipt not reported as loaded: %+v", view)
	}
	inst.PolicyGeneration++
	if view := policyApplicationView(inst); view.State != "unknown" {
		t.Fatalf("stale generation receipt state = %q, want unknown", view.State)
	}
	inst.PolicyReceipt = []byte("not-json")
	if view := policyApplicationView(inst); view.State != "unknown" {
		t.Fatalf("malformed receipt state = %q, want unknown", view.State)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestT3PolicyPreviewRuntimeAccess(t *testing.T) {
	for _, tc := range []struct {
		name         string
		user         string
		role         string
		template     bool
		token        bool
		revoked      bool
		inactive     bool
		runtimeCalls int
		denied       errs.Code
	}{
		{name: "template", user: "usr_owner", role: authz.Member, template: true},
		{name: "member owner", user: "usr_owner", role: authz.Member, runtimeCalls: 1},
		{name: "admin owner", user: "usr_owner", role: authz.TenantAdmin, runtimeCalls: 1},
		{name: "owner read token", user: "usr_owner", role: authz.Member, token: true},
		{name: "owner expired session", user: "usr_owner", role: authz.Member, revoked: true, denied: errs.CodeUnauthenticated},
		{name: "other admin", user: "usr_admin", role: authz.TenantAdmin},
		{name: "other member", user: "usr_member", role: authz.Member, denied: errs.CodeNotFound},
		{name: "inactive admin", user: "usr_disabled", role: authz.TenantAdmin, inactive: true, denied: errs.CodeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := currentPolicyInstance(t)
			db := newT3PolicyTestDB()
			db.tenantPolicies[inst.TenantID] = []byte("{}")
			db.instances[inst.ID] = inst
			mem := sqlc.Membership{UserID: tc.user, TenantID: inst.TenantID, Role: tc.role, Status: "active"}
			if tc.inactive {
				mem.Status = "disabled"
			}
			db.memberships[inst.TenantID+":"+tc.user] = mem
			svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
			calls := 0
			svc.SetPolicyRuntime(func(_ context.Context, got sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				calls++
				if db.inScope || got.OwnerID != tc.user {
					t.Errorf("runtime called inside transaction=%t owner=%t", db.inScope, got.OwnerID == tc.user)
				}
				return runtimeagent.StatusResponse{}, nil
			}, true)
			in := PreviewTenantT3PolicyInput{InstanceID: inst.ID}
			if tc.template {
				in.InstanceID = ""
			}
			db.sessionRevoked = tc.revoked
			ctx := t3HumanCtx(tc.user, false, inst.TenantID, tc.role)
			if tc.token {
				ctx = auth.WithIdentity(ctx, auth.Identity{UserID: tc.user, TokenID: "tok_owner", Scopes: []string{ScopeRead}})
			}
			v, err := svc.PreviewTenantPolicy(ctx, in)
			if calls != tc.runtimeCalls {
				t.Errorf("runtime calls %d, want %d", calls, tc.runtimeCalls)
			}
			if tc.denied != "" {
				if !hasErrCode(err, tc.denied) || len(db.auditActions) != 0 {
					t.Fatalf("unexpected denial or audit: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.template {
				if v.Scope != "template" || len(db.auditActions) != 0 {
					t.Fatal("template accessed instance")
				}
				return
			}
			if v.Scope != "instance" || v.PolicyApplication.State != "unknown" || len(db.auditActions) != 1 || db.auditActions[0] != "previewTenantT3Policy" {
				t.Fatalf("invalid instance preview or audit: %v", db.auditActions)
			}
		})
	}
}

func TestT3PolicyPreviewRechecksOwnerAndGeneration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*t3PolicyTestDB, *sqlc.AgentInstance)
		denied errs.Code
	}{
		{"owner transfer", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.OwnerID = "usr_new" }, errs.CodeNotFound},
		{"project revoked", func(db *t3PolicyTestDB, _ *sqlc.AgentInstance) { db.ownerRevoked = true }, errs.CodePermissionDenied},
		{"session revoked", func(db *t3PolicyTestDB, _ *sqlc.AgentInstance) { db.sessionRevoked = true }, errs.CodeUnauthenticated},
		{"policy blocked", func(db *t3PolicyTestDB, i *sqlc.AgentInstance) {
			db.tenantPolicies[i.TenantID] = []byte(`{"allowed_clients":["remote"]}`)
		}, errs.CodeT3PolicyBlocked},
		{"runtime mutation", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.RuntimeVersionMutationSeq++ }, ""},
		{"boot", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.T3MigrationBootEpoch = "new" }, ""},
		{"process restart", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.T3MigrationMaxSeenBootID++ }, ""},
		{"run", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.RuntimeRunOpID = text("new") }, ""},
		{"target", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.TargetID = text("new") }, ""},
		{"sequence", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.T3MigrationConfigSeq++ }, ""},
		{"generation", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.PolicyGeneration++ }, ""},
		{"revision", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.CapabilitySyncRevision++ }, ""},
		{"stopped", func(_ *t3PolicyTestDB, i *sqlc.AgentInstance) { i.State = "stopped" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := currentPolicyInstance(t)
			db := newT3PolicyTestDB()
			db.tenantPolicies[inst.TenantID] = []byte("{}")
			db.instances[inst.ID] = inst
			svc := NewT3PolicyService(&t3PolicyTestStore{db: db}, audit.NewRecorder(clock.Real{}))
			db.memberships[inst.TenantID+":"+inst.OwnerID] = sqlc.Membership{
				UserID: inst.OwnerID, TenantID: inst.TenantID, Role: authz.TenantAdmin, Status: "active",
			}
			ctx := t3HumanCtx(inst.OwnerID, false, inst.TenantID, authz.TenantAdmin)
			in := PreviewTenantT3PolicyInput{InstanceID: inst.ID}
			calls := 0
			svc.SetPolicyRuntime(func(_ context.Context, old sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				calls++
				updated := old
				tc.change(db, &updated)
				db.instances[inst.ID] = updated
				return runtimeagent.StatusResponse{
					ObservedRunOpID: old.RuntimeRunOpID.String, DrainRunID: old.RuntimeRunOpID.String,
					ObservedConfigSeq: old.T3MigrationConfigSeq, OgInitBootEpoch: old.T3MigrationBootEpoch,
					ManagedPolicy: true, ProviderHotReload: true, CredentialProxy: runtimeagent.CredentialProxyReady,
					ModelGateway: true, Manifest: &domain.RuntimeManifest{Variant: "base"},
				}, nil
			}, true)
			got, err := svc.PreviewTenantPolicy(ctx, in)
			if calls != 1 {
				t.Fatalf("runtime calls=%d", calls)
			}
			if tc.denied != "" {
				if !hasErrCode(err, tc.denied) || got.PolicyJSON != nil || len(db.auditActions) != 0 {
					t.Fatalf("returned preview after revocation: %v", err)
				}
				return
			}
			if err != nil || len(db.auditActions) != 1 {
				t.Fatalf("authorized preview failed: %v", err)
			}
			svc.SetPolicyRuntime(nil, true)
			want, err := svc.PreviewTenantPolicy(ctx, in)
			if err != nil || got.EffectiveDigest != want.EffectiveDigest || got.PolicyApplication.State != "unknown" {
				t.Fatalf("stale runtime data reached preview: %v", err)
			}
		})
	}
}
