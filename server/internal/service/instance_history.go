package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type SessionRevoker interface {
	RevokeRuntimeSessions(ctx context.Context, inst sqlc.AgentInstance) (int, error)
}

var InstanceEventTypes = []string{"instance.updated", "operation.updated", "instance.warning"}

type InstanceEventView struct {
	Seq       int64
	Type      string
	Data      map[string]any
	CreatedAt time.Time
}

type (
	InstanceEventPage = Page[InstanceEventView]
	OperationPage     = Page[OperationView]
)

func (s *InstanceService) visibleInstanceRead(ctx context.Context, readScope store.Scope, p authz.Principal, instanceID string) (sqlc.AgentInstance, error) {
	var inst sqlc.AgentInstance
	err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		found, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: readScope.TenantID, ID: instanceID})
		if qerr != nil {
			return notFoundOr(qerr, "instance")
		}
		inst = found
		return nil
	})
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	if _, err := s.checkInstanceAccessRead(ctx, readScope, inst, p); err != nil {
		return sqlc.AgentInstance{}, err
	}
	return inst, nil
}

func (s *InstanceService) ListEvents(ctx context.Context, instanceID string, types []string, pageSize int, pageToken string) (*InstanceEventPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range types {
		if !slices.Contains(InstanceEventTypes, t) {
			return nil, errs.New(errs.CodeInvalidArgument, "unknown event type").WithDetails(map[string]any{"field": "type", "value": t})
		}
	}
	var before pgtype.Int8
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	if cur != nil {
		seq, perr := strconv.ParseInt(cur.ID, 10, 64)
		if perr != nil {
			return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", perr)
		}
		before = pgtype.Int8{Int64: seq, Valid: true}
	}
	if types == nil {
		types = []string{}
	}
	size := pagination.PageSize(pageSize)
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	if _, err := s.visibleInstanceRead(ctx, readScope, p, instanceID); err != nil {
		return nil, fmt.Errorf("list events of %s: %w", instanceID, err)
	}
	var (
		rows         []sqlc.InstanceEvent
		rolloutState sqlc.GetEnvironmentIDRolloutStateRow
	)
	eventsScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	err = withScopeReadBatch(ctx, s.store, eventsScope,
		func(q *sqlc.Queries) error {
			got, qerr := q.ListInstanceEventsPage(ctx, sqlc.ListInstanceEventsPageParams{
				TenantID: sc.TenantID, InstanceID: instanceID, BeforeSeq: before, Types: types,
				PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
			})
			if qerr != nil {
				return qerr
			}
			rows = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, qerr := q.GetEnvironmentIDRolloutState(ctx)
			if qerr != nil {
				return qerr
			}
			rolloutState = got
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list events of %s: %w", instanceID, err)
	}
	page := &InstanceEventPage{Items: []InstanceEventView{}}
	if len(rows) > size {
		rows = rows[:size]
		page.NextPageToken = pagination.Encode(pagination.Cursor{ID: strconv.FormatInt(rows[size-1].Seq, 10)})
	}
	for _, r := range rows {
		data := map[string]any{}
		if err := json.Unmarshal(r.Data, &data); err != nil {
			return nil, fmt.Errorf("list events of %s: %w", instanceID, fmt.Errorf("decode event %d: %w", r.Seq, err))
		}
		if r.Type == "instance.updated" && (rolloutState.EnvironmentIDRollout != domain.EnvironmentIDRolloutComplete || r.Seq <= rolloutState.EnvironmentIDResyncSeq) {
			_, hasStatus := data["environment_id_status"]
			_, hasPending := data["environment_id_pending"]
			if hasStatus || hasPending {
				data["environment_id_status"] = domain.EnvironmentIDConfirming
				data["environment_id_pending"] = true
			}
		}
		page.Items = append(page.Items, InstanceEventView{Seq: r.Seq, Type: r.Type, Data: data, CreatedAt: r.CreatedAt.Time.UTC()})
	}
	return page, nil
}

type OperationFilter struct {
	Status    string
	ProjectID string
	ActorType string
}

func (f OperationFilter) Validate() error {
	switch f.Status {
	case "", lifecycle.OpStatusPending, lifecycle.OpStatusRunning, lifecycle.OpStatusSucceeded, lifecycle.OpStatusFailed:
	default:
		return invalidArgument("status", errors.New("status must be pending, running, succeeded or failed"))
	}
	switch f.ActorType {
	case "", audit.ActorUser, audit.ActorSystem:
	default:
		return invalidArgument("actor_type", errors.New("actor_type must be user or system"))
	}
	return nil
}

func (s *InstanceService) ListTenantOperations(ctx context.Context, f OperationFilter, pageSize int, pageToken string) (*OperationPage, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	page := &OperationPage{Items: []OperationView{}}
	sc.ReadOnly = true
	var rows []sqlc.ListTenantOperationsPageRow
	canAll := authz.CanTenant(p, authz.InstanceListAll) == nil
	if canAll && f.ProjectID == "" {
		params := sqlc.ListTenantOperationsPageParams{
			TenantID: sc.TenantID, Status: optText(f.Status), ProjectID: optText(f.ProjectID),
			ActorType: optText(f.ActorType), BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		}
		err = withScopeReadBatch(ctx, s.store, sc, func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.ListTenantOperationsPage(ctx, params)
			return qerr
		})
	} else {
		err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
			var (
				projects []string
				qerr     error
			)
			if !canAll {
				if projects, qerr = managedProjects(ctx, q, sc.TenantID, p); qerr != nil {
					return qerr
				}
				if len(projects) == 0 {
					return authz.CanTenant(p, authz.InstanceListAll)
				}
			}
			if f.ProjectID != "" {
				if qerr = projectVisible(ctx, q, sc.TenantID, f.ProjectID, p); qerr != nil {
					return qerr
				}
				if projects != nil && !slices.Contains(projects, f.ProjectID) {
					return errs.New(errs.CodePermissionDenied, "project admin role required")
				}
			}
			rows, qerr = q.ListTenantOperationsPage(ctx, sqlc.ListTenantOperationsPageParams{
				TenantID: sc.TenantID, Status: optText(f.Status), ProjectID: optText(f.ProjectID), ProjectIds: projects,
				ActorType: optText(f.ActorType), BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
			})
			return qerr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("list operations in %s: %w", sc.TenantID, err)
	}
	rows, page.NextPageToken = paginate(rows, size, func(r sqlc.ListTenantOperationsPageRow) (time.Time, string) { return r.CreatedAt.Time, r.ID })
	page.Items = newTenantOperationViews(rows)
	return page, nil
}

func (s *InstanceService) ListOperations(ctx context.Context, instanceID string, pageSize int, pageToken string) (*OperationPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	if _, err := s.visibleInstanceRead(ctx, readScope, p, instanceID); err != nil {
		return nil, fmt.Errorf("list operations of %s: %w", instanceID, err)
	}
	var rows []sqlc.Operation
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		got, qerr := q.ListInstanceOperationsPage(ctx, sqlc.ListInstanceOperationsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		if qerr != nil {
			return qerr
		}
		rows = got
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list operations of %s: %w", instanceID, err)
	}
	page := &OperationPage{Items: []OperationView{}}
	rows, page.NextPageToken = paginate(rows, size, func(r sqlc.Operation) (time.Time, string) { return r.CreatedAt.Time, r.ID })
	page.Items = newOperationViews(rows)
	return page, nil
}

type SessionRevocation struct {
	Status       string
	RevokedCount int
}

const (
	SessionRevocationRevoked = "revoked"
	SessionRevocationPending = "pending"
)

func (s *InstanceService) RevokeSessions(ctx context.Context, instanceID string) (SessionRevocation, error) {
	out := SessionRevocation{Status: SessionRevocationPending}
	if err := requireHumanSession(ctx); err != nil {
		return out, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return out, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		if err := q.MarkInstanceSessionRevokePending(ctx, sqlc.MarkInstanceSessionRevokePendingParams{
			TenantID: inst.TenantID, ID: inst.ID,
		}); err != nil {
			return err
		}
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		return err
	})
	if err != nil {
		return out, fmt.Errorf("revoke sessions of %s: %w", instanceID, err)
	}

	var callErr error
	if inst.State == string(domain.StateRunning) && s.conn.Sessions != nil {
		n, err := s.conn.Sessions.RevokeRuntimeSessions(ctx, inst)
		if err == nil {
			out = SessionRevocation{Status: SessionRevocationRevoked, RevokedCount: n}
		} else {
			callErr = err
		}
	}
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if out.Status == SessionRevocationRevoked {
			if _, err := q.ClearInstanceSessionRevokePending(ctx, sqlc.ClearInstanceSessionRevokePendingParams{
				TenantID: inst.TenantID, ID: inst.ID, SessionRevokeVersion: inst.SessionRevokeVersion,
			}); err != nil {
				return err
			}
		}
		params := map[string]any{"status": out.Status, "state": inst.State}
		e := audit.Entry{Action: "revokeInstanceSessions", ResourceType: "instance", ResourceID: inst.ID, Params: params}
		if out.Status == SessionRevocationRevoked {
			params["revoked_count"] = out.RevokedCount
		}
		if callErr != nil {
			e.Result = audit.ResultFailure
		}
		return s.audit.Record(ctx, q, e)
	})
	if err != nil {
		return out, fmt.Errorf("revoke sessions of %s: %w", instanceID, err)
	}
	if callErr != nil {
		return out, errs.Wrap(errs.CodeInstanceUnavailable,
			"the instance runtime could not be reached; its sessions will be revoked before the next start", callErr).
			WithDetails(map[string]any{"instance_id": inst.ID})
	}
	return out, nil
}
