package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// 沙箱目标的管理员开关（D-083；用户待确认第 99、119 / 126、121 / 130 / 143、129、140 项）。

// sandboxSettingsIn 把请求中的设置转为补丁（省略的项不修改）。
func sandboxSettingsIn(s *gen.SandboxTargetSettings) domain.SandboxTargetSettingsPatch {
	if s == nil {
		return domain.SandboxTargetSettingsPatch{}
	}
	p := domain.SandboxTargetSettingsPatch{
		StrictAccountChecks: s.StrictAccountChecks, CustomImages: s.CustomImages, SnapshotRetention: s.SnapshotRetention,
		SnapshotExpirationDays: s.SnapshotExpirationDays,
	}
	if s.ResourceShape != nil {
		v := string(*s.ResourceShape)
		p.ResourceShape = &v
	}
	return p
}

// sandboxSettingsDTO 返回目标的设置：Vercel 专有的项只对 vercel 目标给出。
func sandboxSettingsDTO(driver string, s domain.SandboxTargetSettings) gen.SandboxTargetSettings {
	strict, custom := s.StrictAccountChecks, s.CustomImages
	out := gen.SandboxTargetSettings{StrictAccountChecks: &strict, CustomImages: &custom}
	if driver == domain.SandboxDriverVercel {
		retention, expiration := s.SnapshotRetention, s.SnapshotExpirationDays
		shape := gen.SandboxTargetSettingsResourceShape(s.ResourceShape)
		out.SnapshotRetention, out.SnapshotExpirationDays, out.ResourceShape = &retention, &expiration, &shape
	}
	return out
}

func sandboxDriverSettingsDTO(v service.SandboxDriverSettingsView) gen.SandboxDriverSettings {
	out := gen.SandboxDriverSettings{HiddenDrivers: []gen.SandboxDriverSettingsHiddenDrivers{}}
	for _, d := range v.Hidden {
		out.HiddenDrivers = append(out.HiddenDrivers, gen.SandboxDriverSettingsHiddenDrivers(d))
	}
	reg := v.Registered
	out.RegisteredDrivers = &reg
	return out
}

// GetSandboxDriverSettings 返回平台提供哪些沙箱驱动。
func (a *API) GetSandboxDriverSettings(ctx context.Context, _ gen.GetSandboxDriverSettingsRequestObject) (gen.GetSandboxDriverSettingsResponseObject, error) {
	v, err := a.Platform.GetSandboxDriverSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSandboxDriverSettings200JSONResponse(sandboxDriverSettingsDTO(v)), nil
}

// UpdateSandboxDriverSettings 修改平台提供哪些沙箱驱动。
func (a *API) UpdateSandboxDriverSettings(ctx context.Context, req gen.UpdateSandboxDriverSettingsRequestObject) (gen.UpdateSandboxDriverSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	hidden := make([]string, 0, len(req.Body.HiddenDrivers))
	for _, d := range req.Body.HiddenDrivers {
		hidden = append(hidden, string(d))
	}
	v, err := a.Platform.UpdateSandboxDriverSettings(ctx, domain.SandboxDriverSettings{Hidden: hidden})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSandboxDriverSettings200JSONResponse(sandboxDriverSettingsDTO(v)), nil
}
