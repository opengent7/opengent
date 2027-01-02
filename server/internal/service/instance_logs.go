package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type RuntimeLogReader interface {
	RuntimeLogs(ctx context.Context, inst sqlc.AgentInstance, tail int) (runtimeagent.LogTail, error)
}

const (
	DefaultInstanceLogTail = 200
	MaxInstanceLogTail     = 1000
)

type InstanceLogs struct {
	Lines       []string
	Truncated   bool
	CollectedAt time.Time
	Redactions  *int
}

func (s *InstanceService) Logs(ctx context.Context, instanceID string, requested *int) (*InstanceLogs, error) {
	tail := DefaultInstanceLogTail
	if requested != nil {
		tail = *requested
	}
	if tail < 1 || tail > MaxInstanceLogTail {
		return nil, errs.New(errs.CodeInvalidArgument, "tail must be between 1 and 1000").WithDetails(map[string]any{"field": "tail"})
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	stage1Scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	var (
		inst     sqlc.AgentInstance
		settings domain.InstanceLogSettings
	)
	err = withScopeReadBatch(ctx, s.store, stage1Scope,
		func(q *sqlc.Queries) error {
			got, qerr := instanceLogSettings(ctx, q)
			if qerr != nil {
				return qerr
			}
			settings = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, qerr := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
			if qerr != nil {
				return notFoundOr(qerr, "instance")
			}
			inst = got
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, err)
	}
	admin, err := s.checkInstanceAccessRead(ctx, readScope, inst, p)
	if err != nil {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, err)
	}
	if !admin {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, errs.New(errs.CodePermissionDenied, "only project and tenant administrators can read instance logs"))
	}
	if inst.State != string(domain.StateRunning) {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, errs.New(errs.CodeInvalidState, "the instance is not running").
			WithDetails(map[string]any{"reason": "not_running", "state": inst.State, "instance_id": inst.ID}))
	}
	if s.conn.Logs == nil {
		return nil, errs.New(errs.CodeInstanceUnavailable, "instance access is not configured")
	}
	res, err := s.conn.Logs.RuntimeLogs(ctx, inst, tail)
	if se := (*runtimeagent.StatusError)(nil); errors.As(err, &se) && se.Code == http.StatusNotFound {
		return nil, errs.New(errs.CodeInvalidState, "the instance runtime does not provide logs; upgrade the instance runtime").
			WithDetails(map[string]any{"reason": "runtime_unsupported", "instance_id": inst.ID})
	}
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance runtime could not be reached", err).
			WithDetails(map[string]any{"instance_id": inst.ID})
	}
	out := &InstanceLogs{Lines: res.Lines, Truncated: res.Truncated, CollectedAt: s.clock.Now().UTC()}
	if out.Lines == nil {
		out.Lines = []string{}
	}
	params := map[string]any{"tail": tail, "lines": len(out.Lines)}
	if settings.RedactSecrets {
		total := domain.RedactLines(out.Lines)
		out.Redactions = &total
		params["redactions"] = total
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getInstanceLogs", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	}); err != nil {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, err)
	}
	return out, nil
}
