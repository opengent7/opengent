package service

import (
	"context"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AuditService struct {
	store Store
	audit *audit.Recorder
}

func NewAuditService(s Store, rec *audit.Recorder) *AuditService {
	return &AuditService{store: s, audit: rec}
}

func (s *AuditService) RecordFailure(ctx context.Context, e audit.Entry) error {
	e.Result = audit.ResultFailure
	if e.ID == "" {
		return s.audit.Record(ctx, s.store.Queries(), e)
	}
	return s.store.WithTx(ctx, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, e) })
}
