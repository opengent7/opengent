package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayPolicyEvaluatePromptTextLimit(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	svc := NewModelGatewayPolicyService(&scopeStore{}, nil, clk)

	_, err := svc.Evaluate(gatewayCtx(authz.TenantAdmin), EvaluatePolicyInput{
		PromptText: strings.Repeat("a", 16385),
	})
	if err == nil {
		t.Fatal("expected prompt_text > 16384 bytes to be rejected")
	}
	e := errs.From(err)
	if e.Code != errs.CodeInvalidArgument || e.Details["field"] != "prompt_text" {
		t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
	}
}

type accountUpdateFakeDB struct {
	sqlc.DBTX
	authKind string
}

func (db *accountUpdateFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (db *accountUpdateFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetModelGatewayProvider "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "mgw_1"
			*dest[1].(*string) = "tnt_1"
			*dest[4].(*string) = domain.GatewayKindNative
			*dest[5].(*string) = "OpenAI"
			*dest[6].(*string) = "openai"
			*dest[14].(*string) = "active"
			return nil
		}}
	case strings.Contains(query, "-- name: GetModelGatewayAccount "):
		kind := db.authKind
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "mga_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "mgw_1"
			*dest[3].(*pgtype.Text) = text("sec_1")
			*dest[5].(*string) = "Sub Account"
			*dest[6].(*string) = kind
			*dest[7].(*string) = "active"
			return nil
		}}
	}
	return errRow{err: errors.New("unexpected query: " + query)}
}

type accountUpdateFakeStore struct {
	Store
	db *accountUpdateFakeDB
}

func (s accountUpdateFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestUpdateModelGatewayAccountRejectsAPIKeyOnOAuthAndDeviceCode(t *testing.T) {
	for _, kind := range []string{domain.AccountAuthOAuthSubscription, domain.AccountAuthDeviceCode} {
		t.Run(kind, func(t *testing.T) {
			svc := NewModelGatewayService(accountUpdateFakeStore{db: &accountUpdateFakeDB{authKind: kind}}, nil, nil)
			key := "sk-live-secret-123456"
			_, err := svc.UpdateAccount(gatewayCtx(authz.TenantAdmin), "mgw_1", "mga_1", GatewayAccountInput{
				APIKey: &key,
			})
			if err == nil {
				t.Fatalf("expected UpdateAccount(APIKey) to reject auth_kind=%s", kind)
			}
			e := errs.From(err)
			if e.Code != errs.CodeInvalidArgument || e.Details["field"] != "api_key" {
				t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
			}
		})
	}
}
