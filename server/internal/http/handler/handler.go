// Package handler 实现 OpenAPI 生成的 StrictServerInterface。
//
// handler 只做参数到服务调用的转换与响应映射，业务判断在 service 层（AGENTS.md §3.2）。
package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// Pinger 用于健康检查。
type Pinger interface {
	Ping(ctx context.Context) error
}

// API 是平台 API 的实现。
type API struct {
	DB Pinger
}

var _ gen.StrictServerInterface = (*API)(nil)

// GetHealth 返回服务健康状态；数据库不可达时返回 UNAVAILABLE。
func (a *API) GetHealth(ctx context.Context, _ gen.GetHealthRequestObject) (gen.GetHealthResponseObject, error) {
	if err := a.DB.Ping(ctx); err != nil {
		return nil, errs.Wrap(errs.CodeUnavailable, "database unavailable", err)
	}
	return gen.GetHealth200JSONResponse{Status: "ok"}, nil
}
