package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var targetViewTime = time.Date(2026, 11, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))

func targetViewTS(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func TestNewTargetViewParsesLabels(t *testing.T) {
	row := sqlc.ExecutionTarget{ID: "tgt_1", TenantID: "tnt_1", Labels: []byte(`{"zone":"a"}`), CreatedAt: targetViewTS(targetViewTime)}
	v, err := newTargetView(row)
	assert.NoError(t, err)
	assert.Equal(t, map[string]string{"zone": "a"}, v.Labels)
	assert.Equal(t, []string{}, v.ProjectIDs)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, targetViewTime.UTC(), v.CreatedAt)
	assert.Equal(t, "tnt_1", v.row.TenantID)

	row.Labels = []byte(`null`)
	v, err = newTargetView(row)
	assert.NoError(t, err)
	assert.Nil(t, v.Labels)

	row.Labels = []byte(`not json`)
	_, err = newTargetView(row)
	assert.Error(t, err)
}

func TestNewNodeInfoConvertsNullableHeartbeat(t *testing.T) {
	row := sqlc.TargetNode{ID: "nod_1", Os: "linux", Kvm: true, CreatedAt: targetViewTS(targetViewTime)}
	n := newNodeInfo(row, "ready")
	assert.Equal(t, "ready", n.Status)
	assert.Equal(t, "linux", n.OS)
	assert.True(t, n.KVM)
	assert.Nil(t, n.LastHeartbeatAt)
	assert.Equal(t, time.UTC, n.CreatedAt.Location())

	row.LastHeartbeatAt = targetViewTS(targetViewTime)
	n = newNodeInfo(row, "ready")
	if assert.NotNil(t, n.LastHeartbeatAt) {
		assert.Equal(t, time.UTC, n.LastHeartbeatAt.Location())
		assert.Equal(t, targetViewTime.UTC(), *n.LastHeartbeatAt)
	}
}

func TestNewSSHInstallViewConvertsTimes(t *testing.T) {
	row := sqlc.TargetSshInstall{ID: "ssi_1", Port: 22, CreatedAt: targetViewTS(targetViewTime)}
	v := newSSHInstallView(row)
	assert.Equal(t, int32(22), v.Port)
	assert.Nil(t, v.FinishedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.FinishedAt = targetViewTS(targetViewTime)
	v = newSSHInstallView(row)
	if assert.NotNil(t, v.FinishedAt) {
		assert.Equal(t, time.UTC, v.FinishedAt.Location())
	}
}

func TestNewSandboxTemplateViews(t *testing.T) {
	assert.Equal(t, []SandboxTemplateView{}, newSandboxTemplateViews(nil))
	vs := newSandboxTemplateViews([]sqlc.SandboxTemplate{{Name: "base", CpuCount: 2, MemoryMb: 4096, UpdatedAt: targetViewTS(targetViewTime)}})
	if assert.Len(t, vs, 1) {
		assert.Equal(t, int32(2), vs[0].CPUCount)
		assert.Equal(t, int32(4096), vs[0].MemoryMB)
		assert.Equal(t, time.UTC, vs[0].UpdatedAt.Location())
	}
}
