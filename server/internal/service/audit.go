package service

import (
	"context"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// AuditService 在独立事务中写入审计，用于业务事务已回滚的失败记录。
type AuditService struct {
	store Store
	audit *audit.Recorder
}

// NewAuditService 创建 AuditService。
func NewAuditService(s Store, rec *audit.Recorder) *AuditService {
	return &AuditService{store: s, audit: rec}
}

// RecordFailure 写入一条失败审计。
func (s *AuditService) RecordFailure(ctx context.Context, e audit.Entry) error {
	e.Result = audit.ResultFailure
	return s.store.WithTx(ctx, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, e) })
}
