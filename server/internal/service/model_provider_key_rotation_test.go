package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestBuildInstanceT3SecretStoreKeyPayload(t *testing.T) {
	t.Parallel()

	masterKey := bytes.Repeat([]byte{0x42}, 32)
	v1Raw, err := buildInstanceT3SecretStoreKeyPayload(masterKey, "ins_rot_01", 1)
	if err != nil {
		t.Fatalf("v1 payload: %v", err)
	}
	var v1 t3SecretStoreKeyPayload
	if err := json.Unmarshal([]byte(v1Raw), &v1); err != nil {
		t.Fatalf("unmarshal v1: %v", err)
	}
	if v1.Version != 1 || v1.InstanceID != "ins_rot_01" || len(v1.PreviousKeys) != 0 {
		t.Fatalf("unexpected v1 payload: %+v", v1)
	}
	v1KeyBytes, err := base64.StdEncoding.DecodeString(v1.Key)
	if err != nil || len(v1KeyBytes) != 32 {
		t.Fatalf("expected 32-byte v1 key, got len=%d err=%v", len(v1KeyBytes), err)
	}

	v2Raw, err := buildInstanceT3SecretStoreKeyPayload(masterKey, "ins_rot_01", 2)
	if err != nil {
		t.Fatalf("v2 payload: %v", err)
	}
	var v2 t3SecretStoreKeyPayload
	if err := json.Unmarshal([]byte(v2Raw), &v2); err != nil {
		t.Fatalf("unmarshal v2: %v", err)
	}
	if v2.Version != 2 || v2.Key == v1.Key || len(v2.PreviousKeys) != 1 {
		t.Fatalf("unexpected v2 payload: %+v", v2)
	}
	if v2.PreviousKeys[0].Version != 1 || v2.PreviousKeys[0].Key != v1.Key {
		t.Fatalf("v2 previous key mismatch: got=%+v want v1=%s", v2.PreviousKeys[0], v1.Key)
	}

	if _, err := buildInstanceT3SecretStoreKeyPayload(masterKey, "ins_rot_01", 0); err == nil {
		t.Fatal("expected error for version 0")
	}
}

type fakeSecretKeyAuditDB struct {
	persistedSnapshotKey []byte
	pendingSnapshotKey   []byte
	auditEntries         []struct {
		tenantID   string
		action     string
		resourceID string
		rawParams  string
		params     map[string]any
	}
	failAuditErr error
}

func (d *fakeSecretKeyAuditDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO audit_logs") {
		if d.failAuditErr != nil {
			return pgconn.CommandTag{}, d.failAuditErr
		}
		tenantText, _ := args[1].(pgtype.Text)
		tenantID := tenantText.String
		action, _ := args[7].(string)
		resourceID, _ := args[9].(string)
		rawBytes, _ := args[10].([]byte)
		var params map[string]any
		_ = json.Unmarshal(rawBytes, &params)
		d.auditEntries = append(d.auditEntries, struct {
			tenantID   string
			action     string
			resourceID string
			rawParams  string
			params     map[string]any
		}{
			tenantID:   tenantID,
			action:     action,
			resourceID: resourceID,
			rawParams:  string(rawBytes),
			params:     params,
		})
	}
	return pgconn.CommandTag{}, nil
}

func (d *fakeSecretKeyAuditDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return fakeEmptyRows{}, nil
}

func (d *fakeSecretKeyAuditDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "security_policy") {
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte(`{"instance_model_gateway":false}`)
			return nil
		}}
	}
	if strings.Contains(sql, "provider_policy") {
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte(`{}`)
			return nil
		}}
	}
	if strings.Contains(sql, "SELECT EXISTS") {
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*bool) = false
			return nil
		}}
	}
	if strings.Contains(sql, "UPDATE agent_instances") && strings.Contains(sql, "snapshot_key") {
		sealed, _ := args[0].([]byte)
		if len(d.persistedSnapshotKey) > 0 {
			out := append([]byte(nil), d.persistedSnapshotKey...)
			return fakeSingleRow{scanFn: func(dest ...any) error {
				*dest[0].(*[]byte) = out
				return nil
			}}
		}
		d.pendingSnapshotKey = append([]byte(nil), sealed...)
		out := append([]byte(nil), sealed...)
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = out
			return nil
		}}
	}
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

type fakeSecretKeyAuditStore struct{ db *fakeSecretKeyAuditDB }

func (s *fakeSecretKeyAuditStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakeSecretKeyAuditStore) runTx(fn func(*sqlc.Queries) error) error {
	s.db.pendingSnapshotKey = nil
	if err := fn(sqlc.New(s.db)); err != nil {
		s.db.pendingSnapshotKey = nil
		return err
	}
	if len(s.db.pendingSnapshotKey) > 0 {
		s.db.persistedSnapshotKey = append([]byte(nil), s.db.pendingSnapshotKey...)
		s.db.pendingSnapshotKey = nil
	}
	return nil
}

func (s *fakeSecretKeyAuditStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return s.runTx(fn)
}

func (s *fakeSecretKeyAuditStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return s.runTx(fn)
}

func (s *fakeSecretKeyAuditStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestInstanceConfigSecretStoreKeyAudit(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	clk := clocktest.New(time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	master := bytes.Repeat([]byte{0x7a}, 32)
	box, err := secret.New(master)
	if err != nil {
		t.Fatalf("NewBox: %v", err)
	}

	db := &fakeSecretKeyAuditDB{}
	svc := NewModelProviderService(&fakeSecretKeyAuditStore{db: db}, audit.NewRecorder(clk), box)
	inst := sqlc.AgentInstance{
		ID:       "ins_audit_key_01",
		TenantID: "ten_audit_01",
	}

	db.failAuditErr = errors.New("audit_logs write failed")
	t3ReadyOpts := lifecycle.ConfigOptions{UserIsolation: true, T3EphemeralReady: true}
	if _, err := svc.InstanceConfig(ctx, inst, t3ReadyOpts); err == nil {
		t.Fatal("expected error when audit fails")
	}
	if len(db.persistedSnapshotKey) != 0 {
		t.Fatalf("expected snapshot key rollback on audit failure, got %d bytes", len(db.persistedSnapshotKey))
	}
	if len(db.auditEntries) != 0 {
		t.Fatalf("expected 0 audit entries on failure, got %d", len(db.auditEntries))
	}

	db.failAuditErr = nil
	cfg1, err := svc.InstanceConfig(ctx, inst, t3ReadyOpts)
	if err != nil {
		t.Fatalf("initial InstanceConfig: %v", err)
	}
	if cfg1.T3SecretStoreKey == "" {
		t.Fatal("expected derived T3SecretStoreKey")
	}
	if len(db.persistedSnapshotKey) != 0 {
		t.Fatalf("T3SecretStoreKey derivation must not mutate SnapshotKey, got %d bytes", len(db.persistedSnapshotKey))
	}
	if len(db.auditEntries) != 1 {
		t.Fatalf("expected 1 audit entry on initial derive, got %d", len(db.auditEntries))
	}
	e1 := db.auditEntries[0]
	if e1.action != "useInstanceSecretStoreKey" || e1.tenantID != inst.TenantID || e1.resourceID != inst.ID {
		t.Fatalf("unexpected initial audit entry: %+v", e1)
	}
	if e1.params["operation"] != "derive" || e1.params["key_version"] != float64(t3SecretStoreActiveKeyVersion) {
		t.Fatalf("unexpected initial audit params: %+v", e1.params)
	}
	var parsedPayload t3SecretStoreKeyPayload
	if err := json.Unmarshal([]byte(cfg1.T3SecretStoreKey), &parsedPayload); err != nil {
		t.Fatalf("unmarshal T3SecretStoreKey: %v", err)
	}
	if strings.Contains(e1.rawParams, parsedPayload.Key) {
		t.Fatalf("audit params leaked key material: %s", e1.rawParams)
	}

	rawSnapKeyA := bytes.Repeat([]byte{0x99}, 32)
	sealedSnapKeyA, err := box.Seal(rawSnapKeyA, snapshotKeyPurpose(inst.TenantID, "instance:"+inst.ID))
	if err != nil {
		t.Fatalf("seal snapshot key: %v", err)
	}
	instWithSnapKey := inst
	instWithSnapKey.SnapshotKey = sealedSnapKeyA
	cfg2, err := svc.InstanceConfig(ctx, instWithSnapKey, t3ReadyOpts)
	if err != nil {
		t.Fatalf("with-snapshot-key InstanceConfig: %v", err)
	}
	if cfg2.T3SecretStoreKey != cfg1.T3SecretStoreKey {
		t.Fatal("expected T3SecretStoreKey to remain completely independent of SnapshotKey")
	}
	fromSnapKey, err := buildInstanceT3SecretStoreKeyPayload(rawSnapKeyA, inst.ID, t3SecretStoreActiveKeyVersion)
	if err != nil {
		t.Fatalf("build from snapshot key: %v", err)
	}
	if fromSnapKey == cfg1.T3SecretStoreKey {
		t.Fatal("T3SecretStoreKey must not be derivable from SnapshotKey")
	}

	instB := sqlc.AgentInstance{
		ID:          "ins_audit_key_02",
		TenantID:    inst.TenantID,
		SnapshotKey: sealedSnapKeyA,
	}
	cfgB, err := svc.InstanceConfig(ctx, instB, t3ReadyOpts)
	if err != nil {
		t.Fatalf("instance B InstanceConfig: %v", err)
	}
	if cfgB.T3SecretStoreKey == cfg1.T3SecretStoreKey {
		t.Fatal("distinct instances must derive distinct T3SecretStoreKeys")
	}
	if len(db.auditEntries) != 3 {
		t.Fatalf("expected 3 audit entries total, got %d", len(db.auditEntries))
	}
	e2 := db.auditEntries[1]
	if e2.action != "useInstanceSecretStoreKey" || e2.params["operation"] != "derive" || e2.params["key_version"] != float64(t3SecretStoreActiveKeyVersion) {
		t.Fatalf("unexpected reuse audit entry: %+v", e2)
	}
	if strings.Contains(e2.rawParams, parsedPayload.Key) {
		t.Fatalf("reuse audit params leaked key material: %s", e2.rawParams)
	}
}
