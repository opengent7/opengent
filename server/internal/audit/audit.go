package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const (
	ActorUser           = "user"
	ActorServiceAccount = "service_account"
	ActorSystem         = "system"
)

const (
	ResultSuccess = "success"
	ResultFailure = "failure"
)

type Writer interface {
	InsertAuditLog(ctx context.Context, arg sqlc.InsertAuditLogParams) error
}

type idempotentWriter interface {
	InsertAuditLogIdempotent(ctx context.Context, arg sqlc.InsertAuditLogIdempotentParams) error
}

type batchWriter interface {
	InsertAuditLogsBatch(ctx context.Context, arg sqlc.InsertAuditLogsBatchParams) error
}

type Entry struct {
	ID           string
	TenantID     string
	ActorType    string
	ActorID      string
	ActorRole    string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
}

type Recorder struct {
	clock clock.Clock
}

func NewRecorder(c clock.Clock) *Recorder { return &Recorder{clock: c} }

func (r *Recorder) buildParams(
	e Entry,
	ident auth.Identity, hasAuth bool,
	sc tenant.Scope, hasTenant bool,
	ci clientinfo.Info,
) (sqlc.InsertAuditLogParams, error) {
	if e.ActorType == "" {
		e.ActorType = ActorSystem
		e.ActorID = "system"
		if hasAuth {
			e.ActorType, e.ActorID = ActorUser, ident.UserID
			if ident.IsServiceAccount() {
				e.ActorType = ActorServiceAccount
			}
		}
	}
	if e.Result == "" {
		e.Result = ResultSuccess
	}
	if hasTenant {
		if e.TenantID == "" {
			e.TenantID = sc.TenantID
		}
		if e.ActorRole == "" && (e.ActorType == ActorUser || e.ActorType == ActorServiceAccount) {
			e.ActorRole = sc.ActorRole()
		}
	} else if hasAuth && ident.IsSuperAdmin && e.ActorRole == "" && e.ActorType == ActorUser {
		e.ActorRole = "super_admin"
	}
	if hasAuth && ident.TokenID != "" && e.ActorType != ActorSystem && e.ActorID == ident.UserID {
		merged := make(map[string]any, len(e.Params)+1)
		for k, v := range e.Params {
			merged[k] = v
		}
		merged["api_token_id"] = ident.TokenID
		e.Params = merged
	}
	params := []byte("{}")
	if len(e.Params) > 0 {
		var err error
		if params, err = json.Marshal(e.Params); err != nil {
			return sqlc.InsertAuditLogParams{}, fmt.Errorf("encode audit params: %w", err)
		}
	}
	id := e.ID
	if id == "" {
		id = ids.New(ids.AuditLog)
	}
	return sqlc.InsertAuditLogParams{
		ID:           id,
		TenantID:     pgtype.Text{String: e.TenantID, Valid: e.TenantID != ""},
		ActorType:    e.ActorType,
		ActorID:      e.ActorID,
		ActorRole:    e.ActorRole,
		Ip:           ci.IP,
		UserAgent:    ci.UserAgent,
		Action:       e.Action,
		ResourceType: e.ResourceType,
		ResourceID:   e.ResourceID,
		ParamsDigest: params,
		Result:       e.Result,
		CreatedAt:    pgtype.Timestamptz{Time: r.clock.Now(), Valid: true},
	}, nil
}

func (r *Recorder) Record(ctx context.Context, w Writer, e Entry) error {
	ident, hasAuth := auth.FromContext(ctx)
	sc, hasTenant := tenant.FromContext(ctx)
	ci := clientinfo.From(ctx)
	p, err := r.buildParams(e, ident, hasAuth, sc, hasTenant, ci)
	if err != nil {
		return err
	}
	if iw, ok := w.(idempotentWriter); e.ID != "" && ok {
		err = iw.InsertAuditLogIdempotent(ctx, sqlc.InsertAuditLogIdempotentParams(p))
	} else {
		err = w.InsertAuditLog(ctx, p)
	}
	if err != nil {
		return fmt.Errorf("insert audit log %s: %w", e.Action, err)
	}
	if t, ok := ctx.Value(trackerKey{}).(*Tracker); ok {
		t.mark(p.Result)
	}
	return nil
}

func (r *Recorder) RecordBatch(ctx context.Context, w Writer, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	if len(entries) == 1 {
		return r.Record(ctx, w, entries[0])
	}
	ident, hasAuth := auth.FromContext(ctx)
	sc, hasTenant := tenant.FromContext(ctx)
	ci := clientinfo.From(ctx)
	built := make([]sqlc.InsertAuditLogParams, len(entries))
	anyExplicitID := false
	for i, e := range entries {
		if e.ID != "" {
			anyExplicitID = true
		}
		p, err := r.buildParams(e, ident, hasAuth, sc, hasTenant, ci)
		if err != nil {
			return err
		}
		built[i] = p
	}
	if bw, ok := w.(batchWriter); ok && !anyExplicitID {
		n := len(built)
		arg := sqlc.InsertAuditLogsBatchParams{
			Ids:           make([]string, n),
			TenantIds:     make([]string, n),
			ActorTypes:    make([]string, n),
			ActorIds:      make([]string, n),
			ActorRoles:    make([]string, n),
			Ips:           make([]string, n),
			UserAgents:    make([]string, n),
			Actions:       make([]string, n),
			ResourceTypes: make([]string, n),
			ResourceIds:   make([]string, n),
			ParamsDigests: make([]string, n),
			Results:       make([]string, n),
			CreatedAts:    make([]pgtype.Timestamptz, n),
		}
		for i, p := range built {
			arg.Ids[i] = p.ID
			if p.TenantID.Valid {
				arg.TenantIds[i] = p.TenantID.String
			}
			arg.ActorTypes[i] = p.ActorType
			arg.ActorIds[i] = p.ActorID
			arg.ActorRoles[i] = p.ActorRole
			arg.Ips[i] = p.Ip
			arg.UserAgents[i] = p.UserAgent
			arg.Actions[i] = p.Action
			arg.ResourceTypes[i] = p.ResourceType
			arg.ResourceIds[i] = p.ResourceID
			arg.ParamsDigests[i] = string(p.ParamsDigest)
			arg.Results[i] = p.Result
			arg.CreatedAts[i] = p.CreatedAt
		}
		if err := bw.InsertAuditLogsBatch(ctx, arg); err != nil {
			return fmt.Errorf("insert audit logs batch: %w", err)
		}
	} else {
		iw, hasIdem := w.(idempotentWriter)
		for i, p := range built {
			var err error
			if entries[i].ID != "" && hasIdem {
				err = iw.InsertAuditLogIdempotent(ctx, sqlc.InsertAuditLogIdempotentParams(p))
			} else {
				err = w.InsertAuditLog(ctx, p)
			}
			if err != nil {
				return fmt.Errorf("insert audit log %s: %w", entries[i].Action, err)
			}
		}
	}
	if t, ok := ctx.Value(trackerKey{}).(*Tracker); ok {
		for _, p := range built {
			t.mark(p.Result)
		}
	}
	return nil
}

type Tracker struct {
	mu      sync.Mutex
	success bool
	failure bool
}

type trackerKey struct{}

func WithTracker(ctx context.Context) (context.Context, *Tracker) {
	t := &Tracker{}
	return context.WithValue(ctx, trackerKey{}, t), t
}

func (t *Tracker) mark(result string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if result == ResultFailure {
		t.failure = true
	} else {
		t.success = true
	}
}

func (t *Tracker) Recorded() (success, failure bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.success, t.failure
}
