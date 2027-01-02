package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type authTestStore struct {
	instanceErrorStore
}

func (s authTestStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func (s authTestStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

func (s authTestStore) Queries() *sqlc.Queries {
	return s.q
}

func TestRefreshAndLogoutExpectedSIDMismatch(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	rt, _, err := auth.NewRefreshToken()
	if err != nil {
		t.Fatal(err)
	}

	makeDB := func(revoked *bool) mockQueryDB {
		return mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetAuthSessionFamilyByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_family_B"
						return nil
					}}
				case strings.Contains(query, "-- name: LockAuthSessionFamilyByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_family_B"
						return nil
					}}
				case strings.Contains(query, "-- name: GetAuthSessionByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_1"
						*dest[1].(*string) = "usr_B"
						*dest[2].(*string) = auth.HashToken(rt)
						*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
						*dest[11].(*string) = "ses_family_B"
						return nil
					}}
				case strings.Contains(query, "-- name: GetAuthSessionWithUserByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_1"
						*dest[1].(*string) = "usr_B"
						*dest[2].(*string) = auth.HashToken(rt)
						*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
						*dest[11].(*string) = "ses_family_B"
						*dest[12].(*string) = "usr_B"
						*dest[16].(*string) = "active"
						return nil
					}}
				}
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: LockAuthSessionFamily ") {
					return pgconn.NewCommandTag("SELECT 1"), nil
				}
				*revoked = true
				t.Fatalf("expected no mutation on SESSION_CHANGED, got: %s", query)
				return pgconn.NewCommandTag(""), nil
			},
		}
	}

	t.Run("refresh returns 409 SESSION_CHANGED without rotating or revoking", func(t *testing.T) {
		var mutated bool
		svc := &AuthService{store: authTestStore{instanceErrorStore{q: sqlc.New(makeDB(&mutated))}}, clock: fixedClock(now)}
		_, err := svc.Refresh(context.Background(), rt, "ses_family_A")
		if err == nil || errs.From(err).Code != errs.CodeSessionChanged {
			t.Fatalf("Refresh() err = %v, want SESSION_CHANGED", err)
		}
		if mutated {
			t.Fatal("expected zero session mutations on SESSION_CHANGED")
		}
	})

	t.Run("logout returns 409 SESSION_CHANGED without revoking new family", func(t *testing.T) {
		var mutated bool
		svc := &AuthService{store: authTestStore{instanceErrorStore{q: sqlc.New(makeDB(&mutated))}}, clock: fixedClock(now)}
		err := svc.Logout(context.Background(), rt, "ses_family_A")
		if err == nil || errs.From(err).Code != errs.CodeSessionChanged {
			t.Fatalf("Logout() err = %v, want SESSION_CHANGED", err)
		}
		if mutated {
			t.Fatal("expected zero revocations on SESSION_CHANGED")
		}
	})

	t.Run("logout returns 409 SESSION_CHANGED when bearer session family mismatches refresh cookie", func(t *testing.T) {
		var mutated bool
		svc := &AuthService{store: authTestStore{instanceErrorStore{q: sqlc.New(makeDB(&mutated))}}, clock: fixedClock(now)}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_A", SessionID: "ses_family_A"})
		err := svc.Logout(ctx, rt, "")
		if err == nil || errs.From(err).Code != errs.CodeSessionChanged {
			t.Fatalf("Logout() with mismatched bearer/cookie err = %v, want SESSION_CHANGED", err)
		}
		if mutated {
			t.Fatal("expected zero revocations on bearer/cookie mismatch")
		}
	})

	t.Run("replayed revoked refresh token with mismatched expected_sid still revokes family", func(t *testing.T) {
		var familyRevoked, reuseAudited bool
		db := mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockAuthSessionFamilyByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_family_B"
						return nil
					}}
				case strings.Contains(query, "-- name: GetAuthSessionWithUserByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_old"
						*dest[1].(*string) = "usr_B"
						*dest[2].(*string) = auth.HashToken(rt)
						*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
						*dest[8].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(-2 * time.Minute), Valid: true}
						*dest[11].(*string) = "ses_family_B"
						*dest[12].(*string) = "usr_B"
						*dest[16].(*string) = "active"
						return nil
					}}
				}
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockAuthSessionFamily "):
					return pgconn.NewCommandTag("SELECT 1"), nil
				case strings.Contains(query, "-- name: RevokeAuthSessionFamily "):
					familyRevoked = true
					return pgconn.NewCommandTag("UPDATE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					reuseAudited = true
					return pgconn.NewCommandTag("INSERT 0 1"), nil
				default:
					t.Fatalf("unexpected exec: %s", query)
					return pgconn.NewCommandTag(""), nil
				}
			},
		}
		svc := &AuthService{
			store: authTestStore{instanceErrorStore{q: sqlc.New(db)}},
			audit: audit.NewRecorder(fixedClock(now)),
			clock: fixedClock(now),
		}
		_, err := svc.Refresh(context.Background(), rt, "ses_family_attacker_mismatch")
		if err == nil || errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("Refresh() err = %v, want UNAUTHENTICATED", err)
		}
		if !familyRevoked {
			t.Fatal("expected RevokeAuthSessionFamily on replayed revoked refresh token even when expected_sid mismatches")
		}
		if !reuseAudited {
			t.Fatal("expected refreshTokenReuse audit log")
		}
	})
}

func TestRefreshWithoutTokenDoesNotOpenAuditTransaction(t *testing.T) {
	_, err := (&AuthService{}).Refresh(context.Background(), "", "")
	if errs.From(err).Code != errs.CodeUnauthenticated {
		t.Fatalf("Refresh() error = %v, want UNAUTHENTICATED", err)
	}
}

func TestRandomPasswordFromUsesUnbiasedSampling(t *testing.T) {
	entropy := append([]byte{0xff}, []byte{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11,
		12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23,
	}...)
	got, err := randomPasswordFrom(bytes.NewReader(entropy))
	if err != nil {
		t.Fatal(err)
	}
	const want = "abcdefghijkmnpqrstuvwxyz"
	if got != want || len(got) != 24 {
		t.Fatalf("randomPasswordFrom() = %q (%d), want %q", got, len(got), want)
	}
}

func TestRandomPasswordFromPropagatesEntropyFailure(t *testing.T) {
	want := errors.New("entropy unavailable")
	_, err := randomPasswordFrom(iotest.ErrReader(want))
	if !errors.Is(err, want) || !strings.Contains(err.Error(), "generate password") {
		t.Fatalf("randomPasswordFrom() error = %v", err)
	}
}

func TestRefreshRejectsLockedAccount(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	rt, _, err := auth.NewRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	var audited bool
	db := mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockAuthSessionFamilyByTokenHash "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ses_family_1"
					return nil
				}}
			case strings.Contains(query, "-- name: GetAuthSessionWithUserByTokenHash "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ses_1"
					*dest[1].(*string) = "usr_locked"
					*dest[2].(*string) = auth.HashToken(rt)
					*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
					*dest[11].(*string) = "ses_family_1"
					*dest[12].(*string) = "usr_locked"
					*dest[13].(*string) = "locked@example.com"
					*dest[16].(*string) = "active"
					*dest[27].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true}
					return nil
				}}
			default:
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: LockAuthSessionFamily ") {
				return pgconn.NewCommandTag("SELECT 1"), nil
			}
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				audited = true
				return pgconn.NewCommandTag("INSERT 0 1"), nil
			}
			t.Fatalf("locked refresh must not mutate sessions, got exec: %s", query)
			return pgconn.NewCommandTag(""), nil
		},
	}
	svc := &AuthService{
		store: authTestStore{instanceErrorStore{q: sqlc.New(db)}},
		audit: audit.NewRecorder(fixedClock(now)),
		clock: fixedClock(now),
	}
	_, err = svc.Refresh(context.Background(), rt, "")
	e := errs.From(err)
	if e.Code != errs.CodeAccountLocked {
		t.Fatalf("Refresh() on locked user = %v (code=%q), want ACCOUNT_LOCKED", err, e.Code)
	}
	if !audited {
		t.Fatal("expected refreshToken failure audit log for locked account")
	}
}

func TestBearerOnlyLogoutRevokesSessionFamily(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	t.Run("revokes session family from bearer identity", func(t *testing.T) {
		var revoked, audited bool
		db := mockQueryDB{
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockAuthSessionFamily "):
					return pgconn.NewCommandTag("SELECT 1"), nil
				case strings.Contains(query, "-- name: RevokeAuthSessionFamily "):
					revoked = true
					return pgconn.NewCommandTag("UPDATE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					audited = true
					return pgconn.NewCommandTag("INSERT 0 1"), nil
				default:
					t.Fatalf("unexpected exec: %s", query)
					return pgconn.NewCommandTag(""), nil
				}
			},
		}
		svc := &AuthService{
			store: authTestStore{instanceErrorStore{q: sqlc.New(db)}},
			audit: audit.NewRecorder(fixedClock(now)),
			clock: fixedClock(now),
		}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", SessionID: "ses_fam_1"})
		if err := svc.Logout(ctx, "", ""); err != nil {
			t.Fatalf("Logout() err = %v", err)
		}
		if !revoked || !audited {
			t.Fatalf("revoked=%v audited=%v, want both true", revoked, audited)
		}
	})

	t.Run("returns SESSION_CHANGED when expected_sid mismatches bearer session", func(t *testing.T) {
		svc := &AuthService{clock: fixedClock(now)}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", SessionID: "ses_fam_B"})
		if err := svc.Logout(ctx, "", "ses_fam_A"); errs.From(err).Code != errs.CodeSessionChanged {
			t.Fatalf("Logout() err = %v, want SESSION_CHANGED", err)
		}
	})

	t.Run("rejects API token identity without refresh token with UNAUTHENTICATED", func(t *testing.T) {
		svc := &AuthService{clock: fixedClock(now)}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", TokenID: "apt_1", SessionID: "ses_fam_1"})
		if err := svc.Logout(ctx, "", ""); errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("Logout() with API token err = %v, want UNAUTHENTICATED", err)
		}
	})

	t.Run("rejects empty logout with no refresh token and no session with UNAUTHENTICATED", func(t *testing.T) {
		svc := &AuthService{clock: fixedClock(now)}
		if err := svc.Logout(context.Background(), "", ""); errs.From(err).Code != errs.CodeUnauthenticated {
			t.Fatalf("empty Logout() err = %v, want UNAUTHENTICATED", err)
		}
	})
}

func TestAuthenticateRejectsLockedAccount(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	seed, err := auth.GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewTokenSigner(seed, 15*time.Minute, fixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	access, _, err := signer.Issue("usr_locked", "ses_fam_1")
	if err != nil {
		t.Fatal(err)
	}
	db := mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetActiveSessionUser ") {
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "usr_locked"
					*dest[1].(*string) = "locked@example.com"
					*dest[4].(*string) = "active"
					*dest[15].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(5 * time.Minute), Valid: true}
					return nil
				}}
			}
			t.Fatalf("unexpected queryRow: %s", query)
			return nil
		},
	}
	svc := &AuthService{
		store:  authTestStore{instanceErrorStore{q: sqlc.New(db)}},
		signer: signer,
		clock:  fixedClock(now),
	}
	_, err = svc.Authenticate(context.Background(), access)
	if errs.From(err).Code != errs.CodeAccountLocked {
		t.Fatalf("Authenticate() on locked user = %v, want ACCOUNT_LOCKED", err)
	}
}

func TestChangePasswordThrottleDoesNotTouchGlobalLock(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	hasher, err := auth.NewHasher(auth.Argon2Params{MemoryKiB: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32})
	if err != nil {
		t.Fatal(err)
	}
	pwHash, err := hasher.Hash("CorrectPassword-123!")
	if err != nil {
		t.Fatal(err)
	}
	var auditCount int
	db := mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetUser ") {
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "usr_1"
					*dest[1].(*string) = "u@example.com"
					*dest[3].(*pgtype.Text) = pgtype.Text{String: pwHash, Valid: true}
					*dest[4].(*string) = "active"
					return nil
				}}
			}
			t.Fatalf("unexpected queryRow (must not touch RecordLoginFailure): %s", query)
			return nil
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				auditCount++
				return pgconn.NewCommandTag("INSERT 0 1"), nil
			}
			t.Fatalf("unexpected exec (must not lock user row): %s", query)
			return pgconn.NewCommandTag(""), nil
		},
	}
	svc := NewAuthService(
		authTestStore{instanceErrorStore{q: sqlc.New(db)}},
		hasher,
		nil,
		ratelimit.NewMemory(100, time.Minute, fixedClock(now)),
		audit.NewRecorder(fixedClock(now)),
		fixedClock(now),
		AuthConfig{LockoutThreshold: 3, LockoutDuration: 15 * time.Minute},
	)
	id := auth.Identity{UserID: "usr_1", SessionID: "ses_1", Email: "u@example.com"}
	for i := 0; i < 3; i++ {
		err := svc.ChangePassword(context.Background(), id, "WrongOldPassword-123!", "BrandNewPass-456!")
		if errs.From(err).Code != errs.CodeInvalidCurrentPassword {
			t.Fatalf("attempt %d err = %v, want INVALID_CURRENT_PASSWORD", i+1, err)
		}
	}
	if auditCount != 3 {
		t.Fatalf("auditCount = %d, want 3", auditCount)
	}
	err = svc.ChangePassword(context.Background(), id, "WrongOldPassword-123!", "BrandNewPass-456!")
	if errs.From(err).Code != errs.CodeRateLimited {
		t.Fatalf("4th attempt err = %v, want RATE_LIMITED", err)
	}
	otherSession := auth.Identity{UserID: "usr_1", SessionID: "ses_other", Email: "u@example.com"}
	err = svc.ChangePassword(context.Background(), otherSession, "WrongOldPassword-123!", "BrandNewPass-456!")
	if errs.From(err).Code != errs.CodeInvalidCurrentPassword {
		t.Fatalf("other session err = %v, want INVALID_CURRENT_PASSWORD (not blocked by stolen session)", err)
	}
}

func TestGovernanceServicesRejectAPITokensDirectly(t *testing.T) {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID: "usr_admin", Email: "admin@example.com", IsSuperAdmin: true,
		TokenID: "apt_stolen", Scopes: []string{"read", "write"},
	})
	assertSessionRequired := func(t *testing.T, name string, err error) {
		t.Helper()
		e := errs.From(err)
		if e.Code != errs.CodePermissionDenied || e.Details["reason"] != "session_required" {
			t.Fatalf("%s with API token = %v (code=%q details=%v), want 403 PERMISSION_DENIED reason=session_required", name, err, e.Code, e.Details)
		}
	}

	_, err := (&MemberService{}).Invite(ctx, InviteInput{Email: "x@example.com", Role: "tenant_admin"})
	assertSessionRequired(t, "MemberService.Invite", err)

	_, err = (&MemberService{}).Update(ctx, "usr_2", MemberUpdate{})
	assertSessionRequired(t, "MemberService.Update", err)

	err = (&MemberService{}).RevokeInvitation(ctx, "inv_1")
	assertSessionRequired(t, "MemberService.RevokeInvitation", err)

	_, err = (&TenantDomainService{}).Create(ctx, "acme.test")
	assertSessionRequired(t, "TenantDomainService.Create", err)

	_, err = (&PlatformService{}).UpdateModelGatewaySettings(ctx, ModelGatewaySettingsUpdate{})
	assertSessionRequired(t, "PlatformService.UpdateModelGatewaySettings", err)

	_, err = (&PlatformService{}).UpdatePlan(ctx, "pln_1", PlanUpdate{})
	assertSessionRequired(t, "PlatformService.UpdatePlan", err)

	_, err = (&ProviderPolicyService{}).UpdatePlatformProviderPolicy(ctx, UpdatePlatformProviderPolicyInput{})
	assertSessionRequired(t, "ProviderPolicyService.UpdatePlatformProviderPolicy", err)

	_, err = (&SSOService{}).Put(ctx, SSOConfigInput{})
	assertSessionRequired(t, "SSOService.Put", err)

	_, err = (&SSOService{}).Test(ctx)
	assertSessionRequired(t, "SSOService.Test", err)

	_, err = (&BreakGlassService{}).Create(ctx, "ins_1", domain.BreakGlassRequest{Reason: "debug", DurationMinutes: 15})
	assertSessionRequired(t, "BreakGlassService.Create", err)

	_, err = (&InstanceService{}).Transfer(ctx, "ins_1", "usr_2")
	assertSessionRequired(t, "InstanceService.Transfer", err)

	_, err = (&TargetService{}).StartSSHInstall(ctx, "tgt_1", SSHInstallInput{})
	assertSessionRequired(t, "TargetService.StartSSHInstall", err)

	tokID := auth.Identity{UserID: "usr_admin", Email: "admin@example.com", TokenID: "apt_stolen", Scopes: []string{"read", "write"}}
	_, err = (&AuthService{}).CreateNativeAuthorization(ctx, tokID, NativeAuthorizationInput{})
	assertSessionRequired(t, "AuthService.CreateNativeAuthorization", err)

	err = (&AuthService{}).ChangePassword(ctx, tokID, "old", "NewPassword-123!")
	assertSessionRequired(t, "AuthService.ChangePassword", err)

	_, err = (&AuthService{}).ListSessions(ctx, tokID)
	assertSessionRequired(t, "AuthService.ListSessions", err)

	_, err = (&AuthService{}).ListAPITokens(ctx, tokID)
	assertSessionRequired(t, "AuthService.ListAPITokens", err)

	err = (&AuthService{}).RevokeSession(ctx, tokID, "ses_1")
	assertSessionRequired(t, "AuthService.RevokeSession", err)

	_, err = (&InstanceService{}).Connect(ctx, "ins_1", false)
	assertSessionRequired(t, "InstanceService.Connect", err)

	_, err = (&InstanceService{}).RevokeSessions(ctx, "ins_1")
	assertSessionRequired(t, "InstanceService.RevokeSessions", err)

	_, err = (&MCPEndpointService{}).CreateConnection(ctx, "ins_1", MCPConnectionInput{})
	assertSessionRequired(t, "MCPEndpointService.CreateConnection", err)
}

func TestExchangeNativeAuthorizationAccountLockMatrix(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	seed, err := auth.GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewTokenSigner(seed, 15*time.Minute, fixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	for _, tc := range []struct {
		name              string
		userStatus        string
		lockedUntil       pgtype.Timestamptz
		expiresAt         time.Time
		redirectURI       string
		verifier          string
		wantCode          errs.Code
		wantAuditReason   string
		wantLoginSuccess  bool
		wantCodeMarkedUse bool
	}{
		{
			name:              "locked active user is rejected without clearing lock",
			userStatus:        "active",
			lockedUntil:       pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			expiresAt:         now.Add(time.Minute),
			redirectURI:       "opengent://auth/callback",
			verifier:          verifier,
			wantCode:          errs.CodeAccountLocked,
			wantAuditReason:   "account_locked",
			wantLoginSuccess:  false,
			wantCodeMarkedUse: true,
		},
		{
			name:              "expired lock allows token exchange",
			userStatus:        "active",
			lockedUntil:       pgtype.Timestamptz{Time: now.Add(-time.Second), Valid: true},
			expiresAt:         now.Add(time.Minute),
			redirectURI:       "opengent://auth/callback",
			verifier:          verifier,
			wantCode:          "",
			wantLoginSuccess:  true,
			wantCodeMarkedUse: true,
		},
		{
			name:              "disabled takes precedence over lock",
			userStatus:        "disabled",
			lockedUntil:       pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			expiresAt:         now.Add(time.Minute),
			redirectURI:       "opengent://auth/callback",
			verifier:          verifier,
			wantCode:          errs.CodeAccountDisabled,
			wantAuditReason:   "disabled",
			wantLoginSuccess:  false,
			wantCodeMarkedUse: true,
		},
		{
			name:              "pkce mismatch on locked user returns UNAUTHENTICATED without leaking lock",
			userStatus:        "active",
			lockedUntil:       pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			expiresAt:         now.Add(time.Minute),
			redirectURI:       "opengent://auth/callback",
			verifier:          strings.Repeat("x", 43),
			wantCode:          errs.CodeUnauthenticated,
			wantAuditReason:   "pkce_mismatch",
			wantLoginSuccess:  false,
			wantCodeMarkedUse: true,
		},
		{
			name:              "expired code on locked user returns UNAUTHENTICATED without leaking lock",
			userStatus:        "active",
			lockedUntil:       pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			expiresAt:         now.Add(-time.Second),
			redirectURI:       "opengent://auth/callback",
			verifier:          verifier,
			wantCode:          errs.CodeUnauthenticated,
			wantAuditReason:   "expired",
			wantLoginSuccess:  false,
			wantCodeMarkedUse: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var markedUsed, loginSuccess bool
			var auditResult, auditReason string
			db := mockQueryDB{
				queryRow: func(query string, _ ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: GetNativeAuthCodeForUpdate "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = auth.HashToken("ogn_testcode123")
							*dest[1].(*string) = "usr_native"
							*dest[2].(*string) = challenge
							*dest[3].(*string) = "opengent://auth/callback"
							*dest[4].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: tc.expiresAt, Valid: true}
							return nil
						}}
					case strings.Contains(query, "-- name: GetUser "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "usr_native"
							*dest[1].(*string) = "native@example.com"
							*dest[4].(*string) = tc.userStatus
							*dest[15].(*pgtype.Timestamptz) = tc.lockedUntil
							return nil
						}}
					case strings.Contains(query, "-- name: CreateAuthSession "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "ses_1"
							return nil
						}}
					}
					t.Fatalf("unexpected queryRow: %s", query)
					return nil
				},
				exec: func(query string, args ...any) (pgconn.CommandTag, error) {
					switch {
					case strings.Contains(query, "-- name: MarkNativeAuthCodeUsed "):
						markedUsed = true
						return pgconn.NewCommandTag("UPDATE 1"), nil
					case strings.Contains(query, "-- name: RecordLoginSuccess "):
						loginSuccess = true
						return pgconn.NewCommandTag("UPDATE 1"), nil
					case strings.Contains(query, "-- name: InsertAuditLog "):
						if len(args) >= 12 {
							auditResult = args[11].(string)
							if raw, ok := args[10].([]byte); ok && len(raw) > 0 {
								var params map[string]any
								if err := json.Unmarshal(raw, &params); err == nil {
									if r, ok := params["reason"].(string); ok {
										auditReason = r
									}
								}
							}
						}
						return pgconn.NewCommandTag("INSERT 1"), nil
					}
					t.Fatalf("unexpected exec: %s", query)
					return pgconn.NewCommandTag(""), nil
				},
			}
			svc := NewAuthService(
				authTestStore{instanceErrorStore{q: sqlc.New(db)}},
				nil,
				signer,
				ratelimit.NewMemory(100, time.Minute, fixedClock(now)),
				audit.NewRecorder(fixedClock(now)),
				fixedClock(now),
				AuthConfig{RefreshTokenTTL: 24 * time.Hour},
			)
			toks, err := svc.ExchangeNativeAuthorization(context.Background(), NativeTokenInput{
				Code:         "ogn_testcode123",
				CodeVerifier: tc.verifier,
				RedirectURI:  tc.redirectURI,
				Device:       "Desktop",
			})
			if tc.wantCode != "" {
				if errs.From(err).Code != tc.wantCode {
					t.Fatalf("err = %v (code=%q), want %q", err, errs.From(err).Code, tc.wantCode)
				}
				if auditResult != audit.ResultFailure || auditReason != tc.wantAuditReason {
					t.Fatalf("audit = (%q, %q), want (failure, %q)", auditResult, auditReason, tc.wantAuditReason)
				}
			} else {
				if err != nil || toks == nil || toks.AccessToken == "" || toks.RefreshToken == "" {
					t.Fatalf("expected tokens, got toks=%+v err=%v", toks, err)
				}
				if auditResult != audit.ResultSuccess {
					t.Fatalf("auditResult = %q, want success", auditResult)
				}
			}
			if markedUsed != tc.wantCodeMarkedUse {
				t.Fatalf("markedUsed = %v, want %v", markedUsed, tc.wantCodeMarkedUse)
			}
			if loginSuccess != tc.wantLoginSuccess {
				t.Fatalf("loginSuccess = %v, want %v", loginSuccess, tc.wantLoginSuccess)
			}
		})
	}
}

func TestAuthServiceLoginContextCancellationAndTimingParity(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	hasher, err := auth.NewHasher(auth.Argon2Params{MemoryKiB: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, auth.WithMaxConcurrent(1))
	if err != nil {
		t.Fatal(err)
	}
	pwHash, err := hasher.Hash("CorrectPassword-123!")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		userFound    bool
		passwordHash pgtype.Text
		lockedUntil  pgtype.Timestamptz
	}{
		{name: "known_user", userFound: true, passwordHash: pgtype.Text{String: pwHash, Valid: true}},
		{name: "unknown_user", userFound: false},
		{name: "db_locked_user", userFound: true, passwordHash: pgtype.Text{String: pwHash, Valid: true}, lockedUntil: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true}},
		{name: "sso_user_no_local_password", userFound: true, passwordHash: pgtype.Text{Valid: false}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var auditCalls int
			db := mockQueryDB{
				queryRow: func(query string, _ ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: GetUserByEmail "):
						if !tc.userFound {
							return funcRow{scan: func(_ ...any) error { return pgx.ErrNoRows }}
						}
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "usr_1"
							*dest[1].(*string) = "u@example.com"
							*dest[3].(*pgtype.Text) = tc.passwordHash
							*dest[4].(*string) = "active"
							*dest[15].(*pgtype.Timestamptz) = tc.lockedUntil
							return nil
						}}
					case strings.Contains(query, "-- name: GetSSORoute "):
						return funcRow{scan: func(_ ...any) error { return pgx.ErrNoRows }}
					default:
						t.Fatalf("unexpected queryRow: %s", query)
						return nil
					}
				},
				exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
					if strings.Contains(query, "-- name: InsertAuditLog ") {
						auditCalls++
						return pgconn.NewCommandTag("INSERT 0 1"), nil
					}
					t.Fatalf("unexpected exec on canceled login: %s", query)
					return pgconn.NewCommandTag(""), nil
				},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			db.queryRow = func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetUserByEmail "):
					if !tc.userFound {
						return funcRow{scan: func(_ ...any) error { return pgx.ErrNoRows }}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "usr_1"
						*dest[1].(*string) = "u@example.com"
						*dest[3].(*pgtype.Text) = tc.passwordHash
						*dest[4].(*string) = "active"
						*dest[15].(*pgtype.Timestamptz) = tc.lockedUntil
						return nil
					}}
				case strings.Contains(query, "-- name: GetSSORoute "):
					cancel()
					return funcRow{scan: func(_ ...any) error { return pgx.ErrNoRows }}
				default:
					t.Fatalf("unexpected queryRow: %s", query)
					return nil
				}
			}
			svc := NewAuthService(
				authTestStore{instanceErrorStore{q: sqlc.New(db)}},
				hasher,
				nil,
				ratelimit.NewMemory(100, time.Minute, fixedClock(now)),
				audit.NewRecorder(fixedClock(now)),
				fixedClock(now),
				AuthConfig{LockoutThreshold: 3, LockoutDuration: 15 * time.Minute},
			)

			_, err := svc.Login(ctx, LoginInput{Email: "u@example.com", Password: "CorrectPassword-123!"})
			if errs.From(err).Code != errs.CodeUnavailable {
				t.Fatalf("Login(canceled) code = %q (err=%v), want UNAVAILABLE", errs.From(err).Code, err)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Login(canceled) err = %v, want context.Canceled", err)
			}
			if auditCalls != 0 {
				t.Fatalf("canceled Login must not record failure audit log, got %d", auditCalls)
			}
		})
	}
}

func TestAuthServiceChangePasswordAndHashCallersContextCancellation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	hasher, err := auth.NewHasher(auth.Argon2Params{MemoryKiB: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}, auth.WithMaxConcurrent(1))
	if err != nil {
		t.Fatal(err)
	}
	pwHash, err := hasher.Hash("CorrectPassword-123!")
	if err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("change_password_verify_canceled", func(t *testing.T) {
		db := mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetUser ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "usr_1"
						*dest[1].(*string) = "u@example.com"
						*dest[3].(*pgtype.Text) = pgtype.Text{String: pwHash, Valid: true}
						*dest[4].(*string) = "active"
						return nil
					}}
				}
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			},
		}
		svc := NewAuthService(
			authTestStore{instanceErrorStore{q: sqlc.New(db)}},
			hasher,
			nil,
			ratelimit.NewMemory(100, time.Minute, fixedClock(now)),
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			AuthConfig{LockoutThreshold: 3, LockoutDuration: 15 * time.Minute},
		)
		err := svc.ChangePassword(canceledCtx, auth.Identity{UserID: "usr_1", SessionID: "ses_1", Email: "u@example.com"}, "CorrectPassword-123!", "BrandNewPass-456!")
		if errs.From(err).Code != errs.CodeUnavailable || !errors.Is(err, context.Canceled) {
			t.Fatalf("ChangePassword(canceled) = %v (code=%q), want UNAVAILABLE + Canceled", err, errs.From(err).Code)
		}
	})

	t.Run("tenant_create_hash_canceled", func(t *testing.T) {
		svc := NewTenantService(nil, nil, hasher, nil)
		ctx := auth.WithIdentity(canceledCtx, auth.Identity{UserID: "usr_sa", SessionID: "ses_1", IsSuperAdmin: true})
		_, err := svc.Create(ctx, CreateTenantInput{
			Name:       "Acme Corp",
			Slug:       "acme-corp",
			AdminEmail: "admin@acme.test",
			AdminName:  "Admin",
		})
		if errs.From(err).Code != errs.CodeUnavailable || !errors.Is(err, context.Canceled) {
			t.Fatalf("TenantService.Create(canceled) = %v (code=%q), want UNAVAILABLE + Canceled", err, errs.From(err).Code)
		}
	})

	t.Run("signup_request_hash_canceled", func(t *testing.T) {
		svc := NewSignupService(nil, hasher, nil, fixedClock(now), nil, nil, nil, config.Signup{Mode: config.SignupOpen}, nil)
		err := svc.Request(canceledCtx, SignupInput{
			Email:      "new@acme.test",
			Name:       "New User",
			Password:   "StrongPassword-123!",
			TenantName: "Acme",
			TenantSlug: "acme-new",
		})
		if errs.From(err).Code != errs.CodeUnavailable || !errors.Is(err, context.Canceled) {
			t.Fatalf("SignupService.Request(canceled) = %v (code=%q), want UNAVAILABLE + Canceled", err, errs.From(err).Code)
		}
	})

	t.Run("member_accept_hash_canceled", func(t *testing.T) {
		invToken := auth.InvitationTokenPrefix + "testtoken123456"
		acceptCtx, cancelAccept := context.WithCancel(context.Background())
		defer cancelAccept()
		db := mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetInvitationByTokenHash "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "inv_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "invitee@acme.test"
						*dest[3].(*string) = "member"
						*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
						*dest[12].(*string) = "Acme"
						*dest[13].(*string) = "acme"
						*dest[14].(*string) = domain.TenantActive
						return nil
					}}
				case strings.Contains(query, "-- name: GetUserByEmail "):
					cancelAccept()
					return funcRow{scan: func(_ ...any) error { return pgx.ErrNoRows }}
				default:
					t.Fatalf("unexpected queryRow: %s", query)
					return nil
				}
			},
		}
		svc := NewMemberService(authTestStore{instanceErrorStore{q: sqlc.New(db)}}, audit.NewRecorder(fixedClock(now)), hasher, fixedClock(now), nil, nil, nil, nil)
		_, err := svc.Accept(acceptCtx, AcceptInput{
			Token:    invToken,
			Name:     "New Member",
			Password: "StrongPassword-123!",
		})
		if errs.From(err).Code != errs.CodeUnavailable || !errors.Is(err, context.Canceled) {
			t.Fatalf("MemberService.Accept(canceled) = %v (code=%q), want UNAVAILABLE + Canceled", err, errs.From(err).Code)
		}
	})

	t.Run("change_password_dummy_verify_canceled", func(t *testing.T) {
		db := mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetUser ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "usr_sso"
						*dest[1].(*string) = "sso@example.com"
						*dest[3].(*pgtype.Text) = pgtype.Text{Valid: false}
						*dest[4].(*string) = "active"
						return nil
					}}
				}
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			},
		}
		svc := NewAuthService(
			authTestStore{instanceErrorStore{q: sqlc.New(db)}},
			hasher,
			nil,
			ratelimit.NewMemory(100, time.Minute, fixedClock(now)),
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			AuthConfig{LockoutThreshold: 3, LockoutDuration: 15 * time.Minute},
		)
		err := svc.ChangePassword(canceledCtx, auth.Identity{UserID: "usr_sso", SessionID: "ses_1", Email: "sso@example.com"}, "OldPassword-123!", "BrandNewPass-456!")
		if errs.From(err).Code != errs.CodeUnavailable || !errors.Is(err, context.Canceled) {
			t.Fatalf("ChangePassword(sso, canceled) = %v (code=%q), want UNAVAILABLE + Canceled", err, errs.From(err).Code)
		}
	})
}
