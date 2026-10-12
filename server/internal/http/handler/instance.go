package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// InstanceService 是实例接口依赖的用例。
type InstanceService interface {
	Classes(ctx context.Context) ([]domain.InstanceClass, error)
	List(ctx context.Context, scope, projectID string, pageSize int, pageToken string) (*service.InstancePage, error)
	Get(ctx context.Context, instanceID string) (sqlc.AgentInstance, error)
	GetOperation(ctx context.Context, operationID string) (sqlc.Operation, error)
	Create(ctx context.Context, in service.CreateInstanceInput) (*service.InstanceOp, error)
	Act(ctx context.Context, instanceID string, action domain.InstanceAction, opts service.ActionOptions) (*service.InstanceOp, error)
	Connect(ctx context.Context, instanceID string) (*service.ConnectResult, error)
	IssueGatewayTicket(ctx context.Context, instanceID string) (*service.GatewayTicket, error)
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

// CreateGatewayTicket 签发 Gateway 一次性票据（只有所有者）。
func (a *API) CreateGatewayTicket(ctx context.Context, req gen.CreateGatewayTicketRequestObject) (gen.CreateGatewayTicketResponseObject, error) {
	out, err := a.Instances.IssueGatewayTicket(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.CreateGatewayTicket201JSONResponse{Ticket: out.Ticket, ExpiresAt: out.ExpiresAt.UTC()}, nil
}

// ListInstanceClasses 返回实例规格。
func (a *API) ListInstanceClasses(ctx context.Context, _ gen.ListInstanceClassesRequestObject) (gen.ListInstanceClassesResponseObject, error) {
	cs, err := a.Instances.Classes(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstanceClasses200JSONResponse{Items: make([]gen.InstanceClass, 0, len(cs))}
	for _, c := range cs {
		resp.Items = append(resp.Items, gen.InstanceClass{
			Key: c.Key, CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes,
			Default: c.Key == domain.DefaultInstanceClass,
		})
	}
	return resp, nil
}

// ListInstances 返回实例列表。
func (a *API) ListInstances(ctx context.Context, req gen.ListInstancesRequestObject) (gen.ListInstancesResponseObject, error) {
	scope := ""
	if req.Params.Scope != nil {
		scope = string(*req.Params.Scope)
	}
	page, err := a.Instances.List(ctx, scope, deref(req.Params.ProjectId), deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstances200JSONResponse{Items: make([]gen.Instance, 0, len(page.Items))}
	for _, inst := range page.Items {
		resp.Items = append(resp.Items, instanceDTO(inst))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// CreateInstance 创建实例（202）。
func (a *API) CreateInstance(ctx context.Context, req gen.CreateInstanceRequestObject) (gen.CreateInstanceResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	out, err := a.Instances.Create(ctx, service.CreateInstanceInput{
		Name: req.Body.Name, ProjectID: req.Body.ProjectId, InstanceClass: deref(req.Body.InstanceClass),
		TargetID: deref(req.Body.TargetId), IdempotencyKey: deref(req.Params.IdempotencyKey),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateInstance202JSONResponse(instanceOpDTO(out)), nil
}

// GetInstance 返回实例详情。
func (a *API) GetInstance(ctx context.Context, req gen.GetInstanceRequestObject) (gen.GetInstanceResponseObject, error) {
	inst, err := a.Instances.Get(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.GetInstance200JSONResponse(instanceDTO(inst)), nil
}

// DeleteInstance 删除实例（进入宽限期；force 时立即清除）。
func (a *API) DeleteInstance(ctx context.Context, req gen.DeleteInstanceRequestObject) (gen.DeleteInstanceResponseObject, error) {
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionDelete, service.ActionOptions{
		Force: deref(req.Params.Force), IdempotencyKey: deref(req.Params.IdempotencyKey),
	})
	if err != nil {
		return nil, err
	}
	return gen.DeleteInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(instanceOpDTO(out))}, nil
}

// StartInstance 启动实例。
func (a *API) StartInstance(ctx context.Context, req gen.StartInstanceRequestObject) (gen.StartInstanceResponseObject, error) {
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionStart, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.StartInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(instanceOpDTO(out))}, nil
}

// StopInstance 停止实例。
func (a *API) StopInstance(ctx context.Context, req gen.StopInstanceRequestObject) (gen.StopInstanceResponseObject, error) {
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionStop, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.StopInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(instanceOpDTO(out))}, nil
}

// UndeleteInstance 撤销删除。
func (a *API) UndeleteInstance(ctx context.Context, req gen.UndeleteInstanceRequestObject) (gen.UndeleteInstanceResponseObject, error) {
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionUndelete, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.UndeleteInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(instanceOpDTO(out))}, nil
}

// RetryInstance 重试失败的实例。
func (a *API) RetryInstance(ctx context.Context, req gen.RetryInstanceRequestObject) (gen.RetryInstanceResponseObject, error) {
	out, err := a.Instances.Act(ctx, req.Instance, domain.ActionRetry, service.ActionOptions{IdempotencyKey: deref(req.Params.IdempotencyKey)})
	if err != nil {
		return nil, err
	}
	return gen.RetryInstance202JSONResponse{InstanceOperationJSONResponse: gen.InstanceOperationJSONResponse(instanceOpDTO(out))}, nil
}

// GetOperation 返回操作进度。
func (a *API) GetOperation(ctx context.Context, req gen.GetOperationRequestObject) (gen.GetOperationResponseObject, error) {
	op, err := a.Instances.GetOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.GetOperation200JSONResponse(operationDTO(op)), nil
}

func instanceDTO(i sqlc.AgentInstance) gen.Instance {
	out := gen.Instance{
		Id: i.ID, ProjectId: i.ProjectID, OwnerId: i.OwnerID, Name: i.Name,
		State: gen.InstanceState(i.State), DesiredState: gen.InstanceDesiredState(i.DesiredState),
		InstanceClass:    i.InstanceClass,
		Resources:        gen.InstanceResources{CpuMillis: i.CpuMillis, MemoryBytes: i.MemoryBytes, DiskBytes: i.DiskBytes},
		RuntimeVersionId: i.RuntimeVersionID, StatusReason: i.StatusReason, StatusMessage: i.StatusMessage,
		CreatedAt: i.CreatedAt.Time.UTC(), UpdatedAt: i.UpdatedAt.Time.UTC(),
	}
	if i.TargetID.Valid {
		out.TargetId = &i.TargetID.String
	}
	if i.NodeID.Valid {
		out.NodeId = &i.NodeID.String
	}
	if i.DeleteAfter.Valid && i.State == string(domain.StateDeletePending) {
		t := i.DeleteAfter.Time.UTC()
		out.DeleteAfter = &t
	}
	return out
}

func operationDTO(o sqlc.Operation) gen.Operation {
	out := gen.Operation{
		Id: o.ID, InstanceId: o.InstanceID, Type: gen.OperationType(o.Type), Status: gen.OperationStatus(o.Status),
		ErrorCode: o.ErrorCode, ErrorMessage: o.ErrorMessage, CreatedAt: o.CreatedAt.Time.UTC(),
	}
	if o.StartedAt.Valid {
		t := o.StartedAt.Time.UTC()
		out.StartedAt = &t
	}
	if o.FinishedAt.Valid {
		t := o.FinishedAt.Time.UTC()
		out.FinishedAt = &t
	}
	return out
}

func instanceOpDTO(o *service.InstanceOp) gen.InstanceOperation {
	return gen.InstanceOperation{Instance: instanceDTO(o.Instance), Operation: operationDTO(o.Operation)}
}
