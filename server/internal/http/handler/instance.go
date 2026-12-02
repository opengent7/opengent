package handler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// InstanceService 是实例接口依赖的用例。
type InstanceService interface {
	Upgrade(ctx context.Context, instanceID string, in service.UpgradeInput, idempotencyKey string) (*service.UpgradeResult, error)
	LifecycleTimes(ctx context.Context, insts []service.InstanceView) (map[string]service.InstanceTimes, error)
	// EnvironmentGate 读取环境 ID 发布闸门（plan-client-instance-environment §6.2）。
	EnvironmentGate(ctx context.Context) (service.EnvironmentGate, error)
	List(ctx context.Context, f service.InstanceFilter, pageSize int, pageToken string) (*service.InstancePage, error)
	Stats(ctx context.Context) (*service.InstanceStats, error)
	Get(ctx context.Context, instanceID string) (service.InstanceView, error)
	GetOperation(ctx context.Context, operationID string) (service.OperationView, error)
	CancelOperation(ctx context.Context, operationID string) (service.OperationView, error)
	Create(ctx context.Context, in service.CreateInstanceInput) (*service.InstanceOp, error)
	Act(ctx context.Context, instanceID string, action domain.InstanceAction, opts service.ActionOptions) (*service.InstanceOp, error)
	Snapshot(ctx context.Context, instanceID, idempotencyKey string) (*service.InstanceOp, error)
	Rebuild(ctx context.Context, instanceID string, in service.RebuildInput) (*service.InstanceOp, error)
	Restore(ctx context.Context, instanceID string, in service.RestoreInput) (*service.InstanceOp, error)
	Archive(ctx context.Context, instanceID, reason, idempotencyKey string) (*service.InstanceOp, error)
	Transfer(ctx context.Context, instanceID, ownerID string) (service.InstanceView, error)
	Connect(ctx context.Context, instanceID string) (*service.ConnectResult, error)
	IssueGatewayTicket(ctx context.Context, instanceID string) (*service.GatewayTicket, error)
	OpenPreview(ctx context.Context, instanceID string, port int) (*service.InstancePreview, error)
	OpenIDE(ctx context.Context, instanceID string) (*service.InstanceIDE, error)
	RevokeSessions(ctx context.Context, instanceID string) (service.SessionRevocation, error)
	ListEvents(ctx context.Context, instanceID string, types []string, pageSize int, pageToken string) (*service.InstanceEventPage, error)
	ListOperations(ctx context.Context, instanceID string, pageSize int, pageToken string) (*service.OperationPage, error)
	ListTenantOperations(ctx context.Context, f service.OperationFilter, pageSize int, pageToken string) (*service.OperationPage, error)
	Logs(ctx context.Context, instanceID string, tail *int) (*service.InstanceLogs, error)
	KeepAwake(ctx context.Context, instanceID string, d time.Duration, idempotencyKey string) (*service.InstanceOp, error)
	SetPinned(ctx context.Context, instanceID string, pinned bool) (service.InstanceView, error)
	// SetAgentVersions 设置成员为实例选择的 Agent 版本（第 249 项）。
	SetAgentVersions(ctx context.Context, instanceID string, in map[string]string) (service.InstanceView, error)
	// AgentVersionChoice 返回实例可选的 Agent 版本（第 249、321 项）。
	AgentVersionChoice(ctx context.Context, instanceID string) (service.AgentVersionChoice, error)
	Rename(ctx context.Context, instanceID, name string) (service.InstanceView, error)
}

// ConnectInstance 签发配对凭据（只有所有者）。
func (a *API) ConnectInstance(ctx context.Context, req gen.ConnectInstanceRequestObject) (gen.ConnectInstanceResponseObject, error) {
	out, err := a.Instances.Connect(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.ConnectInstance200JSONResponse{
		EnvironmentUrl: out.EnvironmentURL, PairingUrl: out.PairingURL, PairingCredential: out.Credential, ExpiresAt: out.ExpiresAt,
	}, nil
}

// CreateMcpConnection 为实例所有者签发 MCP 连接断言（M6 M，D-073）。
func (a *API) CreateMcpConnection(ctx context.Context, req gen.CreateMcpConnectionRequestObject) (gen.CreateMcpConnectionResponseObject, error) {
	if a.MCP == nil {
		return nil, errs.New(errs.CodeUnavailable, "the MCP endpoint is not configured")
	}
	var in service.MCPConnectionInput
	if req.Body != nil {
		in.Access, in.Label = string(deref(req.Body.Access)), deref(req.Body.Label)
	}
	out, err := a.MCP.CreateConnection(ctx, req.Instance, in)
	if err != nil {
		return nil, err
	}
	return gen.CreateMcpConnection200JSONResponse{
		McpUrl: out.MCPURL, ExchangeUrl: out.ExchangeURL, Assertion: out.Assertion, ExpiresAt: out.ExpiresAt,
		Access: out.Access, Label: out.Label,
	}, nil
}

// CreateGatewayTicket 签发 Gateway 一次性票据（只有所有者）。
func (a *API) CreateGatewayTicket(ctx context.Context, req gen.CreateGatewayTicketRequestObject) (gen.CreateGatewayTicketResponseObject, error) {
	out, err := a.Instances.IssueGatewayTicket(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.CreateGatewayTicket201JSONResponse{Ticket: out.Ticket, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

// OpenInstancePreview 为实例所有者生成端口预览地址（M6 P）。
func (a *API) OpenInstancePreview(ctx context.Context, req gen.OpenInstancePreviewRequestObject) (gen.OpenInstancePreviewResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	out, err := a.Instances.OpenPreview(ctx, req.Instance, req.Body.Port)
	if err != nil {
		return nil, err
	}
	return gen.OpenInstancePreview201JSONResponse{Url: out.URL, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

// OpenInstanceIde 为实例所有者启动 code-server 并返回它的端口预览地址（M6 C17）。
func (a *API) OpenInstanceIde(ctx context.Context, req gen.OpenInstanceIdeRequestObject) (gen.OpenInstanceIdeResponseObject, error) {
	out, err := a.Instances.OpenIDE(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.OpenInstanceIde200JSONResponse{Url: out.URL, Port: out.Port, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

// ListInstances 返回实例列表。
func (a *API) ListInstances(ctx context.Context, req gen.ListInstancesRequestObject) (gen.ListInstancesResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	scope := ""
	if req.Params.Scope != nil {
		scope = string(*req.Params.Scope)
	}
	f := service.InstanceFilter{
		Scope: scope, ProjectID: deref(req.Params.ProjectId), OwnerID: deref(req.Params.OwnerId),
		TargetID: deref(req.Params.TargetId), CustomImageID: deref(req.Params.CustomImageId), Query: deref(req.Params.Q),
	}
	if req.Params.State != nil {
		for _, st := range *req.Params.State {
			f.States = append(f.States, string(st))
		}
	}
	page, err := a.Instances.List(ctx, f, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	times, err := a.Instances.LifecycleTimes(ctx, page.Items)
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstances200JSONResponse{Items: make([]gen.Instance, 0, len(page.Items))}
	for _, inst := range page.Items {
		resp.Items = append(resp.Items, withLifecycleTimes(instanceDTO(inst, gate), times))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// GetInstanceStats 返回当前租户实例按状态的计数（Admin Web 概览）。
func (a *API) GetInstanceStats(ctx context.Context, _ gen.GetInstanceStatsRequestObject) (gen.GetInstanceStatsResponseObject, error) {
	st, err := a.Instances.Stats(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceStats200JSONResponse{Total: st.Total, ByState: st.ByState}, nil
}

// CreateInstance 创建实例（202）。
func (a *API) CreateInstance(ctx context.Context, req gen.CreateInstanceRequestObject) (gen.CreateInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	out, err := a.Instances.Create(ctx, service.CreateInstanceInput{
		Name: req.Body.Name, ProjectID: req.Body.ProjectId, InstanceClass: deref(req.Body.InstanceClass),
		TargetID: deref(req.Body.TargetId), IdempotencyKey: deref(req.Params.IdempotencyKey),
		SecretIDs: deref(req.Body.SecretIds), OwnerID: deref(req.Body.OwnerId), CustomImageID: deref(req.Body.CustomImageId),
		UseStandardImage: deref(req.Body.UseStandardImage),
		AgentVersions:    agentVersionsIn(req.Body.AgentVersions),
	})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.CreateInstance202JSONResponse(dto), nil
}

// GetInstance 返回实例详情。
func (a *API) GetInstance(ctx context.Context, req gen.GetInstanceRequestObject) (gen.GetInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	inst, err := a.Instances.Get(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	times, err := a.Instances.LifecycleTimes(ctx, []service.InstanceView{inst})
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(inst, gate)
	return gen.GetInstance200JSONResponse(withLifecycleTimes(dto, times)), nil
}

// DeleteInstance 删除实例（进入宽限期；force 时立即清除）。
func (a *API) DeleteInstance(ctx context.Context, req gen.DeleteInstanceRequestObject) (gen.DeleteInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionDelete, service.ActionOptions{
		Force: deref(req.Params.Force), IdempotencyKey: deref(req.Params.IdempotencyKey),
	})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.DeleteInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// StartInstance 启动实例。
func (a *API) StartInstance(ctx context.Context, req gen.StartInstanceRequestObject) (gen.StartInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionStart, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.StartInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// StopInstance 停止实例。
func (a *API) StopInstance(ctx context.Context, req gen.StopInstanceRequestObject) (gen.StopInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionStop, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.StopInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// UndeleteInstance 撤销删除。
func (a *API) UndeleteInstance(ctx context.Context, req gen.UndeleteInstanceRequestObject) (gen.UndeleteInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionUndelete, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.UndeleteInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// RetryInstance 重试失败的实例。
func (a *API) RetryInstance(ctx context.Context, req gen.RetryInstanceRequestObject) (gen.RetryInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionRetry, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.RetryInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// GetOperation 返回操作进度。
func (a *API) GetOperation(ctx context.Context, req gen.GetOperationRequestObject) (gen.GetOperationResponseObject, error) {
	op, err := a.Instances.GetOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.GetOperation200JSONResponse(operationDTO(op)), nil
}

// CancelOperation 请求取消等待容量的操作。
func (a *API) CancelOperation(ctx context.Context, req gen.CancelOperationRequestObject) (gen.CancelOperationResponseObject, error) {
	op, err := a.Instances.CancelOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.CancelOperation202JSONResponse(operationDTO(op)), nil
}

// withLifecycleTimes 填入预计休眠与回收时间、沙箱会话上限与计划内 / 强制重启时间，以及沙箱目标上的唤醒方式（由
// InstanceService.LifecycleTimes 计算）。
func withLifecycleTimes(out gen.Instance, times map[string]service.InstanceTimes) gen.Instance {
	t := times[out.Id]
	if t.Hibernate != nil {
		at := t.Hibernate.UTC()
		out.HibernateAt = &at
	}
	if t.Reclaim != nil {
		at := t.Reclaim.UTC()
		out.ReclaimAt = &at
	}
	if t.SessionDeadline != nil && t.PlannedRestart != nil && t.ForcedRestart != nil {
		d, p, f := t.SessionDeadline.UTC(), t.PlannedRestart.UTC(), t.ForcedRestart.UTC()
		out.SessionDeadline, out.PlannedRestartAt, out.ForcedRestartAt = &d, &p, &f
	}
	out.WakeEstimateSeconds = t.WakeEstimateSeconds
	if t.SandboxWake != "" {
		out.Sandbox = &gen.InstanceSandbox{Wake: gen.InstanceSandboxWake(t.SandboxWake), UpgradeApply: gen.SandboxUpgradeApply(t.SandboxUpgradeApply)}
	}
	return withSandboxSwitches(out, t)
}

func instanceDTO(i service.InstanceView, gate service.EnvironmentGate) gen.Instance {
	env := gate.For(i)
	out := gen.Instance{
		Id: i.ID, ProjectId: i.ProjectID, OwnerId: i.OwnerID, Name: i.Name,
		State: gen.InstanceState(i.State), DesiredState: gen.InstanceDesiredState(i.DesiredState),
		InstanceClass:    i.InstanceClass,
		Resources:        gen.InstanceResources{CpuMillis: i.CPUMillis, MemoryBytes: i.MemoryBytes, DiskBytes: i.DiskBytes},
		RuntimeVersionId: i.RuntimeVersionID, StatusReason: i.StatusReason, StatusMessage: i.StatusMessage,
		PendingRuntimeVersionId: optString(i.PendingRuntimeVersionID),
		CustomImageId:           optString(i.CustomImageID), CustomImageBuildId: optString(i.CustomImageBuildID),
		TargetId: optString(i.TargetID), NodeId: optString(i.NodeID), Pinned: i.Pinned,
		ArchiveExpiresAt: i.ArchiveExpiresAt, DeleteAfter: i.DeleteAfter, KeepAwakeUntil: i.KeepAwakeUntil, LastActiveAt: i.LastActiveAt,
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt,
		EgressWarning: egressWarningDTO(i.EgressWarning), RebuildWarning: rebuildWarningDTO(i.RebuildWarning),
		EnvironmentId: env.ID, EnvironmentUrl: optString(env.URL),
		EnvironmentIdStatus: gen.InstanceEnvironmentIdStatus(env.Status), EnvironmentIdPending: env.Pending,
	}
	if len(i.AgentVersions) > 0 {
		av := gen.InstanceAgentVersions(i.AgentVersions)
		out.AgentVersions = &av
	}
	if p := i.PendingImage; p != nil {
		raw, _ := json.Marshal(p.CustomImageID)
		out.PendingImage = &gen.PendingInstanceImage{CustomImageId: raw}
		if p.WhenIdle {
			out.PendingImage.WhenIdle = &p.WhenIdle
		}
	}
	if w := i.ImageWarning; w != nil {
		out.ImageWarning = &gen.InstanceImageWarning{
			Code: gen.InstanceImageWarningCode(w.Code), CustomImageId: w.CustomImageID, Reason: w.Reason, OccurredAt: w.OccurredAt.UTC(),
		}
		if w.RuntimeVersionID != "" {
			out.ImageWarning.RuntimeVersionId = &w.RuntimeVersionID
		}
	}
	return out
}

// HibernateInstance 休眠实例。
func (a *API) HibernateInstance(ctx context.Context, req gen.HibernateInstanceRequestObject) (gen.HibernateInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionHibernate, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.HibernateInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// WakeInstance 唤醒实例。
func (a *API) WakeInstance(ctx context.Context, req gen.WakeInstanceRequestObject) (gen.WakeInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionWake, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.WakeInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// SnapshotInstance 为实例创建手动快照。
func (a *API) SnapshotInstance(ctx context.Context, req gen.SnapshotInstanceRequestObject) (gen.SnapshotInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Snapshot(ctx, req.Instance, deref(req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.SnapshotInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// RebuildInstance 重建实例。
func (a *API) RebuildInstance(ctx context.Context, req gen.RebuildInstanceRequestObject) (gen.RebuildInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	in := service.RebuildInput{IdempotencyKey: deref(req.Params.IdempotencyKey)}
	if b := req.Body; b != nil {
		in.SnapshotID, in.TargetID, in.SkipSnapshot = deref(b.SnapshotId), deref(b.TargetId), deref(b.SkipSnapshot)
		in.RuntimeVersionID = deref(b.RuntimeVersionId)
		in.ConfirmSnapshotFallback = deref(b.ConfirmSnapshotFallback)
	}
	out, err := a.Instances.Rebuild(ctx, req.Instance, in)
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.RebuildInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// RestoreInstance 恢复归档的实例（202）。
func (a *API) RestoreInstance(ctx context.Context, req gen.RestoreInstanceRequestObject) (gen.RestoreInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	in := service.RestoreInput{IdempotencyKey: deref(req.Params.IdempotencyKey)}
	if b := req.Body; b != nil {
		in.TargetID = deref(b.TargetId)
	}
	out, err := a.Instances.Restore(ctx, req.Instance, in)
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.RestoreInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// ArchiveInstance 由管理员立即回收实例（202）。
func (a *API) ArchiveInstance(ctx context.Context, req gen.ArchiveInstanceRequestObject) (gen.ArchiveInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	out, err := a.Instances.Archive(ctx, req.Instance, req.Body.Reason, deref(req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.ArchiveInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// TransferInstance 转移实例所有权。
func (a *API) TransferInstance(ctx context.Context, req gen.TransferInstanceRequestObject) (gen.TransferInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	inst, err := a.Instances.Transfer(ctx, req.Instance, req.Body.OwnerId)
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(inst, gate)
	return gen.TransferInstance200JSONResponse(dto), nil
}

// RestartInstance 重启实例。
func (a *API) RestartInstance(ctx context.Context, req gen.RestartInstanceRequestObject) (gen.RestartInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionRestart, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.RestartInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// KeepInstanceAwake 设置保持唤醒。
func (a *API) KeepInstanceAwake(ctx context.Context, req gen.KeepInstanceAwakeRequestObject) (gen.KeepInstanceAwakeResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	hours := min(max(req.Body.Hours, -1), 1000) // 越界值交给 service 校验，这里只防止溢出
	out, err := a.Instances.KeepAwake(ctx, req.Instance, time.Duration(hours)*time.Hour, deref(req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	dto := instanceOpDTO(out, gate)
	return gen.KeepInstanceAwake202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(dto)}, nil
}

// PinInstance 钉住实例。
func (a *API) PinInstance(ctx context.Context, req gen.PinInstanceRequestObject) (gen.PinInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	inst, err := a.Instances.SetPinned(ctx, req.Instance, true)
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(inst, gate)
	return gen.PinInstance200JSONResponse(dto), nil
}

// UpdateInstance 重命名实例。
func (a *API) UpdateInstance(ctx context.Context, req gen.UpdateInstanceRequestObject) (gen.UpdateInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	inst, err := a.Instances.Rename(ctx, req.Instance, req.Body.Name)
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(inst, gate)
	return gen.UpdateInstance200JSONResponse(dto), nil
}

// SetInstanceAgentVersions 设置成员为实例选择的 Agent 版本（需求文档 §9.5"成员选择"，第 249 项）。
func (a *API) SetInstanceAgentVersions(ctx context.Context, req gen.SetInstanceAgentVersionsRequestObject) (gen.SetInstanceAgentVersionsResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	inst, err := a.Instances.SetAgentVersions(ctx, req.Instance, req.Body.AgentVersions)
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(inst, gate)
	return gen.SetInstanceAgentVersions200JSONResponse(dto), nil
}

// GetInstanceAgentVersions 返回实例可选的 Agent 版本（成员选择版本的界面数据，第 249、321 项）。
func (a *API) GetInstanceAgentVersions(ctx context.Context, req gen.GetInstanceAgentVersionsRequestObject) (gen.GetInstanceAgentVersionsResponseObject, error) {
	c, err := a.Instances.AgentVersionChoice(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	out := gen.InstanceAgentVersionChoice{
		MemberVersionChoice: c.MemberVersionChoice, Applies: c.NotApplied == "", RuntimeVersion: c.RuntimeVersion,
		Agents: []gen.InstanceAgentVersionOptions{},
	}
	if c.NotApplied != "" {
		r := gen.InstanceAgentVersionChoiceNotAppliedReason(c.NotApplied)
		out.NotAppliedReason = &r
	}
	for _, ag := range c.Agents {
		o := gen.InstanceAgentVersionOptions{
			AgentKey: ag.Key, DisplayName: ag.DisplayName, SelectedVersion: ag.Selected, DefaultVersion: ag.Default,
			Versions: make([]gen.InstanceAgentVersionOption, 0, len(ag.Versions)),
		}
		for _, v := range ag.Versions {
			ch := v.Channel
			if ch == "" {
				ch = "stable"
			}
			o.Versions = append(o.Versions, gen.InstanceAgentVersionOption{
				Version: v.Version, Channel: gen.InstanceAgentVersionOptionChannel(ch), Ready: v.Ready, ReleasedAt: v.ReleasedAt,
			})
		}
		out.Agents = append(out.Agents, o)
	}
	return gen.GetInstanceAgentVersions200JSONResponse(out), nil
}

func agentVersionsIn(v *gen.InstanceAgentVersions) map[string]string {
	if v == nil {
		return nil
	}
	return *v
}

// UnpinInstance 取消钉住。
func (a *API) UnpinInstance(ctx context.Context, req gen.UnpinInstanceRequestObject) (gen.UnpinInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	inst, err := a.Instances.SetPinned(ctx, req.Instance, false)
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(inst, gate)
	return gen.UnpinInstance200JSONResponse(dto), nil
}

func operationDTO(o service.OperationView) gen.Operation {
	out := gen.Operation{
		Id: o.ID, InstanceId: o.InstanceID, Type: gen.OperationType(o.Type), Status: gen.OperationStatus(o.Status),
		ErrorCode: o.ErrorCode, ErrorMessage: o.ErrorMessage, CreatedAt: o.CreatedAt,
		StartedAt: o.StartedAt, FinishedAt: o.FinishedAt,
		ProjectId: optString(o.ProjectID), InstanceName: optString(o.InstanceName),
		SnapshotId: optString(o.SnapshotID), RestoreSnapshotId: optString(o.RestoreSnapshotID), RequestedBy: optString(o.RequestedBy),
	}
	if o.ActorType != "" {
		at := gen.OperationActorType(o.ActorType)
		out.ActorType = &at
	}
	if o.WaitingReason != "" {
		wr := gen.OperationWaitingReason(o.WaitingReason)
		out.WaitingReason, out.WaitingMessage, out.WaitingSince = &wr, optString(o.WaitingMessage), o.WaitingSince
	}
	out.CancelRequestedAt = o.CancelRequestedAt
	if o.Cancellable {
		out.Cancellable = &o.Cancellable
	}
	return out
}

func instanceOpDTO(o *service.InstanceOp, gate service.EnvironmentGate) gen.InstanceOperation {
	return gen.InstanceOperation{Instance: instanceDTO(o.Instance, gate), Operation: operationDTO(o.Operation)}
}

// UpgradeInstance 升级实例的 Runtime：运行中的实例以重启立即生效（202），否则下次启动时生效（200）。
func (a *API) UpgradeInstance(ctx context.Context, req gen.UpgradeInstanceRequestObject) (gen.UpgradeInstanceResponseObject, error) {
	// 先读闸门、后读实例：complete 与实例重置在同一事务提交，之后读到的实例行不会早于该闸门（§6.2）。
	gate, err := a.Instances.EnvironmentGate(ctx)
	if err != nil {
		return nil, err
	}
	var in service.UpgradeInput
	if req.Body != nil {
		in.RuntimeVersionID = deref(req.Body.RuntimeVersionId)
		image, err := nullableID(req.Body.CustomImageId, "custom_image_id")
		if err != nil {
			return nil, err
		}
		if image != nil {
			in.SetImage, in.CustomImageID = true, *image
		}
	}
	out, err := a.Instances.Upgrade(ctx, req.Instance, in, deref(req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	dto := instanceDTO(out.Instance, gate)
	resp := gen.UpgradeInstanceResponse{Instance: dto}
	if out.WaitingImage {
		resp.WaitingImage = &out.WaitingImage
	}
	if out.Operation == nil {
		return gen.UpgradeInstance200JSONResponse(resp), nil
	}
	op := operationDTO(*out.Operation)
	resp.Operation = &op
	return gen.UpgradeInstance202JSONResponse(resp), nil
}

// rebuildWarningDTO 返回实例上保存的重建保护结果（t3code#57；没有时为 nil）。
func rebuildWarningDTO(w *domain.InstanceRebuildWarning) *gen.InstanceRebuildWarning {
	if w == nil {
		return nil
	}
	out := &gen.InstanceRebuildWarning{Code: gen.InstanceRebuildWarningCode(w.Code), Reason: w.Reason, OccurredAt: w.OccurredAt.UTC()}
	if w.SnapshotID != "" {
		out.SnapshotId = &w.SnapshotID
	}
	if w.SnapshotCompletedAt != nil {
		at := w.SnapshotCompletedAt.UTC()
		out.SnapshotCompletedAt = &at
	}
	if w.OperationID != "" {
		out.OperationId = &w.OperationID
	}
	return out
}
