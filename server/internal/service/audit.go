package service

import (
	"context"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 在独立事务中写入审计，用于业务事务已回滚的失败记录。
type AuditService struct {
	store Store
	audit *audit.Recorder
}

func NewAuditService(s Store, rec *audit.Recorder) *AuditService {
	return &AuditService{store: s, audit: rec}
}

func (s *AuditService) RecordFailure(ctx context.Context, e audit.Entry) error {
	e.Result = audit.ResultFailure
	return s.store.WithTx(ctx, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, e) })
}
