package service

import (
	"bytes"
	"context"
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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type authTestStore struct {
	instanceErrorStore
}

func (s authTestStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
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
				if strings.Contains(query, "-- name: GetAuthSessionByTokenHash ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_1"
						*dest[1].(*string) = "usr_B"
						*dest[2].(*string) = auth.HashRefreshToken(rt)
						*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
						*dest[11].(*string) = "ses_family_B"
						return nil
					}}
				}
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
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

	t.Run("replayed revoked refresh token with mismatched expected_sid still revokes family", func(t *testing.T) {
		var familyRevoked, reuseAudited bool
		db := mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetAuthSessionByTokenHash ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ses_old"
						*dest[1].(*string) = "usr_B"
						*dest[2].(*string) = auth.HashRefreshToken(rt)
						*dest[7].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
						*dest[8].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: now.Add(-2 * time.Minute), Valid: true}
						*dest[11].(*string) = "ses_family_B"
						return nil
					}}
				}
				t.Fatalf("unexpected queryRow: %s", query)
				return nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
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
