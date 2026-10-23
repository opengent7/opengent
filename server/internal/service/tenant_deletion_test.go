package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestValidateTenantDeletionRestore(t *testing.T) {
	now := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	deadline := now.Add(30 * 24 * time.Hour)
	for name, tc := range map[string]struct {
		status   string
		deadline pgtype.Timestamptz
		at       time.Time
		wantErr  bool
	}{
		"within grace": {domain.TenantDeleting, pgtype.Timestamptz{Time: deadline, Valid: true}, now, false},
		"expired":      {domain.TenantDeleting, pgtype.Timestamptz{Time: now.Add(-time.Second), Valid: true}, now, true},
		"active":       {domain.TenantActive, pgtype.Timestamptz{Time: deadline, Valid: true}, now, true},
		"missing date": {domain.TenantDeleting, pgtype.Timestamptz{}, now, true},
	} {
		t.Run(name, func(t *testing.T) {
			err := validateTenantDeletionRestore(sqlc.Tenant{Status: tc.status, DeleteAfter: tc.deadline}, tc.at)
			if tc.wantErr {
				if errs.From(err).Code != errs.CodeInvalidState {
					t.Fatalf("error = %v, want INVALID_STATE", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
