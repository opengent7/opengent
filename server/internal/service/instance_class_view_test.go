package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewInstanceClassView(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, cst)
	v := newInstanceClassView(sqlc.InstanceClass{
		ID: "icl_1", TenantID: "tnt_1", Key: "small", Name: "Small", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
		SandboxLevel: "standard", AllowedTargetTypes: []string{"docker"}, AllowedProjectIds: []string{"prj_1"}, IsDefault: true,
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: created.Add(time.Minute), Valid: true},
	})
	require.Equal(t, InstanceClassView{
		ID: "icl_1", Key: "small", Name: "Small", CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
		SandboxLevel: "standard", AllowedTargetTypes: []string{"docker"}, AllowedProjectIDs: []string{"prj_1"}, Default: true,
		CreatedAt: created.UTC(), UpdatedAt: created.Add(time.Minute).UTC(),
	}, v)
	require.Equal(t, time.UTC, v.CreatedAt.Location())

	require.Empty(t, newInstanceClassViews(nil))
	require.NotNil(t, newInstanceClassViews(nil))
}
