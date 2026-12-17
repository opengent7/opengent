package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type targetGuardFakeDB struct {
	sqlc.DBTX
	targetType    string
	nodes         int64
	liveInstances int64
	evalTrials    int64
}

func (db *targetGuardFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: UpdateTarget "):
		typ := db.targetType
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "tgt_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "ssh-box"
			*dest[3].(*string) = typ
			*dest[4].(*string) = "tenant"
			*dest[5].(*string) = "gvisor"
			return nil
		}}
	case strings.Contains(query, "-- name: LockTarget "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "tgt_1"
			*dest[1].(*string) = "tnt_1"
			*dest[3].(*string) = "docker"
			return nil
		}}
	case strings.Contains(query, "-- name: CountTargetNodes "):
		n := db.nodes
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = n
			return nil
		}}
	case strings.Contains(query, "-- name: CountTargetLiveInstances "), strings.Contains(query, "-- name: CountLiveInstancesOnTarget "):
		n := db.liveInstances
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = n
			return nil
		}}
	case strings.Contains(query, "-- name: CountTenantTargetEvalTrials "):
		n := db.evalTrials
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = n
			return nil
		}}
	}
	return errRow{err: errors.New("unexpected query: " + query)}
}

type targetGuardFakeStore struct {
	Store
	db *targetGuardFakeDB
}

func (s targetGuardFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestTargetUpdateRejectsNonStandardSandboxOnSSH(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	svc := NewTargetService(targetGuardFakeStore{db: &targetGuardFakeDB{targetType: "ssh"}}, nil, clk, InstallInfo{}, nil)
	lvl := "gvisor"
	_, err := svc.Update(gatewayCtx(authz.TenantAdmin), "tgt_1", TargetUpdate{
		MinSandboxLevel: &lvl,
	})
	if err == nil {
		t.Fatal("expected SSH target update with min_sandbox_level=gvisor to fail")
	}
	e := errs.From(err)
	if e.Code != errs.CodeInvalidArgument || e.Details["field"] != "min_sandbox_level" {
		t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
	}
}

func TestTargetDeleteRejectsLiveInstancesAndEvalTrialsWithStructuredReasons(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))

	t.Run("active instances block deletion", func(t *testing.T) {
		svc := NewTargetService(targetGuardFakeStore{db: &targetGuardFakeDB{liveInstances: 2}}, nil, clk, InstallInfo{}, nil)
		err := svc.Delete(gatewayCtx(authz.TenantAdmin), "tgt_1")
		e := errs.From(err)
		if e.Code != errs.CodeInvalidState || e.Details["reason"] != "target_has_instances" {
			t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
		}
	})

	t.Run("eval trials block deletion", func(t *testing.T) {
		svc := NewTargetService(targetGuardFakeStore{db: &targetGuardFakeDB{evalTrials: 3}}, nil, clk, InstallInfo{}, nil)
		err := svc.Delete(gatewayCtx(authz.TenantAdmin), "tgt_1")
		e := errs.From(err)
		if e.Code != errs.CodeInvalidState || e.Details["reason"] != "eval_trials_reference" {
			t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
		}
	})
}
