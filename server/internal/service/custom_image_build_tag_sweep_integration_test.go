//go:build integration

package service

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestImageBuildTagReconcileWireRTTCap(t *testing.T) {
	ctx := context.Background()
	_, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, 0)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(db.Close)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	regSvc, _ := newTestImageBuildTagRegistry(t, now)
	svc := NewImageBuildService(db, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, regSvc, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.ListDuplicateImageBuildTagWinners(ctx, sqlc.ListDuplicateImageBuildTagWinnersParams{MaxRows: 25})
		return err
	}); err != nil {
		t.Fatalf("warmup baseline ListDuplicateImageBuildTagWinners: %v", err)
	}
	if _, ok := svc.queryUntaggedBatch(ctx, pgtype.Timestamptz{}, pgtype.Text{}, 50); !ok {
		t.Fatalf("warmup queryUntaggedBatch failed")
	}
	svc.repairDuplicateTags(ctx, ctx, imageBuildTagSweepBudget)
	svc.reconcileImageTags(ctx)

	const iters = 5

	proxy.turns.Store(0)
	for range iters {
		if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			_, err := q.ListDuplicateImageBuildTagWinners(ctx, sqlc.ListDuplicateImageBuildTagWinnersParams{MaxRows: 25})
			return err
		}); err != nil {
			t.Fatalf("baseline ListDuplicateImageBuildTagWinners: %v", err)
		}
	}
	beforeDupRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	for range iters {
		if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			_, err := q.ListUntaggedImageBuilds(ctx, sqlc.ListUntaggedImageBuildsParams{MaxRows: 50})
			return err
		}); err != nil {
			t.Fatalf("baseline ListUntaggedImageBuilds: %v", err)
		}
	}
	beforeUntaggedRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	for range iters {
		svc.repairDuplicateTags(ctx, ctx, imageBuildTagSweepBudget)
	}
	afterDupRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	for range iters {
		if _, ok := svc.queryUntaggedBatch(ctx, pgtype.Timestamptz{}, pgtype.Text{}, 50); !ok {
			t.Fatalf("queryUntaggedBatch failed")
		}
	}
	afterUntaggedRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	for range iters {
		svc.reconcileImageTags(ctx)
	}
	afterTickRTTs := float64(proxy.turns.Load()) / float64(iters)

	t.Logf("wire RTTs (avg over %d iters): queryWinners %.2f -> %.2f | queryUntaggedBatch %.2f -> %.2f | idle reconcileImageTags %.2f -> %.2f",
		iters, beforeDupRTTs, afterDupRTTs, beforeUntaggedRTTs, afterUntaggedRTTs, beforeDupRTTs+beforeUntaggedRTTs, afterTickRTTs)

	if beforeDupRTTs < 2.9 || beforeUntaggedRTTs < 2.9 {
		t.Fatalf("unexpected baseline WithScope RTTs: dup=%.2f untagged=%.2f, want ~3.0", beforeDupRTTs, beforeUntaggedRTTs)
	}
	if afterDupRTTs <= 0 || afterDupRTTs > 1.1 {
		t.Fatalf("expected queryWinners in (0, 1.1] RTTs, got %.2f", afterDupRTTs)
	}
	if afterUntaggedRTTs <= 0 || afterUntaggedRTTs > 1.1 {
		t.Fatalf("expected queryUntaggedBatch in (0, 1.1] RTTs, got %.2f", afterUntaggedRTTs)
	}
	if afterTickRTTs <= 0 || afterTickRTTs > 2.2 {
		t.Fatalf("expected idle reconcileImageTags in (0, 2.2] RTTs, got %.2f", afterTickRTTs)
	}
}
