package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewSecretView(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, cst)
	updated := created.Add(time.Hour)
	v := newSecretView(sqlc.Secret{
		ID: "sec_1", TenantID: "tnt_1", Scope: "tenant", Name: "token", Type: "env", EnvName: "TOKEN",
		Description: "d", ValueEnc: []byte("ciphertext"), Last4: "abcd", AllowedProjectIds: []string{"prj_1"},
		CreatedBy: pgtype.Text{String: "usr_1", Valid: true},
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: updated, Valid: true},
	})
	require.Equal(t, SecretView{
		ID: "sec_1", Scope: "tenant", Name: "token", Type: "env", EnvName: "TOKEN", Description: "d", Last4: "abcd",
		AllowedProjectIDs: []string{"prj_1"}, CreatedBy: "usr_1", CreatedAt: created.UTC(), UpdatedAt: updated.UTC(),
	}, v)
	require.Equal(t, time.UTC, v.CreatedAt.Location())
	require.Equal(t, time.UTC, v.UpdatedAt.Location())

	// 没有创建者（例如系统创建）时为空。
	require.Empty(t, newSecretView(sqlc.Secret{ID: "sec_2"}).CreatedBy)
}
