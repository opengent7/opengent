package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ephemeralReleaseFakeRows struct {
	pgx.Rows
	count int
	idx   int
	scan  func(i int, dest ...any) error
	err   error
}

func (r *ephemeralReleaseFakeRows) Next() bool {
	r.idx++
	return r.idx < r.count
}

func (r *ephemeralReleaseFakeRows) Scan(dest ...any) error                     { return r.scan(r.idx, dest...) }
func (*ephemeralReleaseFakeRows) Close()                                       {}
func (r *ephemeralReleaseFakeRows) Err() error                                 { return r.err }
func (*ephemeralReleaseFakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*ephemeralReleaseFakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }

type fakeReleaseInstance struct {
	id                   string
	tenantID             string
	projectID            string
	state                string
	desiredState         string
	dataClass            string
	statusReason         string
	statusMessage        string
	sessionRevokeVersion int32
	deleteAfter          pgtype.Timestamptz
}

type ephemeralReleaseFakeTx struct {
	pgx.Tx
	leases         map[string]sqlc.EphemeralInstanceLease
	instances      map[string]*fakeReleaseInstance
	recoveries     map[string]bool
	activeOpInsts  map[string]bool
	insertedOps    []string
	updatedIDs     []string
	updatedTrans   []bool
	leaseQueryIDs  []string
	lockQueryIDs   []string
	notifyCalls    int
	queryCalls     int
	execCalls      int
	queryRowCalls  int
	listLeasesErr  error
	lockErr        error
	recoveriesErr  error
	insertOpsErr   error
	updateInstsErr error
	notifyErr      error
}

func newEphemeralReleaseFakeTx() *ephemeralReleaseFakeTx {
	return &ephemeralReleaseFakeTx{
		leases:        make(map[string]sqlc.EphemeralInstanceLease),
		instances:     make(map[string]*fakeReleaseInstance),
		recoveries:    make(map[string]bool),
		activeOpInsts: make(map[string]bool),
	}
}

func (tx *ephemeralReleaseFakeTx) addEphemeral(id, state, ownerKind, ownerRef string) *fakeReleaseInstance {
	inst := &fakeReleaseInstance{
		id:            id,
		tenantID:      "tnt_1",
		projectID:     "prj_1",
		state:         state,
		desiredState:  "running",
		dataClass:     domain.DataClassEphemeral,
		statusReason:  "prior_reason",
		statusMessage: "prior_msg",
	}
	tx.instances[id] = inst
	tx.leases[id] = sqlc.EphemeralInstanceLease{
		ID:         "eil_" + id,
		TenantID:   "tnt_1",
		InstanceID: id,
		OwnerKind:  ownerKind,
		OwnerRefID: ownerRef,
	}
	return inst
}

func (tx *ephemeralReleaseFakeTx) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	tx.queryCalls++
	switch {
	case strings.Contains(query, "-- name: ListEphemeralLeasesByInstances "):
		if tx.listLeasesErr != nil {
			return nil, tx.listLeasesErr
		}
		ids := args[1].([]string)
		tx.leaseQueryIDs = slices.Clone(ids)
		var out []sqlc.ListEphemeralLeasesByInstancesRow
		for _, id := range ids {
			if l, ok := tx.leases[id]; ok {
				out = append(out, sqlc.ListEphemeralLeasesByInstancesRow{
					InstanceID: l.InstanceID,
					OwnerKind:  l.OwnerKind,
					OwnerRefID: l.OwnerRefID,
				})
			}
		}
		return &ephemeralReleaseFakeRows{
			count: len(out),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				*dest[0].(*string) = out[i].InstanceID
				*dest[1].(*string) = out[i].OwnerKind
				*dest[2].(*string) = out[i].OwnerRefID
				return nil
			},
		}, nil

	case strings.Contains(query, "FROM agent_instances") && strings.Contains(query, "ORDER BY id") && strings.Contains(query, "FOR UPDATE"):
		if tx.lockErr != nil {
			return nil, tx.lockErr
		}
		ids := args[1].([]string)
		tx.lockQueryIDs = slices.Clone(ids)
		sorted := slices.Clone(ids)
		slices.Sort(sorted)
		var out []*fakeReleaseInstance
		for _, id := range sorted {
			if inst, ok := tx.instances[id]; ok && inst.state != string(domain.StatePurged) {
				out = append(out, inst)
			}
		}
		return &ephemeralReleaseFakeRows{
			count: len(out),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				*dest[0].(*string) = out[i].id
				*dest[1].(*string) = out[i].projectID
				*dest[2].(*string) = out[i].state
				*dest[3].(*string) = out[i].dataClass
				return nil
			},
		}, nil

	case strings.Contains(query, "-- name: ListInstanceRecoveriesByIDs "):
		if tx.recoveriesErr != nil {
			return nil, tx.recoveriesErr
		}
		ids := args[1].([]string)
		var out []string
		for _, id := range ids {
			if tx.recoveries[id] {
				out = append(out, id)
			}
		}
		return &ephemeralReleaseFakeRows{
			count: len(out),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				*dest[0].(*string) = out[i]
				return nil
			},
		}, nil

	case strings.Contains(query, "INSERT INTO operations"):
		if tx.insertOpsErr != nil {
			return nil, tx.insertOpsErr
		}
		opIDs := args[3].([]string)
		instIDs := args[5].([]string)
		type inserted struct{ opID, instID string }
		var out []inserted
		for i, instID := range instIDs {
			if tx.activeOpInsts[instID] {
				continue
			}
			tx.activeOpInsts[instID] = true
			tx.insertedOps = append(tx.insertedOps, opIDs[i])
			out = append(out, inserted{opID: opIDs[i], instID: instID})
		}
		return &ephemeralReleaseFakeRows{
			count: len(out),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				*dest[0].(*string) = out[i].opID
				*dest[1].(*string) = out[i].instID
				return nil
			},
		}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (tx *ephemeralReleaseFakeTx) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	tx.execCalls++
	switch {
	case strings.Contains(query, "UPDATE agent_instances AS a"):
		if tx.updateInstsErr != nil {
			return pgconn.CommandTag{}, tx.updateInstsErr
		}
		deleteAfter := args[1].(pgtype.Timestamptz)
		instIDs := args[2].([]string)
		transitioned := args[3].([]bool)
		tx.updatedIDs = slices.Clone(instIDs)
		tx.updatedTrans = slices.Clone(transitioned)
		affected := 0
		for i, id := range instIDs {
			inst, ok := tx.instances[id]
			if !ok || inst.state == string(domain.StatePurged) {
				continue
			}
			affected++
			inst.desiredState = "stopped"
			inst.sessionRevokeVersion++
			inst.deleteAfter = deleteAfter
			if transitioned[i] {
				inst.state = string(domain.StateDeleting)
				inst.statusReason = ""
				inst.statusMessage = ""
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", affected)), nil

	case strings.Contains(query, "pg_notify"):
		if tx.notifyErr != nil {
			return pgconn.CommandTag{}, tx.notifyErr
		}
		tx.notifyCalls++
		return pgconn.NewCommandTag("SELECT 1"), nil

	case strings.Contains(query, "-- name: NotifyModelGatewayCache "):
		tx.notifyCalls++
		return pgconn.NewCommandTag("SELECT 1"), nil

	case strings.Contains(query, "-- name: SetInstanceDesiredState "):
		inst := tx.instances[args[2].(string)]
		inst.desiredState = args[0].(string)
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: MarkInstanceSessionRevokePending "):
		inst := tx.instances[args[1].(string)]
		inst.sessionRevokeVersion++
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: SetInstanceDeleteAfter "):
		inst := tx.instances[args[2].(string)]
		inst.deleteAfter = args[0].(pgtype.Timestamptz)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (tx *ephemeralReleaseFakeTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	tx.queryRowCalls++
	switch {
	case strings.Contains(query, "-- name: GetEphemeralLeaseByInstance "):
		l, ok := tx.leases[args[1].(string)]
		if !ok {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return ephemeralLeaseRow{val: l}

	case strings.Contains(query, "-- name: LockInstance "):
		inst, ok := tx.instances[args[1].(string)]
		if !ok || inst.state == string(domain.StatePurged) {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = inst.id
			*dest[1].(*string) = inst.tenantID
			*dest[2].(*string) = inst.projectID
			*dest[5].(*string) = inst.state
			*dest[6].(*string) = inst.desiredState
			*dest[68].(*string) = inst.dataClass
			return nil
		}}

	case strings.Contains(query, "-- name: CreateOperation "):
		instID := args[3].(string)
		if tx.activeOpInsts[instID] {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		tx.activeOpInsts[instID] = true
		tx.insertedOps = append(tx.insertedOps, args[0].(string))
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			*dest[1].(*string) = args[1].(string)
			*dest[2].(*string) = args[2].(string)
			*dest[3].(*string) = instID
			*dest[4].(*string) = args[4].(string)
			*dest[5].(*string) = args[5].(string)
			return nil
		}}

	case strings.Contains(query, "-- name: UpdateInstanceState "):
		inst := tx.instances[args[4].(string)]
		inst.state = args[0].(string)
		inst.statusReason = args[1].(string)
		inst.statusMessage = args[2].(string)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = inst.id
			*dest[1].(*string) = inst.tenantID
			*dest[2].(*string) = inst.projectID
			*dest[5].(*string) = inst.state
			*dest[6].(*string) = inst.desiredState
			return nil
		}}

	case strings.Contains(query, "-- name: GetInstanceRecovery "):
		instID := args[1].(string)
		if !tx.recoveries[instID] {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = instID
			return nil
		}}
	}
	return funcRow{scan: func(...any) error { return fmt.Errorf("unexpected QueryRow: %s", query) }}
}

func TestReleaseEphemeralsInTxBoundaryMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("empty_input_is_zero_sql_noop", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		svc := &InstanceService{clock: fixedClock(now)}
		for _, items := range [][]EphemeralReleaseItem{nil, {}} {
			rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", items)
			if err != nil || rel != 0 {
				t.Fatalf("ReleaseEphemeralsInTx(%v) = (%d, %v), want (0, nil)", items, rel, err)
			}
		}
		if tx.queryCalls != 0 || tx.execCalls != 0 || tx.queryRowCalls != 0 {
			t.Fatalf("expected 0 SQL calls for empty batch, got q=%d e=%d qr=%d", tx.queryCalls, tx.execCalls, tx.queryRowCalls)
		}
	})

	t.Run("unsorted_and_deduped_ids_lock_in_sorted_order", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		tx.addEphemeral("ins_c", string(domain.StateDeleting), domain.EphemeralOwnerAgentEval, "evt_c")
		tx.addEphemeral("ins_a", string(domain.StateStarting), domain.EphemeralOwnerAgentEval, "evt_a")
		tx.addEphemeral("ins_b", string(domain.StatePurged), domain.EphemeralOwnerAgentEval, "evt_b")

		svc := &InstanceService{clock: fixedClock(now)}
		items := []EphemeralReleaseItem{
			{InstanceID: "ins_c", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_c"},
			{InstanceID: "ins_a", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_a"},
			{InstanceID: "ins_b", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_b"},
			{InstanceID: "ins_a", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_a"},
		}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", items)
		if err != nil || rel != 0 {
			t.Fatalf("ReleaseEphemeralsInTx = (%d, %v), want (0, nil)", rel, err)
		}
		wantSorted := []string{"ins_a", "ins_b", "ins_c"}
		if !reflect.DeepEqual(tx.leaseQueryIDs, wantSorted) {
			t.Fatalf("leaseQueryIDs = %v, want sorted %v", tx.leaseQueryIDs, wantSorted)
		}
		if !reflect.DeepEqual(tx.lockQueryIDs, wantSorted) {
			t.Fatalf("lockQueryIDs = %v, want sorted %v", tx.lockQueryIDs, wantSorted)
		}
		if tx.queryCalls != 2 || tx.execCalls != 0 || tx.notifyCalls != 0 {
			t.Fatalf("expected only 2 read queries for all-noop batch, got q=%d e=%d n=%d", tx.queryCalls, tx.execCalls, tx.notifyCalls)
		}
	})

	t.Run("missing_lease_or_owner_mismatch_rejects_before_locking", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			items   []EphemeralReleaseItem
			wantMsg string
		}{
			{
				name: "missing_lease",
				items: []EphemeralReleaseItem{
					{InstanceID: "ins_ok", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_ok"},
					{InstanceID: "ins_missing", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_missing"},
				},
				wantMsg: "not an internally leased ephemeral instance",
			},
			{
				name: "empty_instance_id",
				items: []EphemeralReleaseItem{
					{InstanceID: "", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_1"},
				},
				wantMsg: "not an internally leased ephemeral instance",
			},
			{
				name: "wrong_owner_kind",
				items: []EphemeralReleaseItem{
					{InstanceID: "ins_ok", OwnerKind: domain.EphemeralOwnerRuntimeVerification, OwnerRefID: "evt_ok"},
				},
				wantMsg: "ephemeral lease owner mismatch",
			},
			{
				name: "wrong_owner_ref_id",
				items: []EphemeralReleaseItem{
					{InstanceID: "ins_ok", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_other"},
				},
				wantMsg: "ephemeral lease owner mismatch",
			},
			{
				name: "duplicate_instance_with_conflicting_owner",
				items: []EphemeralReleaseItem{
					{InstanceID: "ins_ok", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_ok"},
					{InstanceID: "ins_ok", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_other"},
				},
				wantMsg: "ephemeral lease owner mismatch",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tx := newEphemeralReleaseFakeTx()
				tx.addEphemeral("ins_ok", string(domain.StateRunning), domain.EphemeralOwnerAgentEval, "evt_ok")
				svc := &InstanceService{clock: fixedClock(now)}
				rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", tc.items)
				if rel != 0 || errs.From(err).Code != errs.CodePermissionDenied || !strings.Contains(err.Error(), tc.wantMsg) {
					t.Fatalf("got (%d, %v), want CodePermissionDenied containing %q", rel, err, tc.wantMsg)
				}
				if len(tx.lockQueryIDs) != 0 || tx.execCalls != 0 {
					t.Fatalf("must reject before locking/mutating: lock=%v exec=%d", tx.lockQueryIDs, tx.execCalls)
				}
			})
		}
	})

	t.Run("durable_instance_rejected_even_when_deleting_or_mixed", func(t *testing.T) {
		t.Parallel()
		for _, state := range []domain.InstanceState{domain.StateRunning, domain.StateDeleting} {
			t.Run(string(state), func(t *testing.T) {
				t.Parallel()
				tx := newEphemeralReleaseFakeTx()
				tx.addEphemeral("ins_eph", string(domain.StateRunning), domain.EphemeralOwnerAgentEval, "evt_eph")
				dur := tx.addEphemeral("ins_dur", string(state), domain.EphemeralOwnerAgentEval, "evt_dur")
				dur.dataClass = domain.DataClassDurable
				svc := &InstanceService{clock: fixedClock(now)}
				rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", []EphemeralReleaseItem{
					{InstanceID: "ins_eph", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_eph"},
					{InstanceID: "ins_dur", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_dur"},
				})
				if rel != 0 || errs.From(err).Code != errs.CodePermissionDenied || !strings.Contains(err.Error(), "durable") {
					t.Fatalf("got (%d, %v), want CodePermissionDenied durable", rel, err)
				}
				if tx.execCalls != 0 || len(tx.insertedOps) != 0 {
					t.Fatalf("durable check must reject before any mutation: exec=%d ops=%v", tx.execCalls, tx.insertedOps)
				}
			})
		}
	})

	t.Run("all_transitional_states_skipped_without_recovery_query_or_mutation", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		var items []EphemeralReleaseItem
		for i, st := range domain.AllInstanceStates {
			if !st.IsTransitional() && st != domain.StatePurged {
				continue
			}
			id := fmt.Sprintf("ins_%02d_%s", i, st)
			ref := fmt.Sprintf("evt_%02d", i)
			tx.addEphemeral(id, string(st), domain.EphemeralOwnerAgentEval, ref)
			items = append(items, EphemeralReleaseItem{InstanceID: id, OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: ref})
		}
		svc := &InstanceService{clock: fixedClock(now)}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", items)
		if err != nil || rel != 0 {
			t.Fatalf("got (%d, %v), want (0, nil)", rel, err)
		}
		if tx.queryCalls != 2 || tx.execCalls != 0 || tx.notifyCalls != 0 {
			t.Fatalf("expected only 2 queries (leases + lock), got q=%d e=%d n=%d", tx.queryCalls, tx.execCalls, tx.notifyCalls)
		}
	})

	t.Run("all_conflict_updates_desired_revoke_delete_after_and_notifies_cache", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		inst1 := tx.addEphemeral("ins_1", string(domain.StateRunning), domain.EphemeralOwnerAgentEval, "evt_1")
		inst2 := tx.addEphemeral("ins_2", string(domain.StateStopped), domain.EphemeralOwnerAgentEval, "evt_2")
		tx.activeOpInsts["ins_1"] = true
		tx.activeOpInsts["ins_2"] = true

		svc := &InstanceService{clock: fixedClock(now)}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", []EphemeralReleaseItem{
			{InstanceID: "ins_2", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_2"},
			{InstanceID: "ins_1", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_1"},
		})
		if err != nil || rel != 0 {
			t.Fatalf("all-conflict ReleaseEphemeralsInTx = (%d, %v), want (0, nil)", rel, err)
		}
		if !reflect.DeepEqual(tx.updatedIDs, []string{"ins_1", "ins_2"}) || !reflect.DeepEqual(tx.updatedTrans, []bool{false, false}) {
			t.Fatalf("updatedIDs=%v updatedTrans=%v", tx.updatedIDs, tx.updatedTrans)
		}
		for _, inst := range []*fakeReleaseInstance{inst1, inst2} {
			if inst.desiredState != "stopped" || inst.sessionRevokeVersion != 1 || !inst.deleteAfter.Time.Equal(now) {
				t.Fatalf("inst %s pre-conflict fields mismatch: %+v", inst.id, inst)
			}
			if inst.statusReason != "prior_reason" || inst.statusMessage != "prior_msg" {
				t.Fatalf("inst %s status reason/msg mutated on conflict: %+v", inst.id, inst)
			}
		}
		if inst1.state != string(domain.StateRunning) || inst2.state != string(domain.StateStopped) {
			t.Fatalf("states mutated on conflict: %s, %s", inst1.state, inst2.state)
		}
		if tx.notifyCalls != 1 {
			t.Fatalf("notifyCalls = %d, want 1 when conflict-only batch mutated instances", tx.notifyCalls)
		}
	})

	t.Run("fallback_conflict_only_notifies_cache_once", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		inst := tx.addEphemeral("ins_rec_conflict", string(domain.StateRunning), domain.EphemeralOwnerAgentEval, "evt_rec")
		tx.recoveries["ins_rec_conflict"] = true
		tx.activeOpInsts["ins_rec_conflict"] = true

		svc := &InstanceService{clock: fixedClock(now)}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", []EphemeralReleaseItem{
			{InstanceID: "ins_rec_conflict", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_rec"},
		})
		if err != nil || rel != 0 {
			t.Fatalf("fallback conflict ReleaseEphemeralsInTx = (%d, %v), want (0, nil)", rel, err)
		}
		if inst.desiredState != "stopped" || inst.sessionRevokeVersion != 1 {
			t.Fatalf("fallback conflict mutations missing: %+v", inst)
		}
		if tx.notifyCalls != 1 {
			t.Fatalf("notifyCalls = %d, want 1 when fallback conflict mutated instance", tx.notifyCalls)
		}
	})

	t.Run("nil_queue_errors_after_inserting_ops_and_nil_clock_safe", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		tx.addEphemeral("ins_1", string(domain.StateRunning), domain.EphemeralOwnerAgentEval, "evt_1")
		svc := &InstanceService{}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", []EphemeralReleaseItem{
			{InstanceID: "ins_1", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_1"},
		})
		if rel != 0 || !errors.Is(err, lifecycle.ErrQueueNotStarted) {
			t.Fatalf("got (%d, %v), want ErrQueueNotStarted", rel, err)
		}
	})

	t.Run("archived_only_batch_uses_fallback_complete_and_notifies_once", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		inst := tx.addEphemeral("ins_arch", string(domain.StateArchived), domain.EphemeralOwnerAgentEval, "evt_arch")
		svc := &InstanceService{clock: fixedClock(now)}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", []EphemeralReleaseItem{
			{InstanceID: "ins_arch", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_arch"},
		})
		if err != nil || rel != 1 {
			t.Fatalf("archived fallback = (%d, %v), want (1, nil)", rel, err)
		}
		if inst.state != string(domain.StatePurged) {
			t.Fatalf("archived inst state = %q, want purged", inst.state)
		}
		if tx.notifyCalls != 1 {
			t.Fatalf("notifyCalls = %d, want 1", tx.notifyCalls)
		}
	})

	t.Run("delete_pending_with_recovery_errors_via_fallback", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		tx.addEphemeral("ins_dp", string(domain.StateDeletePending), domain.EphemeralOwnerAgentEval, "evt_dp")
		tx.recoveries["ins_dp"] = true
		svc := &InstanceService{clock: fixedClock(now)}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), tx, "tnt_1", []EphemeralReleaseItem{
			{InstanceID: "ins_dp", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_dp"},
		})
		if rel != 0 || !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("delete_pending+recovery = (%d, %v), want domain.ErrInvalidState", rel, err)
		}
	})

	t.Run("nil_tx_falls_back_sequentially_with_dedup", func(t *testing.T) {
		t.Parallel()
		tx := newEphemeralReleaseFakeTx()
		inst := tx.addEphemeral("ins_arch", string(domain.StateArchived), domain.EphemeralOwnerAgentEval, "evt_arch")
		svc := &InstanceService{clock: fixedClock(now)}
		rel, err := svc.ReleaseEphemeralsInTx(ctx, sqlc.New(tx), nil, "tnt_1", []EphemeralReleaseItem{
			{InstanceID: "ins_arch", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_arch"},
			{InstanceID: "ins_arch", OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_arch"},
		})
		if err != nil || rel != 1 {
			t.Fatalf("nil tx fallback = (%d, %v), want (1, nil)", rel, err)
		}
		if inst.state != string(domain.StatePurged) {
			t.Fatalf("inst state = %q, want purged", inst.state)
		}
	})
}
