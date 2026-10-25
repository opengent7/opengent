package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capabilitySecretErrorDB struct {
	sqlc.DBTX
	err error
}

// QueryRow 模拟密钥查询失败，不需要连接真实数据库。
func (db capabilitySecretErrorDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return capabilitySecretErrorRow{err: db.err}
}

type capabilitySecretErrorRow struct {
	err error
}

// Scan 将查询错误传递给生成的仓储方法。
func (r capabilitySecretErrorRow) Scan(...any) error { return r.err }

func TestCapabilityDeliveryValuesSecretLookupErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		skip bool
	}{
		{name: "deleted secret", err: pgx.ErrNoRows, skip: true},
		{name: "wrapped deleted secret", err: fmt.Errorf("lookup: %w", pgx.ErrNoRows), skip: true},
		{name: "database failure", err: errors.New("database unavailable")},
		{name: "canceled request", err: context.Canceled},
		{name: "expired request", err: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := delivery{
				q: sqlc.New(capabilitySecretErrorDB{err: tt.err}),
				inst: sqlc.AgentInstance{
					TenantID: "tnt_test", ProjectID: "prj_test",
				},
			}
			values, err := d.values(t.Context(), []domain.MCPValue{
				{Name: "API_TOKEN", SecretID: "sec_test"},
			})
			if tt.skip {
				require.NoError(t, err)
				require.Empty(t, values)
				require.Equal(t, []string{"sec_test"}, d.skipped)
				return
			}
			require.ErrorIs(t, err, tt.err)
			require.Nil(t, values)
			require.Empty(t, d.skipped)
		})
	}
}
