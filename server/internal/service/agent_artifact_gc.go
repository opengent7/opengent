package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ArtifactObjectCollector interface {
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

type AgentArtifactGC struct {
	store         Store
	audit         *audit.Recorder
	clock         clock.Clock
	objects       ArtifactObjectCollector
	logger        *slog.Logger
	deleteTimeout time.Duration
}

const (
	artifactGCMinAge               = 24 * time.Hour
	artifactGCGrace                = 24 * time.Hour
	artifactGCAuditLimit           = 100
	artifactGCBatchSize            = 64
	defaultArtifactGCDeleteTimeout = 30 * time.Second
)

type artifactGCCandidate struct {
	sha  string
	key  string
	size int64
}

func NewAgentArtifactGC(s Store, rec *audit.Recorder, c clock.Clock, objects ArtifactObjectCollector, logger *slog.Logger) *AgentArtifactGC {
	return &AgentArtifactGC{
		store:         s,
		audit:         rec,
		clock:         c,
		objects:       objects,
		logger:        logger,
		deleteTimeout: defaultArtifactGCDeleteTimeout,
	}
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
	if len(objs) > 0 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	now := g.clock.Now()
	seen := make(map[string]struct{}, len(objs))
	candidates := make([]artifactGCCandidate, 0, len(objs))
	for _, o := range objs {
		sha, ok := agentartifact.SHA256FromObjectKey(o.Key)
		if !ok || now.Sub(o.LastModified) < artifactGCMinAge {
			continue
		}
		if _, dup := seen[sha]; dup {
			continue
		}
		seen[sha] = struct{}{}
		candidates = append(candidates, artifactGCCandidate{sha: sha, key: o.Key, size: o.Size})
	}
	slices.SortFunc(candidates, func(a, b artifactGCCandidate) int {
		return cmp.Compare(a.sha, b.sha)
	})

	var (
		deleted  []string
		bytes    int64
		firstErr error
	)
	for start := 0; start < len(candidates); start += artifactGCBatchSize {
		if err := ctx.Err(); err != nil {
			return len(deleted), err
		}
		end := min(start+artifactGCBatchSize, len(candidates))
		chunkDeleted, chunkBytes, err := g.collectChunk(ctx, candidates[start:end])
		if err != nil {
			if ctx.Err() != nil {
				return len(deleted), err
			}
			if firstErr == nil {
				firstErr = err
			}
			g.logger.WarnContext(ctx, "collect agent artifact objects", "count", end-start, "error", err)
			continue
		}
		deleted = append(deleted, chunkDeleted...)
		bytes += chunkBytes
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
	return len(deleted), firstErr
}

func (g *AgentArtifactGC) collectChunk(ctx context.Context, chunk []artifactGCCandidate) ([]string, int64, error) {
	var (
		chunkDeleted []string
		chunkBytes   int64
	)
	err := g.store.WithTx(ctx, func(q *sqlc.Queries) error {
		chunkDeleted = nil
		chunkBytes = 0
		toDelete := make([]artifactGCCandidate, 0, len(chunk))
		for _, cand := range chunk {
			if err := q.LockAgentArtifactObject(ctx, cand.sha); err != nil {
				return err
			}
			referenced, err := q.AgentArtifactObjectReferenced(ctx, cand.sha)
			if err != nil {
				return err
			}
			if referenced {
				if err := q.ClearAgentArtifactObjectMark(ctx, cand.sha); err != nil {
					return err
				}
				continue
			}
			now := g.clock.Now()
			hold, err := q.GetAgentArtifactHold(ctx, cand.sha)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				if err := q.MarkAgentArtifactObjectUnreferenced(ctx, sqlc.MarkAgentArtifactObjectUnreferencedParams{Sha256: cand.sha, Now: ts(now)}); err != nil {
					return err
				}
				continue
			case err != nil:
				return err
			case hold.HeldUntil.Valid && hold.HeldUntil.Time.After(now):
				continue
			case !hold.GcMarkedAt.Valid:
				if err := q.MarkAgentArtifactObjectUnreferenced(ctx, sqlc.MarkAgentArtifactObjectUnreferencedParams{Sha256: cand.sha, Now: ts(now)}); err != nil {
					return err
				}
				continue
			case now.Sub(hold.GcMarkedAt.Time) < artifactGCGrace:
				continue
			}
			toDelete = append(toDelete, cand)
		}
		if len(toDelete) == 0 {
			return nil
		}
		keys := make([]string, len(toDelete))
		for i, cand := range toDelete {
			keys[i] = cand.key
		}
		timeout := g.deleteTimeout
		if timeout <= 0 {
			timeout = defaultArtifactGCDeleteTimeout
		}
		delCtx, cancel := context.WithTimeout(ctx, timeout)
		failed, fatalErr := deleteObjectsBatchPartial(delCtx, g.objects, objectstore.PlatformScope(), keys)
		delCtxErr := delCtx.Err()
		cancel()
		if fatalErr != nil {
			return fatalErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, cand := range toDelete {
			if delErr, isFailed := failed[cand.key]; isFailed {
				g.logger.WarnContext(ctx, "collect agent artifact object", "sha256", cand.sha, "error", delErr)
				continue
			}
			if err := q.DeleteAgentArtifactHold(ctx, cand.sha); err != nil {
				return err
			}
			chunkDeleted = append(chunkDeleted, cand.sha)
			chunkBytes += cand.size
		}
		if delCtxErr != nil && len(chunkDeleted) == 0 {
			return delCtxErr
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return chunkDeleted, chunkBytes, nil
}
