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

// 对象存储中旧制品的回收（待确认第 251 项，平台开关 gc_unreferenced_objects，默认关）：制品按 SHA-256 内容寻址，重新拉取或
// 重新上传后旧对象不再被任何制品记录引用。开关打开时，周期任务删除这样的对象，但从不删除：
//   - 被任何制品记录引用的对象（任何状态）；
//   - 登记了写入保留期的对象（正在上传或拉取、还没有登记制品记录，holdArtifactObject）；
//   - 24 小时内写入的对象（兼容滚动升级期间不登记的旧版本控制面）；
//   - 第一次发现不再被引用后不满 24 小时的对象（节点可能还在用已签发的预签名地址下载，有效期至多 12 小时）。
// 判断与删除在该摘要的事务级咨询锁下进行，与写入前的登记互斥。每轮删除写一条系统审计。

// ArtifactObjectCollector 是回收使用的对象存储操作（*objectstore.Store 满足）。
type ArtifactObjectCollector interface {
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

// AgentArtifactGC 回收不再被引用的制品对象（lifecycle.AgentArtifactCollector）。
type AgentArtifactGC struct {
	store   Store
	audit   *audit.Recorder
	clock   clock.Clock
	objects ArtifactObjectCollector
	logger  *slog.Logger
}

// 回收的时间条件。
const (
	// artifactGCMinAge：写入后这么久之内的对象不删除。
	artifactGCMinAge = 24 * time.Hour
	// artifactGCGrace：第一次发现不再被引用后，再过这么久仍未被引用才删除。
	artifactGCGrace = 24 * time.Hour
	// artifactGCAuditLimit：审计参数中最多列出的摘要数。
	artifactGCAuditLimit = 100
)

// NewAgentArtifactGC 创建回收任务。
func NewAgentArtifactGC(s Store, rec *audit.Recorder, c clock.Clock, objects ArtifactObjectCollector, logger *slog.Logger) *AgentArtifactGC {
	return &AgentArtifactGC{store: s, audit: rec, clock: c, objects: objects, logger: logger}
}

// CollectAgentArtifactObjects 执行一轮回收；开关关闭时什么也不做。返回删除的对象数。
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

// collectOne 在摘要的咨询锁下判断并删除一个对象。返回是否删除。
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
			return nil // 正在写入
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
