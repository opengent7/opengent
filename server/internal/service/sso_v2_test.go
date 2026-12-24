package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type allowAllLimiter struct{}

func (allowAllLimiter) Allow(string) (bool, time.Duration) { return true, 0 }

func newTestSSOV2Service(q *sqlc.Queries, now time.Time) *SSOService {
	signer, err := auth.NewTokenSigner([]byte("0123456789abcdef0123456789abcdef"), 15*time.Minute, fixedClock(now))
	if err != nil {
		panic(err)
	}
	st := authTestStore{instanceErrorStore{q: q}}
	aud := audit.NewRecorder(fixedClock(now))
	authSvc := &AuthService{
		store:   st,
		signer:  signer,
		audit:   aud,
		clock:   fixedClock(now),
		limiter: allowAllLimiter{},
		cfg:     AuthConfig{RefreshTokenTTL: 24 * time.Hour},
	}
	svc := &SSOService{
		store:     st,
		auth:      authSvc,
		audit:     aud,
		clock:     fixedClock(now),
		limiter:   allowAllLimiter{},
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		publicURL: "https://opengent.example.com",
		flowV2:    true,
	}
	return svc
}

func TestSSOAuthorizeV2RedirectsWithoutInitiatorNonce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	svc := newTestSSOV2Service(sqlc.New(mockQueryDB{}), now)
	res, err := svc.Authorize(context.Background(), "acme", "/projects", "", "Mozilla/5.0")
	if err != nil {
		t.Fatalf("Authorize() err = %v", err)
	}
	if res.BindingCookie != "" {
		t.Fatalf("expected no binding cookie on redirect to initiator page")
	}
	u, err := url.Parse(res.Location)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/admin/login" || u.Query().Get("sso_tenant") != "acme" || u.Query().Get("return_to") != "/projects" {
		t.Fatalf("unexpected redirect location: %s", res.Location)
	}
}

func TestSSOFailureAuditUsesVerifiedScopeOnly(t *testing.T) {
	for _, verified := range []string{"", "tnt_verified"} {
		calls := 0
		db := mockQueryDB{exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			calls++
			id := args[1].(pgtype.Text)
			if !strings.Contains(query, "-- name: InsertAuditLog ") || id.Valid != (verified != "") || id.String != verified ||
				args[3] != "anonymous" || args[4] != "" || args[9] != verified || args[11] != audit.ResultFailure {
				t.Fatal("failure audit attributed to an unverified tenant or actor")
			}
			var params map[string]string
			if err := json.Unmarshal(args[10].([]byte), &params); err != nil || len(params) != 2 ||
				params["stage"] != "callback" || params["reason"] != "exchange_failed" {
				t.Fatal("failure audit must contain only the stage and controlled reason")
			}
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		}}
		svc := newTestSSOV2Service(sqlc.New(db), time.Now())
		var log strings.Builder
		svc.logger = slog.New(slog.NewJSONHandler(&log, nil))
		ctx := tenant.With(t.Context(), tenant.Scope{TenantID: "tnt_request", Role: authz.TenantAdmin})
		svc.recordSSOFailure(ctx, verified, actionSSO, "callback", ssoErr("exchange_failed", errors.New("external response")))
		if verified == "" {
			var event map[string]string
			if err := json.Unmarshal([]byte(log.String()), &event); err != nil || calls != 0 ||
				event["stage"] != "callback" || event["reason"] != "exchange_failed" || event["action"] != actionSSO ||
				strings.Contains(log.String(), "external response") || strings.Contains(log.String(), "tnt_request") {
				t.Fatal("unmatched state must produce a sanitized anonymous log only")
			}
		} else if calls != 1 || log.Len() != 0 {
			t.Fatal("expected a single independent failure audit")
		}
	}
}

func TestSSOCompletionReplayAnonymousLog(t *testing.T) {
	db := mockQueryDB{queryRow: func(query string, _ ...any) pgx.Row {
		return funcRow{scan: func(dest ...any) error {
			switch {
			case strings.Contains(query, "-- name: GetTenantBySlug "):
				*dest[0].(*string) = "tnt_unverified"
				return nil
			case strings.Contains(query, "-- name: LockOIDCCompletion "):
				return pgx.ErrNoRows
			default:
				t.Fatalf("unexpected query: %s", query)
				return nil
			}
		}}
	}}
	svc := newTestSSOV2Service(sqlc.New(db), time.Now())
	var log strings.Builder
	svc.logger = slog.New(slog.NewJSONHandler(&log, nil))
	_, err := svc.CompleteLogin(t.Context(), "unverified.replay-marker", "binding-marker")
	if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
		t.Fatal("replayed completion must be rejected")
	}
	var event map[string]string
	if err := json.Unmarshal([]byte(log.String()), &event); err != nil || event["action"] != actionSSO ||
		event["stage"] != "complete" || event["reason"] != string(errs.CodeUnauthenticated) ||
		strings.Contains(log.String(), "unverified") || strings.Contains(log.String(), "marker") {
		t.Fatal("expected anonymous replay log without slug, tenant or credentials")
	}
}

func TestSSOCompleteLoginV2BindingExpiryAndBoundFlow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	bindingCookie := "browser-binding-secret-1"
	bindingHash := auth.HashToken(bindingCookie)
	code := "acme.completion-secret-1"
	groupsJSON, _ := json.Marshal([]string{"eng"})
	mappingsJSON, _ := json.Marshal([]domain.RoleMapping{{Group: "eng", Role: authz.Member}})

	run := func(t *testing.T, opts struct {
		cookie       string
		expiresAt    time.Time
		memberExists bool
		memberRole   string
		adminCount   int64
	},
	) (result *OIDCVerificationResult, deleted bool, updatedRole string, err error) {
		t.Helper()
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetTenantBySlug "), strings.Contains(query, "-- name: GetSSOTenantForShare "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = "Acme"
						*dest[2].(*string) = "acme"
						*dest[3].(*string) = domain.TenantActive
						return nil
					}}
				case strings.Contains(query, "-- name: LockOIDCCompletion "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "state_hash_1"
						*dest[1].(*string) = "tnt_1"
						*dest[4].(*string) = "/projects"
						*dest[5].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: opts.expiresAt, Valid: true}
						*dest[8].(*string) = "pending_completion"
						*dest[9].(*int16) = 2
						*dest[10].(*pgtype.Text) = pgtype.Text{String: bindingHash, Valid: true}
						*dest[11].(*pgtype.Text) = pgtype.Text{String: "nonce-1", Valid: true}
						*dest[12].(*pgtype.Text) = pgtype.Text{String: auth.HashToken(code), Valid: true}
						*dest[13].(*pgtype.Text) = pgtype.Text{String: "usr_1", Valid: true}
						*dest[14].(*pgtype.Text) = pgtype.Text{String: "bound", Valid: true}
						*dest[15].(*pgtype.Text) = pgtype.Text{String: "https://idp.example.com", Valid: true}
						*dest[16].(*pgtype.Text) = pgtype.Text{String: "sub_1", Valid: true}
						*dest[20].(*[]byte) = groupsJSON
						*dest[21].(*string) = "revision-1"
						return nil
					}}
				case strings.Contains(query, "-- name: GetSSOProviderForShare "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "sso_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "https://idp.example.com"
						*dest[3].(*string) = "client_1"
						*dest[6].(*string) = "groups"
						*dest[7].(*[]byte) = mappingsJSON
						*dest[9].(*bool) = true
						*dest[12].(*string) = ssoProtocolOIDC
						*dest[15].(*string) = "revision-1"
						return nil
					}}
				case strings.Contains(query, "-- name: GetSSOMembershipForUpdate "):
					if !opts.memberExists {
						return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = "usr_1"
						*dest[2].(*string) = opts.memberRole
						*dest[3].(*string) = "active"
						return nil
					}}
				case strings.Contains(query, "-- name: GetSSOIdentityForShare "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = "https://idp.example.com"
						*dest[2].(*string) = "sub_1"
						*dest[3].(*string) = "usr_1"
						return nil
					}}
				case strings.Contains(query, "-- name: GetSSOUserForUpdate "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "usr_1"
						*dest[1].(*string) = "alice@acme.test"
						*dest[2].(*string) = "Alice"
						*dest[4].(*string) = "active"
						*dest[5].(*bool) = false
						*dest[18].(*string) = "human"
						return nil
					}}
				case strings.Contains(query, "-- name: CountActiveTenantAdmins "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*int64) = opts.adminCount
						return nil
					}}
				case strings.Contains(query, "-- name: CreateAuthSession "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_new"
						return nil
					}}
				default:
					t.Fatalf("unexpected queryRow: %s", query)
					return nil
				}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: DeleteOIDCLoginStateByHash "):
					deleted = true
				case strings.Contains(query, "-- name: UpdateMembership "):
					if len(args) >= 3 {
						if role, ok := args[2].(string); ok {
							updatedRole = role
						}
					}
				}
				return pgconn.NewCommandTag("OK"), nil
			},
		})
		svc := newTestSSOV2Service(q, now)
		result, err = svc.CompleteLogin(context.Background(), code, opts.cookie)
		return
	}

	t.Run("wrong binding rejects without deleting completion row", func(t *testing.T) {
		_, deleted, _, err := run(t, struct {
			cookie       string
			expiresAt    time.Time
			memberExists bool
			memberRole   string
			adminCount   int64
		}{cookie: "wrong-cookie", expiresAt: now.Add(time.Minute), memberExists: true, memberRole: authz.Member})
		if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("err = %v, want UNAUTHENTICATED", err)
		}
		if deleted {
			t.Fatal("wrong browser binding must NOT delete completion row")
		}
	})

	t.Run("expired completion row rejects and deletes row", func(t *testing.T) {
		_, deleted, _, err := run(t, struct {
			cookie       string
			expiresAt    time.Time
			memberExists bool
			memberRole   string
			adminCount   int64
		}{cookie: bindingCookie, expiresAt: now.Add(-time.Second), memberExists: true, memberRole: authz.Member})
		if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("err = %v, want UNAUTHENTICATED", err)
		}
		if !deleted {
			t.Fatal("expired completion row must be deleted")
		}
	})

	t.Run("missing member rejects without creating membership and deletes row", func(t *testing.T) {
		_, deleted, _, err := run(t, struct {
			cookie       string
			expiresAt    time.Time
			memberExists bool
			memberRole   string
			adminCount   int64
		}{cookie: bindingCookie, expiresAt: now.Add(time.Minute), memberExists: false})
		if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("err = %v, want UNAUTHENTICATED", err)
		}
		if !deleted {
			t.Fatal("invalid bound state should be cleaned up")
		}
	})

	t.Run("bound completion downgrades role when other tenant admins remain", func(t *testing.T) {
		res, deleted, updatedRole, err := run(t, struct {
			cookie       string
			expiresAt    time.Time
			memberExists bool
			memberRole   string
			adminCount   int64
		}{cookie: bindingCookie, expiresAt: now.Add(time.Minute), memberExists: true, memberRole: authz.TenantAdmin, adminCount: 2})
		if err != nil {
			t.Fatalf("CompleteLogin() err = %v", err)
		}
		if !deleted || updatedRole != authz.Member || res.Tokens == nil || res.ReturnTo != "/projects" {
			t.Fatalf("unexpected result: deleted=%v updatedRole=%q res=%+v", deleted, updatedRole, res)
		}
	})

	t.Run("bound completion preserves last tenant admin", func(t *testing.T) {
		res, deleted, updatedRole, err := run(t, struct {
			cookie       string
			expiresAt    time.Time
			memberExists bool
			memberRole   string
			adminCount   int64
		}{cookie: bindingCookie, expiresAt: now.Add(time.Minute), memberExists: true, memberRole: authz.TenantAdmin, adminCount: 1})
		if err != nil {
			t.Fatalf("CompleteLogin() err = %v", err)
		}
		if !deleted || updatedRole != "" || res.Tokens == nil {
			t.Fatalf("last admin should not be demoted: deleted=%v updatedRole=%q", deleted, updatedRole)
		}
	})
}

func TestSSOVerifyEmailV2WrongBindingDoesNotConsumeToken(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	var consumed bool
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetOIDCVerification "), strings.Contains(query, "-- name: LockOIDCVerification "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "tok_hash"
					*dest[1].(*string) = "tnt_1"
					*dest[2].(*string) = "https://idp.example.com"
					*dest[3].(*string) = "sub_1"
					*dest[4].(*string) = "alice@acme.test"
					*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Minute), Valid: true}
					*dest[11].(*int16) = 2
					*dest[12].(*pgtype.Text) = pgtype.Text{String: auth.HashToken("expected-binding"), Valid: true}
					*dest[13].(*pgtype.Text) = pgtype.Text{String: "nonce-123", Valid: true}
					return nil
				}}
			case strings.Contains(query, "-- name: ConsumeOIDCVerification "):
				consumed = true
				t.Fatal("VerifyEmail must NOT consume token when v2 browser binding mismatches")
				return nil
			default:
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			}
		},
	})
	svc := newTestSSOV2Service(q, now)
	_, err := svc.VerifyEmail(context.Background(), "ogv_token_1", "wrong-binding")
	if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
		t.Fatalf("VerifyEmail() err = %v, want UNAUTHENTICATED", err)
	}
	if consumed {
		t.Fatal("token must not be consumed on binding mismatch")
	}
}
