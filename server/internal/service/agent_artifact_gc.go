package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 摘要事务级咨询锁下与 holdArtifactObject 互斥回收无引用制品对象。
// 永不删除：被引用的、保留期内的、写入不满 24h（兼容不登记的旧控制面）或失引不满 24h（覆盖 12h 预签名链接）的对象。

type ArtifactObjectCollector interface {
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

type AgentArtifactGC struct {
	store   Store
	audit   *audit.Recorder
	clock   clock.Clock
	objects ArtifactObjectCollector
	logger  *slog.Logger
}

const (
	artifactGCMinAge     = 24 * time.Hour
	artifactGCGrace      = 24 * time.Hour
	artifactGCAuditLimit = 100
)

func NewAgentArtifactGC(s Store, rec *audit.Recorder, c clock.Clock, objects ArtifactObjectCollector, logger *slog.Logger) *AgentArtifactGC {
	return &AgentArtifactGC{store: s, audit: rec, clock: c, objects: objects, logger: logger}
}

func (g *AgentArtifactGC) CollectAgentArtifactObjects(ctx context.Context) (int, error) {
	q := g.store.Queries()
	raw, err := q.GetAgentPackageSettings(ctx)
	if err != nil {
		return 0, fmt.Errorf("load agent package settings: %w", err)
	}
	settings, err := domain.ParseAgentPackageSettings(raw)
	if err != nil {
		return 0, err
	}
	if !settings.GCUnreferencedObjects {
		return 0, nil
	}
	objs, err := g.objects.List(ctx, objectstore.PlatformScope(), agentartifact.ObjectPrefix())
	if err != nil {
		return 0, fmt.Errorf("list agent artifact objects: %w", err)
	}
	var (
		deleted []string
		bytes   int64
	)
	for _, o := range objs {
		if err := ctx.Err(); err != nil {
			return len(deleted), err
		}
		sha, ok := agentartifact.SHA256FromObjectKey(o.Key)
		if !ok || g.clock.Now().Sub(o.LastModified) < artifactGCMinAge {
			continue
		}
		removed, err := g.collectOne(ctx, sha, o.Key)
		if err != nil {
			g.logger.WarnContext(ctx, "collect agent artifact object", "sha256", sha, "error", err)
			continue
		}
		if removed {
			deleted = append(deleted, sha)
			bytes += o.Size
		}
	}
	if _, err := q.DeleteExpiredAgentArtifactHolds(ctx, ts(g.clock.Now())); err != nil {
		g.logger.WarnContext(ctx, "delete expired agent artifact holds", "error", err)
	}
	if len(deleted) > 0 {
		g.logger.InfoContext(ctx, "deleted unreferenced agent artifact objects", "count", len(deleted), "bytes", bytes)
		listed := deleted
		if len(listed) > artifactGCAuditLimit {
			listed = listed[:artifactGCAuditLimit]
		}
		err := g.store.WithTx(ctx, func(q *sqlc.Queries) error {
			return g.audit.Record(ctx, q, audit.Entry{
				ActorType: audit.ActorSystem, ActorID: "agent-artifacts", Action: "collectAgentArtifactObjects",
				ResourceType: "platform_settings", ResourceID: "agent_packages", Result: audit.ResultSuccess,
				Params: map[string]any{"count": len(deleted), "bytes": bytes, "sha256": listed},
			})
		})
		if err != nil {
			g.logger.ErrorContext(ctx, "audit agent artifact object collection", "error", err)
		}
	}
	return len(deleted), nil
}

func (g *AgentArtifactGC) collectOne(ctx context.Context, sha, key string) (bool, error) {
	removed := false
	err := g.store.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.LockAgentArtifactObject(ctx, sha); err != nil {
			return err
		}
		referenced, err := q.AgentArtifactObjectReferenced(ctx, sha)
		if err != nil {
			return err
		}
		if referenced {
			return q.ClearAgentArtifactObjectMark(ctx, sha)
		}
		now := g.clock.Now()
		hold, err := q.GetAgentArtifactHold(ctx, sha)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return q.MarkAgentArtifactObjectUnreferenced(ctx, sqlc.MarkAgentArtifactObjectUnreferencedParams{Sha256: sha, Now: ts(now)})
		case err != nil:
			return err
		case hold.HeldUntil.Valid && hold.HeldUntil.Time.After(now):
			return nil
		case !hold.GcMarkedAt.Valid:
			return q.MarkAgentArtifactObjectUnreferenced(ctx, sqlc.MarkAgentArtifactObjectUnreferencedParams{Sha256: sha, Now: ts(now)})
		case now.Sub(hold.GcMarkedAt.Time) < artifactGCGrace:
			return nil
		}
		// 仍持有锁时删除：并发的写入登记要等本事务结束，之后 Stat 发现对象不存在而重新写入。
		if err := g.objects.Delete(ctx, objectstore.PlatformScope(), key); err != nil {
			return fmt.Errorf("delete object: %w", err)
		}
		removed = true
		return q.DeleteAgentArtifactHold(ctx, sha)
	})
	return removed, err
}
