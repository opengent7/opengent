package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListInstanceClasses(ctx context.Context, req gen.ListInstanceClassesRequestObject) (gen.ListInstanceClassesResponseObject, error) {
	cs, err := a.InstanceClasses.List(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceClasses200JSONResponse{Items: mapSlice(cs, instanceClassDTO)}, nil
}

func (a *API) CreateInstanceClass(ctx context.Context, req gen.CreateInstanceClassRequestObject) (gen.CreateInstanceClassResponseObject, error) {
	c, err := requireBody(req.Body, func(b *gen.InstanceClassInput) (service.InstanceClassView, error) {
		return a.InstanceClasses.Create(ctx, instanceClassInput(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateInstanceClass201JSONResponse(instanceClassDTO(c)), nil
}

func (a *API) UpdateInstanceClass(ctx context.Context, req gen.UpdateInstanceClassRequestObject) (gen.UpdateInstanceClassResponseObject, error) {
	c, err := requireBody(req.Body, func(b *gen.InstanceClassInput) (service.InstanceClassView, error) {
		return a.InstanceClasses.Update(ctx, req.Class, instanceClassInput(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateInstanceClass200JSONResponse(instanceClassDTO(c)), nil
}

func (a *API) DeleteInstanceClass(ctx context.Context, req gen.DeleteInstanceClassRequestObject) (gen.DeleteInstanceClassResponseObject, error) {
	if err := a.InstanceClasses.Delete(ctx, req.Class); err != nil {
		return nil, err
	}
	return gen.DeleteInstanceClass204Response{}, nil
}

func instanceClassInput(b gen.InstanceClassInput) service.InstanceClassInput {
	in := service.InstanceClassInput{
		Key: b.Key, Name: b.Name, CPUMillis: b.CpuMillis, MemoryBytes: b.MemoryBytes, DiskBytes: b.DiskBytes,
		AllowedProjectIDs: deref(b.AllowedProjectIds), Default: deref(b.Default), SandboxLevel: enumStr(b.SandboxLevel),
	}
	if b.AllowedTargetTypes != nil {
		in.AllowedTargetTypes = strs(*b.AllowedTargetTypes)
	}
	return in
}

func instanceClassDTO(c service.InstanceClassView) gen.InstanceClass {
	return gen.InstanceClass{
		Id: c.ID, Key: c.Key, Name: c.Name, CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes,
		SandboxLevel: gen.InstanceClassSandboxLevel(c.SandboxLevel), AllowedTargetTypes: c.AllowedTargetTypes,
		AllowedProjectIds: c.AllowedProjectIDs, Default: c.Default,
	}
}
