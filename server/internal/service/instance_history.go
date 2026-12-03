package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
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

// SessionRevoker 吊销运行中实例内的全部 T3 会话（*lifecycle.Controller 满足）。
type SessionRevoker interface {
	// RevokeRuntimeSessions 返回本次在实例内立即吊销的会话数量。
	RevokeRuntimeSessions(ctx context.Context, inst sqlc.AgentInstance) (int, error)
}

// InstanceEventTypes 是实例事件的类型（与 instance_events.type 的 CHECK 一致）。
var InstanceEventTypes = []string{"instance.updated", "operation.updated", "instance.warning"}

// InstanceEventView 是一条实例事件；Data 是事件流中同类事件的 data。
type InstanceEventView struct {
	Seq       int64
	Type      string
	Data      map[string]any
	CreatedAt time.Time
}

// InstanceEventPage 是一页实例事件。
type InstanceEventPage struct {
	Items         []InstanceEventView
	NextPageToken string
}

// OperationPage 是一页操作记录。
type OperationPage struct {
	Items         []OperationView
	NextPageToken string
}

// visibleInstance 读取调用者能看到的实例（含已清除的实例，用于查看历史）；看不到时 NOT_FOUND。
func visibleInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string) (sqlc.AgentInstance, error) {
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, errs.NotFound("instance")
	}
	if err != nil {
		return inst, err
	}
	if _, err := instanceAccess(ctx, q, inst, p); err != nil {
		return inst, err
	}
	return inst, nil
}

// ListEvents 返回实例保留期内的事件（`GET /instances/{id}/events`），最新的在前；types 为空表示全部类型。
// 可见范围与实例详情相同：所有者、项目管理员与租户管理员，其他人 NOT_FOUND。
func (s *InstanceService) ListEvents(ctx context.Context, instanceID string, types []string, pageSize int, pageToken string) (*InstanceEventPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range types {
		if !containsString(InstanceEventTypes, t) {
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
	page := &InstanceEventPage{Items: []InstanceEventView{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		if _, err := visibleInstance(ctx, q, sc.TenantID, instanceID); err != nil {
			return err
		}
		rows, err := q.ListInstanceEventsPage(ctx, sqlc.ListInstanceEventsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeSeq: before, Types: types,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		// 在读取事件分页之后再读取发布闸门与切换水位：READ COMMITTED 下即使期间发生 complete → pending → complete，
		// 读后取得的水位必然覆盖分页前已提交的切换，确保闸门切换前的历史 applied 事件一律收口为 confirming。
		rolloutState, err := q.GetEnvironmentIDRolloutState(ctx)
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			page.NextPageToken = pagination.Encode(pagination.Cursor{ID: strconv.FormatInt(rows[size-1].Seq, 10)})
		}
		for _, r := range rows {
			data := map[string]any{}
			if err := json.Unmarshal(r.Data, &data); err != nil {
				return fmt.Errorf("decode event %d: %w", r.Seq, err)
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
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list events of %s: %w", instanceID, err)
	}
	return page, nil
}

// OperationFilter 是租户操作列表（`GET /operations`）的筛选条件。
type OperationFilter struct {
	Status    string
	ProjectID string
	ActorType string
}

// Validate 校验枚举筛选值（生成的服务端不校验查询参数的枚举）。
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

// ListTenantOperations 返回当前租户内的操作记录（`GET /operations`），按创建时间倒序：租户管理员看全部项目，
// 项目管理员只看所管理的项目，其他角色 PERMISSION_DENIED。
func (s *InstanceService) ListTenantOperations(ctx context.Context, f OperationFilter, pageSize int, pageToken string) (*OperationPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	page := &OperationPage{Items: []OperationView{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var projects []string // nil 表示租户管理员，不限项目
		if authz.CanTenant(p, authz.InstanceListAll) != nil {
			if projects, err = managedProjects(ctx, q, sc.TenantID, p); err != nil {
				return err
			}
			if len(projects) == 0 {
				return authz.CanTenant(p, authz.InstanceListAll)
			}
		}
		if f.ProjectID != "" {
			if err := projectVisible(ctx, q, sc.TenantID, f.ProjectID, p); err != nil {
				return err
			}
			if projects != nil && !slices.Contains(projects, f.ProjectID) {
				return errs.New(errs.CodePermissionDenied, "project admin role required")
			}
		}
		rows, err := q.ListTenantOperationsPage(ctx, sqlc.ListTenantOperationsPageParams{
			TenantID:        sc.TenantID,
			Status:          optText(f.Status),
			ProjectID:       optText(f.ProjectID),
			ProjectIds:      projects,
			ActorType:       optText(f.ActorType),
			BeforeCreatedAt: beforeAt,
			BeforeID:        beforeID,
			PageLimit:       int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			last := rows[size-1]
			rows = rows[:size]
			page.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID})
		}
		page.Items = newTenantOperationViews(rows)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list operations in %s: %w", sc.TenantID, err)
	}
	return page, nil
}

// ListOperations 返回实例的操作记录（`GET /instances/{id}/operations`），最新的在前；可见范围同 ListEvents。
func (s *InstanceService) ListOperations(ctx context.Context, instanceID string, pageSize int, pageToken string) (*OperationPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	page := &OperationPage{Items: []OperationView{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		if _, err := visibleInstance(ctx, q, sc.TenantID, instanceID); err != nil {
			return err
		}
		rows, err := q.ListInstanceOperationsPage(ctx, sqlc.ListInstanceOperationsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeCreatedAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			last := rows[size-1]
			rows = rows[:size]
			page.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID})
		}
		page.Items = newOperationViews(rows)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list operations of %s: %w", instanceID, err)
	}
	return page, nil
}

// SessionRevocation 是 `:revoke-sessions` 的结果。
type SessionRevocation struct {
	// Status 为 revoked（已在运行中的实例内吊销）或 pending（下一次启动、配置 T3 之前吊销）。
	Status       string
	RevokedCount int
}

const (
	// SessionRevocationRevoked 表示已在运行中的实例内完成会话吊销。
	SessionRevocationRevoked = "revoked"
	// SessionRevocationPending 表示会话将在实例下次启动前吊销。
	SessionRevocationPending = "pending"
)

// RevokeSessions 吊销实例内的全部 T3 会话（需求文档 §7.3）：先记下待吊销标记（与成员移出项目等相同，控制器在下一次停止或
// 启动前吊销），实例在运行中时再经 Runtime Agent 立即吊销并清除标记（只清除本次及之前的标记）。所有者、项目管理员与租户
// 管理员可以调用，其他人 NOT_FOUND。运行中但 Runtime Agent 不可达时返回 INSTANCE_UNAVAILABLE，标记保留。写审计
// revokeInstanceSessions（参数只有结果与数量）。
func (s *InstanceService) RevokeSessions(ctx context.Context, instanceID string) (SessionRevocation, error) {
	out := SessionRevocation{Status: SessionRevocationPending}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return out, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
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
			// 远端调用期间又有新的授权变化时版本已经增加，保留较新的标记。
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
