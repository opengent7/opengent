package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewInvitationView(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, cst)
	v := newInvitationView(sqlc.TenantInvitation{
		ID: "inv_1", TenantID: "tnt_1", Email: "a@example.com", Role: "tenant_member", ProjectIds: []string{"prj_1"},
		TokenHash: "hash", InvitedBy: pgtype.Text{String: "usr_1", Valid: true},
		ExpiresAt: pgtype.Timestamptz{Time: created.Add(7 * 24 * time.Hour), Valid: true},
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	})
	require.Equal(t, InvitationView{
		ID: "inv_1", Email: "a@example.com", Role: "tenant_member", ProjectIDs: []string{"prj_1"},
		ExpiresAt: created.Add(7 * 24 * time.Hour).UTC(), CreatedAt: created.UTC(),
	}, v)
	require.Equal(t, time.UTC, v.ExpiresAt.Location())
	require.Equal(t, time.UTC, v.CreatedAt.Location())
}
