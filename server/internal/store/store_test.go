package store

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionParseErrorsHideCredentials(t *testing.T) {
	for _, tc := range []struct {
		name             string
		connectionString string
	}{
		{name: "unterminated password", connectionString: "host=localhost password='test secret_tail"},
		{name: "invalid pool option", connectionString: "postgres://user:secret_tail@localhost/db?pool_max_conns=invalid"}, //nolint:gosec // 脱敏回归测试的虚构密码，解析失败前不会发起连接。
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := Open(ctx, tc.connectionString, 1, "")
			require.Nil(t, store)
			require.EqualError(t, err, "parse database url: invalid connection string")
		})
	}
	err := Migrate(context.Background(), "host=localhost password='test secret_tail", slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.EqualError(t, err, "parse database url: invalid connection string")
}

func TestParsePGLockTimeoutMS(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{"0", 0},
		{"", 0},
		{"80ms", 80},
		{"5s", 5_000},
		{"2min", 120_000},
		{"1h", 3_600_000},
		{"1d", 86_400_000},
		{"250", 250},
		{"-1ms", 0},
		{"invalid", 0},
	} {
		require.Equal(t, tc.want, ParsePGLockTimeoutMS(tc.raw), "raw=%q", tc.raw)
	}
}
