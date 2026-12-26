package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestReplaceDatabase(t *testing.T) {
	tests := []struct {
		name    string
		rawURL  string
		dbName  string
		wantDB  string
		wantSub string
		wantErr bool
	}{
		{
			name:    "postgres uri with query",
			rawURL:  "postgres://opengent:opengent@127.0.0.1:54321/opengent?sslmode=disable",
			dbName:  "og_t_abc_1",
			wantDB:  "og_t_abc_1",
			wantSub: "/og_t_abc_1?sslmode=disable",
		},
		{
			name:    "postgresql ipv6 uri with encoded password",
			rawURL:  "postgresql://user:p%40ss@[::1]:5432/olddb?sslmode=require&connect_timeout=5",
			dbName:  "og_t_abc_2",
			wantDB:  "og_t_abc_2",
			wantSub: "p%40ss@[::1]:5432/og_t_abc_2?sslmode=require&connect_timeout=5",
		},
		{
			name:    "uri without path",
			rawURL:  "postgres://opengent:opengent@localhost:5432",
			dbName:  "og_t_abc_3",
			wantDB:  "og_t_abc_3",
			wantSub: "localhost:5432/og_t_abc_3",
		},
		{
			name:   "libpq key-value dsn",
			rawURL: "host=127.0.0.1 port=5432 user=opengent password=opengent dbname=olddb sslmode=disable",
			dbName: "og_t_abc_4",
			wantDB: "og_t_abc_4",
		},
		{
			name:    "invalid db name rejected",
			rawURL:  "postgres://opengent:opengent@127.0.0.1:5432/opengent",
			dbName:  "bad-name;DROP",
			wantErr: true,
		},
		{
			name:    "empty db name rejected",
			rawURL:  "postgres://opengent:opengent@127.0.0.1:5432/opengent",
			dbName:  "",
			wantErr: true,
		},
		{
			name:    "missing host rejected",
			rawURL:  "postgres:///opengent",
			dbName:  "og_t_abc_5",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := replaceDatabase(tc.rawURL, tc.dbName)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantSub != "" {
				require.Contains(t, got, tc.wantSub)
			}
			cfg, err := pgx.ParseConfig(got)
			require.NoError(t, err)
			require.Equal(t, tc.wantDB, cfg.Database)
		})
	}
}
