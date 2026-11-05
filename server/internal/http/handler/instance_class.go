package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// InstanceClassService 是实例规格接口依赖的用例。
type InstanceClassService interface {
	List(ctx context.Context, projectID string) ([]sqlc.InstanceClass, error)
	Create(ctx context.Context, in service.InstanceClassInput) (sqlc.InstanceClass, error)
	Update(ctx context.Context, id string, in service.InstanceClassInput) (sqlc.InstanceClass, error)
	Delete(ctx context.Context, id string) error
}

// ListInstanceClasses 返回实例规格。
func (a *API) ListInstanceClasses(ctx context.Context, req gen.ListInstanceClassesRequestObject) (gen.ListInstanceClassesResponseObject, error) {
	cs, err := a.InstanceClasses.List(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstanceClasses200JSONResponse{Items: make([]gen.InstanceClass, 0, len(cs))}
	for _, c := range cs {
		resp.Items = append(resp.Items, instanceClassDTO(c))
	}
	return resp, nil
}

// CreateInstanceClass 新建实例规格。
func (a *API) CreateInstanceClass(ctx context.Context, req gen.CreateInstanceClassRequestObject) (gen.CreateInstanceClassResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	c, err := a.InstanceClasses.Create(ctx, instanceClassInput(*req.Body))
	if err != nil {
		return nil, err
	}
	return gen.CreateInstanceClass201JSONResponse(instanceClassDTO(c)), nil
}

// UpdateInstanceClass 修改实例规格。
func (a *API) UpdateInstanceClass(ctx context.Context, req gen.UpdateInstanceClassRequestObject) (gen.UpdateInstanceClassResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	c, err := a.InstanceClasses.Update(ctx, req.Class, instanceClassInput(*req.Body))
	if err != nil {
		return nil, err
	}
	return gen.UpdateInstanceClass200JSONResponse(instanceClassDTO(c)), nil
}

// DeleteInstanceClass 删除实例规格。
func (a *API) DeleteInstanceClass(ctx context.Context, req gen.DeleteInstanceClassRequestObject) (gen.DeleteInstanceClassResponseObject, error) {
	if err := a.InstanceClasses.Delete(ctx, req.Class); err != nil {
		return nil, err
	}
	return gen.DeleteInstanceClass204Response{}, nil
}

func instanceClassInput(b gen.InstanceClassInput) service.InstanceClassInput {
	in := service.InstanceClassInput{
		Key: b.Key, Name: b.Name, CPUMillis: b.CpuMillis, MemoryBytes: b.MemoryBytes, DiskBytes: b.DiskBytes,
		AllowedProjectIDs: deref(b.AllowedProjectIds), Default: deref(b.Default),
		AllowMemberSSHTargets: deref(b.AllowMemberSshTargets),
	}
	if b.SandboxLevel != nil {
		in.SandboxLevel = string(*b.SandboxLevel)
	}
	if b.AllowedTargetTypes != nil {
		for _, t := range *b.AllowedTargetTypes {
			in.AllowedTargetTypes = append(in.AllowedTargetTypes, string(t))
		}
	}
	return in
}

func instanceClassDTO(c sqlc.InstanceClass) gen.InstanceClass {
	return gen.InstanceClass{
		Id: c.ID, Key: c.Key, Name: c.Name, CpuMillis: c.CpuMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes,
		SandboxLevel: gen.InstanceClassSandboxLevel(c.SandboxLevel), AllowedTargetTypes: c.AllowedTargetTypes,
		AllowedProjectIds: c.AllowedProjectIds, Default: c.IsDefault, AllowMemberSshTargets: c.AllowMemberSshTargets,
	}
}
