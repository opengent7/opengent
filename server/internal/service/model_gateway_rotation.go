package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 托管轮换推理 Key（plan-model-gateway-plugins.md §6.1.1，PR E.7）的控制面：`POST …:rotate-inference-key` 写入操作（202）并在同一事务中放入
// River 任务；任务（AdvanceModelGatewayOperation）在执行时再确认能力与隔离条件，经 Gateway 内部端点（op tokens.rotate）执行一次轮换，
// 记录结果并写审计。新 Key 只在 Gateway 中出现，控制面只看到分类、警告与数量。

// ModelGatewayOperationQueue 在业务事务中放入推进模型网关操作的任务（*lifecycle.Queue 满足）。
type ModelGatewayOperationQueue interface {
	// EnqueueModelGatewayOperation 将操作的推进任务与业务变更放入同一事务，避免提交后丢失任务。
	EnqueueModelGatewayOperation(ctx context.Context, tx pgx.Tx, tenantID, operationID string) error
}

// WithOperationQueue 设置模型网关操作的任务队列；未设置时轮换接口返回 UNAVAILABLE。组装时调用一次。
func (s *ModelGatewayService) WithOperationQueue(q ModelGatewayOperationQueue) *ModelGatewayService {
	s.opQueue = q
	return s
}

// tokensIssue is the connection's tokens.issue capability, whether using it means the global (dedicated)
// credential, and the connection's inference secret.
func (s *ModelGatewayService) tokensIssue(ctx context.Context, q *sqlc.Queries, tenantID string, p sqlc.ModelGatewayProvider) (domain.ConnectionCapability, bool, []string, error) {
	caps, err := s.connectionCapabilities(ctx, q, tenantID, p)
	if err != nil {
		return domain.ConnectionCapability{}, false, nil, err
	}
	var c domain.ConnectionCapability
	for _, it := range caps.Items {
		if it.Name == domain.GatewayCapabilityTokensIssue {
			c = it
		}
	}
	dedicated := slices.Contains(caps.AvailableTiers, domain.GatewayTierDedicated) && c.Status == domain.GatewayCapabilitySupported &&
		(c.Tier == domain.GatewayTierDedicated || c.Tier == domain.GatewayTierSelf)
	return c, dedicated, connectionHostKeys(p), nil
}

func capabilityUnavailable(reason string) error {
	return errs.New(errs.CodeModelGatewayCapabilityUnavailable, "the connection cannot rotate its inference key").
		WithDetails(map[string]any{"capability": domain.GatewayCapabilityTokensIssue, "reason": reason})
}

// RotateInferenceKey 请求托管轮换连接的推理 Key（租户管理员，`:rotate-inference-key`）：连接必须具备 tokens.issue（否则
// MODEL_GATEWAY_CAPABILITY_UNAVAILABLE，details.reason 为能力不可用的原因或 shared_backend），同一连接同时只有一个进行中的操作
// （OPERATION_IN_PROGRESS）。写入操作、放入任务并写审计，返回 pending 的操作。
func (s *ModelGatewayService) RotateInferenceKey(ctx context.Context, id string) (GatewayOperationView, error) {
	op, err := s.rotateInferenceKey(ctx, id)
	if err != nil {
		return GatewayOperationView{}, err
	}
	return newGatewayOperationView(op), nil
}

func (s *ModelGatewayService) rotateInferenceKey(ctx context.Context, id string) (sqlc.ModelGatewayOperation, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.ModelGatewayOperation{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return sqlc.ModelGatewayOperation{}, fmt.Errorf("model gateway: %w", err)
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	var capability domain.ConnectionCapability
	var dedicated bool
	var keys []string
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		if err != nil {
			return err
		}
		capability, dedicated, keys, err = s.tokensIssue(ctx, q, sc.TenantID, p)
		return err
	}); err != nil {
		return sqlc.ModelGatewayOperation{}, fmt.Errorf("model gateway: %w", err)
	}
	if capability.Status != domain.GatewayCapabilitySupported {
		return sqlc.ModelGatewayOperation{}, capabilityUnavailable(capability.Reason)
	}
	if dedicated {
		shared, err := s.backendShared(ctx, sc.TenantID, keys)
		if err != nil {
			return sqlc.ModelGatewayOperation{}, err
		}
		if shared {
			return sqlc.ModelGatewayOperation{}, capabilityUnavailable(domain.GatewayManagementProbeSharedBackend)
		}
	}
	if s.manager == nil || s.opQueue == nil {
		return sqlc.ModelGatewayOperation{}, errGatewayTestUnavailable
	}
	var op sqlc.ModelGatewayOperation
	var inProgress bool
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		// the connection again, locked: deleted meanwhile is 404, and concurrent requests serialize on it; disabled
		// meanwhile (a deletion with delete_managed_keys disables it before deleting its keys, item 331) is refused
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, id, true)
		if err != nil {
			return err
		}
		if p.Status != domain.GatewayStatusActive {
			return capabilityUnavailable(domain.GatewayCapabilityReasonConnectionDisabled)
		}
		if active, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: sc.TenantID, ProviderID: id}); err == nil {
			// the operation's job again: a no-op while it is queued or retrying (unique by args), and it revives an
			// operation whose job was discarded after its last attempt (it would otherwise block the connection for good)
			inProgress = true
			return s.opQueue.EnqueueModelGatewayOperation(ctx, tx, sc.TenantID, active.ID)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		op, err = q.CreateModelGatewayOperation(ctx, sqlc.CreateModelGatewayOperationParams{
			ID: ids.New(ids.Operation), TenantID: sc.TenantID, ProviderID: id, Type: domain.GatewayOperationRotateInferenceKey,
			RequestedBy: pgtype.Text{String: pr.UserID, Valid: pr.UserID != ""},
		})
		if err != nil {
			return err
		}
		if err := s.opQueue.EnqueueModelGatewayOperation(ctx, tx, sc.TenantID, op.ID); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "rotateModelGatewayProviderInferenceKey", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{"operation_id": op.ID, "tier": capability.Tier},
		})
	})
	if err != nil {
		return sqlc.ModelGatewayOperation{}, fmt.Errorf("model gateway: %w", err)
	}
	if inProgress {
		return sqlc.ModelGatewayOperation{}, errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
	}
	return op, nil
}

// GetOperation 返回模型网关的一个操作（租户管理员）；不在本租户为 404。
func (s *ModelGatewayService) GetOperation(ctx context.Context, id string) (GatewayOperationView, error) {
	var op sqlc.ModelGatewayOperation
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		op, err = q.GetModelGatewayOperation(ctx, sqlc.GetModelGatewayOperationParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model gateway operation")
		}
		return err
	})
	if err != nil {
		return GatewayOperationView{}, err
	}
	return newGatewayOperationView(op), nil
}

// ListProviderOperations 列出连接的操作（租户管理员），最近的在前，游标分页。
func (s *ModelGatewayService) ListProviderOperations(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[GatewayOperationView], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[GatewayOperationView]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelGatewayProviderOperations(ctx, sqlc.ListModelGatewayProviderOperationsParams{
			TenantID: tenantID, ProviderID: providerID, CursorAt: at, CursorID: after.String, RowLimit: int32(size + 1), //nolint:gosec // bounded by pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ModelGatewayOperation) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		out.Items = make([]GatewayOperationView, 0, len(rows))
		for _, r := range rows {
			out.Items = append(out.Items, newGatewayOperationView(r))
		}
		return nil
	})
	return out, err
}

// AdvanceModelGatewayOperation 推进一个操作（River 任务，lifecycle.ModelGatewayOperator）：pending 的操作标为执行中，再次确认能力与
// 隔离条件，经 Gateway 执行一次轮换并记录结果；停在执行中的操作（之前的执行中断）按托管对象判断——有本操作登记为 active 的 Key 即成功，
// 否则以 interrupted 失败（遗留对象下次轮换清理），不会再次轮换。返回错误时任务重试（只用于数据库等意外错误）。
func (s *ModelGatewayService) AdvanceModelGatewayOperation(ctx context.Context, tenantID, operationID string) error {
	scope := store.Scope{TenantID: tenantID}
	var op sqlc.ModelGatewayOperation
	var p sqlc.ModelGatewayProvider
	var interrupted, activeKey bool
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		op, err = q.GetModelGatewayOperation(ctx, sqlc.GetModelGatewayOperationParams{TenantID: tenantID, ID: operationID})
		if err != nil {
			return err
		}
		if op.Status == domain.GatewayOperationSucceeded || op.Status == domain.GatewayOperationFailed {
			return nil
		}
		if p, err = loadGatewayProvider(ctx, q, tenantID, op.ProviderID, false); err != nil {
			return err
		}
		if op.Status == domain.GatewayOperationRunning {
			interrupted = true
			refs, err := q.ListModelGatewayManagedRefs(ctx, sqlc.ListModelGatewayManagedRefsParams{TenantID: tenantID, ProviderID: op.ProviderID})
			if err != nil {
				return err
			}
			activeKey = slices.ContainsFunc(refs, func(r sqlc.ModelGatewayManagedRef) bool {
				return r.OperationID == operationID && r.Origin == domain.ManagedRefIssued && r.Status == domain.ManagedRefActive
			})
			return nil
		}
		op, err = q.StartModelGatewayOperation(ctx, sqlc.StartModelGatewayOperationParams{TenantID: tenantID, ID: operationID, StartedAt: ts(s.now().UTC())})
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows), isNotFound(err):
		return nil // deleted with its connection, or started elsewhere
	case err != nil:
		return fmt.Errorf("advance model gateway operation %s: %w", operationID, err)
	case op.Status == domain.GatewayOperationSucceeded || op.Status == domain.GatewayOperationFailed:
		return nil
	case interrupted && activeKey:
		return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{}, "")
	case interrupted:
		return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{Code: domain.RotationInterrupted}, domain.RotationInterrupted)
	}
	// the capability and the isolation conditions again, now
	var capability domain.ConnectionCapability
	var dedicated bool
	var keys []string
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		capability, dedicated, keys, err = s.tokensIssue(ctx, q, tenantID, p)
		return err
	}); err != nil {
		return fmt.Errorf("advance model gateway operation %s: %w", operationID, err)
	}
	if capability.Status != domain.GatewayCapabilitySupported {
		return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{Code: domain.RotationCapabilityUnavailable}, domain.RotationCapabilityUnavailable)
	}
	if dedicated {
		shared, err := s.backendShared(ctx, tenantID, keys)
		if err != nil {
			return err
		}
		if shared {
			return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{Code: domain.GatewayIsolationRequired}, domain.GatewayIsolationRequired)
		}
	}
	if s.manager == nil {
		return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{Code: domain.GatewayManagementProbeUnavailable}, domain.GatewayManagementProbeUnavailable)
	}
	res, err := s.manager.ManageModelConnection(ctx, gateway.ManagementRequest{
		ConnectionTestRequest: gateway.ConnectionTestRequest{TenantID: tenantID, ProviderID: op.ProviderID},
		Op:                    domain.GatewayManageTokensRotate, OperationID: operationID, Dedicated: dedicated,
		// the connection's choice to keep the admin's original key (item 182), as of now
		KeepOriginalKey: !p.RotationDeleteOriginalKey,
	})
	if err != nil {
		// the Gateway may have completed (or partly completed) the rotation: decide by the managed refs
		s.log().WarnContext(ctx, "model gateway key rotation call failed", "tenant_id", tenantID, "provider_id", op.ProviderID,
			"operation_id", operationID, "error", err)
		var active bool
		if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			refs, err := q.ListModelGatewayManagedRefs(ctx, sqlc.ListModelGatewayManagedRefsParams{TenantID: tenantID, ProviderID: op.ProviderID})
			active = slices.ContainsFunc(refs, func(r sqlc.ModelGatewayManagedRef) bool {
				return r.OperationID == operationID && r.Origin == domain.ManagedRefIssued && r.Status == domain.ManagedRefActive
			})
			return err
		}); err != nil {
			return fmt.Errorf("advance model gateway operation %s: %w", operationID, err)
		}
		if active {
			return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{}, "")
		}
		return s.finishOperation(ctx, op, p, gateway.KeyRotationOutcome{Code: domain.GatewayManagementProbeUnavailable}, domain.GatewayManagementProbeUnavailable)
	}
	outcome := gateway.KeyRotationOutcome{}
	if res.Rotation != nil {
		outcome = *res.Rotation
	}
	code := ""
	if !res.OK {
		code = domain.ManagementProbeFailure(outcome.Code)
		if outcome.Code == "" {
			code = domain.ManagementProbeFailure(res.ErrorClass)
		}
	}
	return s.finishOperation(ctx, op, p, outcome, code)
}

// finishOperation records an operation's end (failed with code, or succeeded) and its audit entries: the
// completion (system actor; class, warnings and counts only) and, on success, the inference secret's rotation.
func (s *ModelGatewayService) finishOperation(ctx context.Context, op sqlc.ModelGatewayOperation, p sqlc.ModelGatewayProvider, outcome gateway.KeyRotationOutcome, code string) error {
	status := domain.GatewayOperationSucceeded
	if code != "" {
		status = domain.GatewayOperationFailed
	}
	warnings := outcome.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
		if _, err := q.FinishModelGatewayOperation(ctx, sqlc.FinishModelGatewayOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, Warnings: warnings, FinishedAt: ts(s.now().UTC()),
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // finished meanwhile
			}
			return err
		}
		params := map[string]any{"operation_id": op.ID, "status": status, "cleaned": outcome.Cleaned}
		if code != "" {
			params["error_code"] = code
		}
		if len(warnings) > 0 {
			params["warnings"] = warnings
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: op.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "completeModelGatewayKeyRotation",
			ResourceType: "model_gateway_provider", ResourceID: op.ProviderID, Params: params,
		}); err != nil {
			return err
		}
		if status != domain.GatewayOperationSucceeded || !p.InferenceSecretID.Valid {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: op.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "updateSecret", ResourceType: "secret",
			ResourceID: p.InferenceSecretID.String,
			Params:     map[string]any{"purpose": domain.SecretPurposeBackendInference, "value_rotated": true, "operation_id": op.ID},
		})
	})
	if err != nil {
		return fmt.Errorf("finish model gateway operation %s: %w", op.ID, err)
	}
	return nil
}

// isNotFound reports a NOT_FOUND domain error (the connection deleted meanwhile).
func isNotFound(err error) bool {
	var e *errs.Error
	return errors.As(err, &e) && e.Code == errs.CodeNotFound
}
