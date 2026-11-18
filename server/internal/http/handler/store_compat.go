package handler

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// 这些转换函数只服务于尚未迁移到 service 视图类型的 handler（分层迁移期间的过渡）。迁移后的领域由 service
// 给出 time.Time / string，不要新增调用；所有调用去掉后删除本文件，并从 storeTypeAllowlist（layering_test.go）与 depguard 例外（.golangci.yml）中删掉。

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func utcPtr(t pgtype.Timestamptz) *time.Time { return timePtr(t) }

func textPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}
