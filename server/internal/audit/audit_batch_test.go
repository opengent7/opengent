package audit

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type steppingClock struct {
	mu   sync.Mutex
	cur  time.Time
	step time.Duration
}

func (c *steppingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.cur
	c.cur = c.cur.Add(c.step)
	return out
}

type fakeAuditBatchWriter struct {
	singleCalls     []sqlc.InsertAuditLogParams
	idempotentCalls []sqlc.InsertAuditLogIdempotentParams
	batchCalls      []sqlc.InsertAuditLogsBatchParams
	singleErr       error
	batchErr        error
}

func (w *fakeAuditBatchWriter) InsertAuditLog(_ context.Context, arg sqlc.InsertAuditLogParams) error {
	if w.singleErr != nil {
		return w.singleErr
	}
	w.singleCalls = append(w.singleCalls, arg)
	return nil
}

func (w *fakeAuditBatchWriter) InsertAuditLogIdempotent(_ context.Context, arg sqlc.InsertAuditLogIdempotentParams) error {
	if w.singleErr != nil {
		return w.singleErr
	}
	w.idempotentCalls = append(w.idempotentCalls, arg)
	return nil
}

func (w *fakeAuditBatchWriter) InsertAuditLogsBatch(_ context.Context, arg sqlc.InsertAuditLogsBatchParams) error {
	if w.batchErr != nil {
		return w.batchErr
	}
	w.batchCalls = append(w.batchCalls, arg)
	return nil
}

type singleOnlyAuditWriter struct {
	calls []sqlc.InsertAuditLogParams
}

func (w *singleOnlyAuditWriter) InsertAuditLog(_ context.Context, arg sqlc.InsertAuditLogParams) error {
	w.calls = append(w.calls, arg)
	return nil
}

func expandBatchRows(arg sqlc.InsertAuditLogsBatchParams) []sqlc.InsertAuditLogParams {
	n := len(arg.Ids)
	out := make([]sqlc.InsertAuditLogParams, n)
	for i := range n {
		out[i] = sqlc.InsertAuditLogParams{
			ID:           arg.Ids[i],
			TenantID:     pgtype.Text{String: arg.TenantIds[i], Valid: arg.TenantIds[i] != ""},
			ActorType:    arg.ActorTypes[i],
			ActorID:      arg.ActorIds[i],
			ActorRole:    arg.ActorRoles[i],
			Ip:           arg.Ips[i],
			UserAgent:    arg.UserAgents[i],
			Action:       arg.Actions[i],
			ResourceType: arg.ResourceTypes[i],
			ResourceID:   arg.ResourceIds[i],
			ParamsDigest: []byte(arg.ParamsDigests[i]),
			Result:       arg.Results[i],
			CreatedAt:    arg.CreatedAts[i],
		}
	}
	return out
}

func assertAuditRowsParity(t *testing.T, got, want []sqlc.InsertAuditLogParams) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("row count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ID == "" || w.ID == "" {
			t.Fatalf("row %d: expected generated IDs, got %q vs %q", i, g.ID, w.ID)
		}
		if g.TenantID != w.TenantID {
			t.Fatalf("row %d TenantID = %+v, want %+v", i, g.TenantID, w.TenantID)
		}
		if g.ActorType != w.ActorType || g.ActorID != w.ActorID || g.ActorRole != w.ActorRole {
			t.Fatalf("row %d actor = (%q,%q,%q), want (%q,%q,%q)", i, g.ActorType, g.ActorID, g.ActorRole, w.ActorType, w.ActorID, w.ActorRole)
		}
		if g.Ip != w.Ip || g.UserAgent != w.UserAgent {
			t.Fatalf("row %d client = (%q,%q), want (%q,%q)", i, g.Ip, g.UserAgent, w.Ip, w.UserAgent)
		}
		if g.Action != w.Action || g.ResourceType != w.ResourceType || g.ResourceID != w.ResourceID {
			t.Fatalf("row %d target = (%q,%q,%q), want (%q,%q,%q)", i, g.Action, g.ResourceType, g.ResourceID, w.Action, w.ResourceType, w.ResourceID)
		}
		if g.Result != w.Result {
			t.Fatalf("row %d Result = %q, want %q", i, g.Result, w.Result)
		}
		if !g.CreatedAt.Valid || !w.CreatedAt.Valid || !g.CreatedAt.Time.Equal(w.CreatedAt.Time) {
			t.Fatalf("row %d CreatedAt = %+v, want %+v", i, g.CreatedAt, w.CreatedAt)
		}
		var gm, wm map[string]any
		if err := json.Unmarshal(g.ParamsDigest, &gm); err != nil {
			t.Fatalf("row %d invalid got ParamsDigest %q: %v", i, g.ParamsDigest, err)
		}
		if err := json.Unmarshal(w.ParamsDigest, &wm); err != nil {
			t.Fatalf("row %d invalid want ParamsDigest %q: %v", i, w.ParamsDigest, err)
		}
		if !reflect.DeepEqual(gm, wm) {
			t.Fatalf("row %d ParamsDigest = %v, want %v", i, gm, wm)
		}
	}
}

func TestRecordBatchFieldParityAndBoundaries(t *testing.T) {
	baseTime := time.Unix(1_800_000_000, 0).UTC()
	ci := clientinfo.Info{IP: "203.0.113.42", UserAgent: "og-test/1.0"}

	userTenantCtx := clientinfo.With(
		tenant.With(
			auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", TokenID: "tok_99"}),
			tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
		),
		ci,
	)
	superAdminCtx := clientinfo.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_sa", IsSuperAdmin: true}),
		ci,
	)
	serviceAccountCtx := clientinfo.With(
		tenant.With(
			auth.WithIdentity(context.Background(), auth.Identity{UserID: "sa_1", TokenID: "sat_7"}),
			tenant.Scope{TenantID: "tnt_2", Role: authz.Member},
		),
		ci,
	)

	cases := []struct {
		name            string
		ctx             context.Context
		entries         []Entry
		wantBatchCalls  int
		wantSingleCalls int
		wantSuccess     bool
		wantFailure     bool
	}{
		{
			name:            "empty slice is noop",
			ctx:             userTenantCtx,
			entries:         nil,
			wantBatchCalls:  0,
			wantSingleCalls: 0,
		},
		{
			name: "single entry delegates to Record",
			ctx:  userTenantCtx,
			entries: []Entry{
				{Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: "mce_1", Params: map[string]any{"k": "v"}},
			},
			wantBatchCalls:  0,
			wantSingleCalls: 1,
			wantSuccess:     true,
		},
		{
			name: "heterogeneous tenant batch with user, system, failure, empty params",
			ctx:  userTenantCtx,
			entries: []Entry{
				{Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: "mce_1", Params: map[string]any{"backend_model": "gpt-5", "enabled": true}},
				{TenantID: "tnt_explicit", ActorType: ActorSystem, ActorID: "model-sync", Action: "autoDisableModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: "mce_2", Params: map[string]any{"reason": "upstream_missing"}},
				{Action: "syncModelGatewayProviderModels", ResourceType: "model_gateway_provider", ResourceID: "mgw_1", Result: ResultFailure},
			},
			wantBatchCalls:  1,
			wantSingleCalls: 0,
			wantSuccess:     true,
			wantFailure:     true,
		},
		{
			name: "super admin without tenant leaves tenant_id null",
			ctx:  superAdminCtx,
			entries: []Entry{
				{Action: "actA", ResourceType: "resA", ResourceID: "id_1"},
				{Action: "actB", ResourceType: "resB", ResourceID: "id_2", TenantID: "tnt_override"},
			},
			wantBatchCalls:  1,
			wantSingleCalls: 0,
			wantSuccess:     true,
		},
		{
			name: "service account actor preserves actor type and api_token_id",
			ctx:  serviceAccountCtx,
			entries: []Entry{
				{Action: "act1", ResourceType: "res1", ResourceID: "r1", Params: map[string]any{"a": 1}},
				{Action: "act2", ResourceType: "res2", ResourceID: "r2", Params: map[string]any{"b": 2}},
			},
			wantBatchCalls:  1,
			wantSingleCalls: 0,
			wantSuccess:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origParams := make([]map[string]any, len(tc.entries))
			for i, e := range tc.entries {
				if e.Params != nil {
					cp := make(map[string]any, len(e.Params))
					for k, v := range e.Params {
						cp[k] = v
					}
					origParams[i] = cp
				}
			}

			seqRec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
			seqWriter := &fakeAuditBatchWriter{}
			seqCtx, seqTracker := WithTracker(tc.ctx)
			for _, e := range tc.entries {
				if err := seqRec.Record(seqCtx, seqWriter, e); err != nil {
					t.Fatalf("sequential Record: %v", err)
				}
			}

			batchRec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
			batchWriter := &fakeAuditBatchWriter{}
			batchCtx, batchTracker := WithTracker(tc.ctx)
			if err := batchRec.RecordBatch(batchCtx, batchWriter, tc.entries); err != nil {
				t.Fatalf("RecordBatch: %v", err)
			}

			if len(batchWriter.batchCalls) != tc.wantBatchCalls {
				t.Fatalf("batchCalls = %d, want %d", len(batchWriter.batchCalls), tc.wantBatchCalls)
			}
			if len(batchWriter.singleCalls) != tc.wantSingleCalls {
				t.Fatalf("singleCalls = %d, want %d", len(batchWriter.singleCalls), tc.wantSingleCalls)
			}

			gotRows := append([]sqlc.InsertAuditLogParams(nil), batchWriter.singleCalls...)
			for _, b := range batchWriter.batchCalls {
				gotRows = append(gotRows, expandBatchRows(b)...)
			}
			assertAuditRowsParity(t, gotRows, seqWriter.singleCalls)

			gotSucc, gotFail := batchTracker.Recorded()
			seqSucc, seqFail := seqTracker.Recorded()
			if gotSucc != tc.wantSuccess || gotFail != tc.wantFailure || gotSucc != seqSucc || gotFail != seqFail {
				t.Fatalf("tracker = (%v,%v), seq=(%v,%v), want (%v,%v)", gotSucc, gotFail, seqSucc, seqFail, tc.wantSuccess, tc.wantFailure)
			}
			for i, e := range tc.entries {
				if !reflect.DeepEqual(e.Params, origParams[i]) {
					t.Fatalf("entry %d Params mutated: got %v, want %v", i, e.Params, origParams[i])
				}
			}
		})
	}
}

func TestRecordBatchFallbacksAndErrors(t *testing.T) {
	baseTime := time.Unix(1_800_000_000, 0).UTC()
	ctx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
	)

	t.Run("non-batch Writer falls back to InsertAuditLog", func(t *testing.T) {
		rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
		w := &singleOnlyAuditWriter{}
		tctx, tr := WithTracker(ctx)
		entries := []Entry{
			{Action: "a1", ResourceType: "r", ResourceID: "1"},
			{Action: "a2", ResourceType: "r", ResourceID: "2"},
		}
		if err := rec.RecordBatch(tctx, w, entries); err != nil {
			t.Fatalf("RecordBatch: %v", err)
		}
		if len(w.calls) != 2 || w.calls[0].Action != "a1" || w.calls[1].Action != "a2" {
			t.Fatalf("unexpected fallback calls: %+v", w.calls)
		}
		if succ, fail := tr.Recorded(); !succ || fail {
			t.Fatalf("tracker = (%v,%v), want (true,false)", succ, fail)
		}
	})

	t.Run("explicit ID entry uses idempotent path instead of batch", func(t *testing.T) {
		rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
		w := &fakeAuditBatchWriter{}
		entries := []Entry{
			{ID: "aud_fixed_1", Action: "a1", ResourceType: "r", ResourceID: "1"},
			{Action: "a2", ResourceType: "r", ResourceID: "2"},
		}
		if err := rec.RecordBatch(ctx, w, entries); err != nil {
			t.Fatalf("RecordBatch: %v", err)
		}
		if len(w.batchCalls) != 0 || len(w.idempotentCalls) != 1 || len(w.singleCalls) != 1 {
			t.Fatalf("got batch=%d idem=%d single=%d, want 0/1/1", len(w.batchCalls), len(w.idempotentCalls), len(w.singleCalls))
		}
		if w.idempotentCalls[0].ID != "aud_fixed_1" {
			t.Fatalf("idempotent ID = %q, want aud_fixed_1", w.idempotentCalls[0].ID)
		}
	})

	t.Run("unmarshalable params fails before any DB call", func(t *testing.T) {
		rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
		w := &fakeAuditBatchWriter{}
		tctx, tr := WithTracker(ctx)
		entries := []Entry{
			{Action: "a1", ResourceType: "r", ResourceID: "1"},
			{Action: "a2", ResourceType: "r", ResourceID: "2", Params: map[string]any{"bad": make(chan int)}},
		}
		err := rec.RecordBatch(tctx, w, entries)
		if err == nil {
			t.Fatal("expected marshal error")
		}
		if len(w.batchCalls) != 0 || len(w.singleCalls) != 0 {
			t.Fatalf("expected 0 DB calls on marshal error, got batch=%d single=%d", len(w.batchCalls), len(w.singleCalls))
		}
		if succ, fail := tr.Recorded(); succ || fail {
			t.Fatalf("tracker must stay unmarked on error, got (%v,%v)", succ, fail)
		}
	})

	t.Run("DB batch error propagates and does not mark tracker", func(t *testing.T) {
		rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
		boom := errors.New("db write failed")
		w := &fakeAuditBatchWriter{batchErr: boom}
		tctx, tr := WithTracker(ctx)
		entries := []Entry{
			{Action: "a1", ResourceType: "r", ResourceID: "1"},
			{Action: "a2", ResourceType: "r", ResourceID: "2"},
		}
		err := rec.RecordBatch(tctx, w, entries)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if succ, fail := tr.Recorded(); succ || fail {
			t.Fatalf("tracker must stay unmarked on DB error, got (%v,%v)", succ, fail)
		}
	})
}
