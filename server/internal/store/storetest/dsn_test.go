package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestReplaceDatabase(t *testing.T) {
	tests := []struct {
		name      string
		rawURL    string
		dbName    string
		wantDB    string
		wantHost  string
		wantSub   string
		wantNoSub string
		wantErr   bool
	}{
		{
			name:     "postgres uri with query",
			rawURL:   "postgres://opengent:opengent@127.0.0.1:54321/opengent?sslmode=disable",
			dbName:   "og_t_abc_1",
			wantDB:   "og_t_abc_1",
			wantHost: "127.0.0.1",
			wantSub:  "/og_t_abc_1?sslmode=disable",
		},
		{
			name:      "uri query dbname override stripped",
			rawURL:    "postgres://opengent:opengent@localhost:5432/admin?dbname=admin&sslmode=disable",
			dbName:    "og_t_abc_2",
			wantDB:    "og_t_abc_2",
			wantHost:  "localhost",
			wantSub:   "sslmode=disable",
			wantNoSub: "dbname=",
		},
		{
			name:      "uri query database override stripped",
			rawURL:    "postgres://opengent:opengent@localhost:5432/admin?database=admin&connect_timeout=5",
			dbName:    "og_t_abc_3",
			wantDB:    "og_t_abc_3",
			wantHost:  "localhost",
			wantSub:   "connect_timeout=5",
			wantNoSub: "database=",
		},
		{
			name:      "uri query percent-encoded dbname override stripped",
			rawURL:    "postgres://opengent:opengent@localhost:5432/admin?%64bname=admin&sslmode=disable",
			dbName:    "og_t_abc_4",
			wantDB:    "og_t_abc_4",
			wantHost:  "localhost",
			wantSub:   "sslmode=disable",
			wantNoSub: "dbname=",
		},
		{
			name:      "uri query uppercase DBNAME and DATABASE stripped",
			rawURL:    "postgres://opengent:opengent@localhost:5432/admin?DBNAME=admin&DATABASE=other&sslmode=disable",
			dbName:    "og_t_abc_5",
			wantDB:    "og_t_abc_5",
			wantHost:  "localhost",
			wantSub:   "sslmode=disable",
			wantNoSub: "admin",
		},
		{
			name:     "hostless uri with host query param",
			rawURL:   "postgres:///admin?host=localhost&sslmode=disable",
			dbName:   "og_t_abc_6",
			wantDB:   "og_t_abc_6",
			wantHost: "localhost",
			wantSub:  "host=localhost",
		},
		{
			name:     "postgresql ipv6 uri with encoded password",
			rawURL:   "postgresql://user:p%40ss@[::1]:5432/olddb?sslmode=require&connect_timeout=5",
			dbName:   "og_t_abc_7",
			wantDB:   "og_t_abc_7",
			wantHost: "::1",
			wantSub:  "[::1]:5432/og_t_abc_7?",
		},
		{
			name:     "uri without path",
			rawURL:   "postgres://opengent:opengent@localhost:5432",
			dbName:   "og_t_abc_8",
			wantDB:   "og_t_abc_8",
			wantHost: "localhost",
			wantSub:  "localhost:5432/og_t_abc_8",
		},
		{
			name:      "libpq key-value dsn with dbname",
			rawURL:    "host=127.0.0.1 port=5432 user=opengent password=opengent dbname=olddb sslmode=disable",
			dbName:    "og_t_abc_9",
			wantDB:    "og_t_abc_9",
			wantHost:  "127.0.0.1",
			wantNoSub: "olddb",
		},
		{
			name:      "libpq key-value dsn with database and quoted password",
			rawURL:    "host=127.0.0.1 port=5432 user=opengent password='a\\'b c' database='old db' sslmode=require",
			dbName:    "og_t_abc_10",
			wantDB:    "og_t_abc_10",
			wantHost:  "127.0.0.1",
			wantNoSub: "old db",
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
			name:    "empty raw url rejected",
			rawURL:  "   ",
			dbName:  "og_t_abc_11",
			wantErr: true,
		},
		{
			name:    "malformed query escape rejected",
			rawURL:  "postgres://opengent:opengent@127.0.0.1:5432/opengent?%ZZ=1",
			dbName:  "og_t_abc_12",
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
			if tc.wantNoSub != "" {
				require.NotContains(t, got, tc.wantNoSub)
			}
			cfg, err := pgx.ParseConfig(got)
			require.NoError(t, err)
			require.Equal(t, tc.wantDB, cfg.Database)
			if tc.wantHost != "" {
				require.Equal(t, tc.wantHost, cfg.Host)
			}
		})
	}
}

func TestReplaceCredentials(t *testing.T) {
	tests := []struct {
		name     string
		rawURL   string
		user     string
		password string
		wantHost string
		wantDB   string
		wantTLS  bool
		wantErr  bool
	}{
		{
			name:     "ipv6 uri preserves tls and query params",
			rawURL:   "postgres://admin:old@[::1]:5433/og_t_1?sslmode=require&connect_timeout=5",
			user:     "og_nobypass_1",
			password: "s@cret/pass",
			wantHost: "::1",
			wantDB:   "og_t_1",
			wantTLS:  true,
		},
		{
			name:     "uri query user and password overrides stripped",
			rawURL:   "postgres://admin:old@localhost:5432/og_t_2?user=admin&password=old&sslmode=disable",
			user:     "og_nobypass_2",
			password: "secret",
			wantHost: "localhost",
			wantDB:   "og_t_2",
		},
		{
			name:     "hostless uri preserves host query param",
			rawURL:   "postgres:///og_t_3?host=localhost&sslmode=disable",
			user:     "og_nobypass_3",
			password: "secret",
			wantHost: "localhost",
			wantDB:   "og_t_3",
		},
		{
			name:     "libpq key-value preserves ipv6 and tls",
			rawURL:   "host=::1 port=5432 user=admin password=old dbname=og_t_4 sslmode=require",
			user:     "og_nobypass_4",
			password: "p'w\\ 1",
			wantHost: "::1",
			wantDB:   "og_t_4",
			wantTLS:  true,
		},
		{
			name:     "empty user rejected",
			rawURL:   "postgres://admin:old@localhost:5432/og_t_5",
			user:     "",
			password: "secret",
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReplaceCredentials(tc.rawURL, tc.user, tc.password)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			cfg, err := pgx.ParseConfig(got)
			require.NoError(t, err)
			require.Equal(t, tc.user, cfg.User)
			require.Equal(t, tc.password, cfg.Password)
			require.Equal(t, tc.wantHost, cfg.Host)
			require.Equal(t, tc.wantDB, cfg.Database)
			if tc.wantTLS {
				require.NotNil(t, cfg.TLSConfig)
			}
		})
	}
}

func TestReplaceHostPort(t *testing.T) {
	tests := []struct {
		name     string
		rawURL   string
		hostPort string
		wantHost string
		wantPort uint16
		wantDB   string
		wantUser string
		wantPass string
		wantTLS  bool
		wantErr  bool
	}{
		{
			name:     "uri host replaced preserving creds db and tls",
			rawURL:   "postgres://opengent:pw@[::1]:5432/og_t_1?sslmode=require",
			hostPort: "127.0.0.1:45678",
			wantHost: "127.0.0.1",
			wantPort: 45678,
			wantDB:   "og_t_1",
			wantUser: "opengent",
			wantPass: "pw",
			wantTLS:  true,
		},
		{
			name:     "hostless uri with host and port query overrides stripped",
			rawURL:   "postgres://opengent:pw@/og_t_2?host=db.internal&hostaddr=10.0.0.1&port=5439&sslmode=disable",
			hostPort: "127.0.0.1:45679",
			wantHost: "127.0.0.1",
			wantPort: 45679,
			wantDB:   "og_t_2",
			wantUser: "opengent",
			wantPass: "pw",
		},
		{
			name:     "libpq key-value dsn rewritten cleanly",
			rawURL:   "host=db.internal hostaddr=10.0.0.2 port=5432 user=opengent password='secret pw' dbname=og_t_3 sslmode=require",
			hostPort: "127.0.0.1:45680",
			wantHost: "127.0.0.1",
			wantPort: 45680,
			wantDB:   "og_t_3",
			wantUser: "opengent",
			wantPass: "secret pw",
			wantTLS:  true,
		},
		{
			name:     "ipv6 proxy target supported",
			rawURL:   "host=127.0.0.1 port=5432 user=opengent password=pw dbname=og_t_4 sslmode=disable",
			hostPort: "[::1]:45681",
			wantHost: "::1",
			wantPort: 45681,
			wantDB:   "og_t_4",
			wantUser: "opengent",
			wantPass: "pw",
		},
		{
			name:     "invalid hostPort rejected",
			rawURL:   "postgres://opengent:pw@localhost:5432/og_t_5",
			hostPort: "not-a-host-port",
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReplaceHostPort(tc.rawURL, tc.hostPort)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			cfg, err := pgx.ParseConfig(got)
			require.NoError(t, err)
			require.Equal(t, tc.wantHost, cfg.Host)
			require.Equal(t, tc.wantPort, cfg.Port)
			require.Equal(t, tc.wantDB, cfg.Database)
			require.Equal(t, tc.wantUser, cfg.User)
			require.Equal(t, tc.wantPass, cfg.Password)
			if tc.wantTLS {
				require.NotNil(t, cfg.TLSConfig)
			}
		})
	}
}
