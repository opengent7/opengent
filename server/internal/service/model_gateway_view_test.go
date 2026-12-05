package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var gatewayViewTime = time.Date(2026, 11, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))

func gatewayViewTS(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func TestNewGatewayProviderConvertsNullableColumns(t *testing.T) {
	row := sqlc.ModelGatewayProvider{
		ID: "mgp_1", TenantID: "tnt_1", Name: "conn", InferenceSecretID: pgtype.Text{String: "sec_1", Valid: true},
		ManagementBackendKey: "backend-key", CreatedAt: gatewayViewTS(gatewayViewTime), UpdatedAt: gatewayViewTS(gatewayViewTime),
	}
	v := newGatewayProvider(row, "abcd", "")
	assert.Equal(t, gatewayViewTime.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())
	assert.Equal(t, "abcd", v.InferenceKeyLast4)
	assert.Nil(t, v.LastSyncedAt)
	assert.Nil(t, v.ManagementCheckedAt)
	assert.Nil(t, v.DedicatedAttestedAt)
	assert.Empty(t, v.DedicatedAttestedBy)

	row.LastSyncedAt = gatewayViewTS(gatewayViewTime.Add(time.Minute))
	row.DedicatedAttestedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.DedicatedAttestedAt = gatewayViewTS(gatewayViewTime)
	v = newGatewayProvider(row, "", "")
	if assert.NotNil(t, v.LastSyncedAt) {
		assert.Equal(t, time.UTC, v.LastSyncedAt.Location())
		assert.Equal(t, gatewayViewTime.Add(time.Minute).UTC(), *v.LastSyncedAt)
	}
	assert.Equal(t, "usr_1", v.DedicatedAttestedBy)
	assert.NotNil(t, v.DedicatedAttestedAt)
}

func TestNewGatewayAccountLimits(t *testing.T) {
	row := sqlc.ModelGatewayAccount{ID: "mga_1", MaxRpm: pgtype.Int4{Int32: 60, Valid: true}, CreatedAt: gatewayViewTS(gatewayViewTime)}
	v := newGatewayAccount(row, "wxyz")
	assert.Nil(t, v.Limits.MaxConcurrency)
	if assert.NotNil(t, v.Limits.MaxRPM) {
		assert.Equal(t, int32(60), *v.Limits.MaxRPM)
	}
	assert.Nil(t, v.ObservedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, "wxyz", v.CredentialLast4)
}

func TestNewCatalogEntryView(t *testing.T) {
	row := sqlc.ModelCatalogEntry{
		ID: "mce_1", Enabled: true, DisabledReason: "missing_upstream", DisabledAt: gatewayViewTS(gatewayViewTime),
		CreatedAt: gatewayViewTS(gatewayViewTime), UpdatedAt: gatewayViewTS(gatewayViewTime),
	}
	v := newCatalogEntryView(row)
	assert.Nil(t, v.ContextTokens)
	assert.Nil(t, v.Price)
	// 已重新启用的条目不再给出停用原因。
	assert.Empty(t, v.DisabledReason)
	assert.Nil(t, v.DisabledAt)

	row.Enabled = false
	row.ContextTokens = pgtype.Int4{Int32: 200000, Valid: true}
	row.PriceSnapshot = []byte(`{"currency":"USD","input_per_mtok":"3","output_per_mtok":"15"}`)
	v = newCatalogEntryView(row)
	assert.Equal(t, "missing_upstream", v.DisabledReason)
	if assert.NotNil(t, v.DisabledAt) {
		assert.Equal(t, time.UTC, v.DisabledAt.Location())
	}
	if assert.NotNil(t, v.ContextTokens) {
		assert.Equal(t, int64(200000), *v.ContextTokens)
	}
	if assert.NotNil(t, v.Price) {
		assert.Equal(t, "USD", v.Price.Currency)
		assert.Equal(t, "15", v.Price.OutputPerMTok)
	}

	row.PriceSnapshot = []byte(`not json`)
	assert.Nil(t, newCatalogEntryView(row).Price)
}

func TestNewGatewayOperationView(t *testing.T) {
	row := sqlc.ModelGatewayOperation{ID: "op_1", Warnings: []string{"w"}, CreatedAt: gatewayViewTS(gatewayViewTime)}
	v := newGatewayOperationView(row)
	assert.Nil(t, v.StartedAt)
	assert.Nil(t, v.FinishedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	row.StartedAt = gatewayViewTS(gatewayViewTime)
	if s := newGatewayOperationView(row).StartedAt; assert.NotNil(t, s) {
		assert.Equal(t, time.UTC, s.Location())
	}
}

func TestNewModelProviderLastTest(t *testing.T) {
	row := sqlc.ModelProvider{ID: "mdp_1", ApiKeyEnc: []byte("enc"), CreatedAt: gatewayViewTS(gatewayViewTime)}
	v := newModelProvider(row, []domain.ProviderModel{{Slug: "m"}}, "1234")
	assert.Nil(t, v.LastTest)
	assert.Empty(t, v.SecretID)

	row.SecretID = pgtype.Text{String: "sec_1", Valid: true}
	row.LastTestedAt = gatewayViewTS(gatewayViewTime)
	row.LastTestOk = pgtype.Bool{Bool: false, Valid: true}
	row.LastTestErrorClass = "auth"
	v = newModelProvider(row, nil, "")
	assert.Equal(t, "sec_1", v.SecretID)
	if assert.NotNil(t, v.LastTest) {
		assert.False(t, v.LastTest.OK)
		assert.Equal(t, "auth", v.LastTest.ErrorClass)
		assert.Equal(t, time.UTC, v.LastTest.CheckedAt.Location())
	}
}

func TestNewRouteGroupPublished(t *testing.T) {
	row := sqlc.ModelRouteGroup{ID: "mrg_1", CreatedAt: gatewayViewTS(gatewayViewTime), PublishedAt: gatewayViewTS(gatewayViewTime)}
	v := newRouteGroup(row, nil)
	// 没有发布版本时不给出发布时间。
	assert.Empty(t, v.PublishedRevisionID)
	assert.Nil(t, v.PublishedAt)

	row.PublishedRevisionID = pgtype.Text{String: "mrr_1", Valid: true}
	v = newRouteGroup(row, nil)
	assert.Equal(t, "mrr_1", v.PublishedRevisionID)
	if assert.NotNil(t, v.PublishedAt) {
		assert.Equal(t, time.UTC, v.PublishedAt.Location())
	}

	rev := newRouteRevision(sqlc.ModelRouteRevision{ID: "mrr_1", PublishedAt: gatewayViewTS(gatewayViewTime)}, domain.RouteStrategySnapshot{Strategy: "order"}, nil)
	assert.Empty(t, rev.PublishedBy)
	assert.Equal(t, time.UTC, rev.PublishedAt.Location())
}

func TestKeyViewConvertsNullableColumns(t *testing.T) {
	now := gatewayViewTime
	row := sqlc.ListModelVirtualKeysRow{ID: "mvk_1", ExpiresAt: gatewayViewTS(now.Add(time.Hour)), CreatedAt: gatewayViewTS(now)}
	v := keyView(row, now)
	assert.Equal(t, domain.VirtualKeyStatusAt(now.Add(time.Hour), false, now), v.Status)
	assert.Empty(t, v.InstanceID)
	assert.Empty(t, v.RevokedReason)
	assert.Nil(t, v.RevokedAt)
	assert.Nil(t, v.LastUsedAt)
	assert.Equal(t, time.UTC, v.ExpiresAt.Location())

	row.InstanceID = pgtype.Text{String: "ins_1", Valid: true}
	row.RevokedAt = gatewayViewTS(now)
	row.RevokedReason = pgtype.Text{String: "user", Valid: true}
	v = keyView(row, now)
	assert.Equal(t, "ins_1", v.InstanceID)
	assert.Equal(t, "user", v.RevokedReason)
	if assert.NotNil(t, v.RevokedAt) {
		assert.Equal(t, time.UTC, v.RevokedAt.Location())
	}
}
