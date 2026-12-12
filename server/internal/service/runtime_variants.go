package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// RuntimeVariantSynthesizerFunc 将模块化 full Runtime 镜像按需拼装为指定平台与 Provider 子集的变体基座（D-143）。
type RuntimeVariantSynthesizerFunc func(ctx context.Context, fullImageRef, platform string, selectedCLIs []string) (registry.SynthesizedVariant, error)

type keyedLockEntry struct {
	mu   sync.Mutex
	refs int
}

type RuntimeVariantResolver struct {
	store      Store
	synthesize RuntimeVariantSynthesizerFunc
	logger     *slog.Logger

	mu    sync.Mutex
	locks map[string]*keyedLockEntry
}

func NewRuntimeVariantResolver(s Store, synthesize RuntimeVariantSynthesizerFunc, logger *slog.Logger) *RuntimeVariantResolver {
	if logger == nil {
		logger = slog.Default()
	}
	return &RuntimeVariantResolver{
		store:      s,
		synthesize: synthesize,
		logger:     logger,
		locks:      map[string]*keyedLockEntry{},
	}
}

func (r *RuntimeVariantResolver) acquireKeyLock(key string) func() {
	r.mu.Lock()
	entry, ok := r.locks[key]
	if !ok {
		entry = &keyedLockEntry{}
		r.locks[key] = entry
	}
	entry.refs++
	r.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		r.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(r.locks, key)
		}
		r.mu.Unlock()
	}
}

// ResolveOrSynthesize 返回 (rv, selectedCLIs, platform) 对应的不可变基座 digest 引用；
// 优先命中 runtime_version_variants 缓存，未命中时在数据库事务外按需合成并写入缓存（D-143）。
func (r *RuntimeVariantResolver) ResolveOrSynthesize(ctx context.Context, rv sqlc.RuntimeVersion, selectedCLIs []string, platform string) (string, error) {
	norm, err := domain.NormalizeSelectedRuntimeCLIs(selectedCLIs)
	if err != nil {
		return "", err
	}
	variantKey := domain.RuntimeVariantKey(norm)
	if variantKey == domain.RuntimeVariantFull {
		return rv.ImageRef, nil
	}

	if cached, found, err := r.lookupCached(ctx, rv.ID, variantKey, platform); err != nil {
		return "", err
	} else if found {
		return cached.ImageRef, nil
	}

	release := r.acquireKeyLock(rv.ID + "|" + variantKey + "|" + platform)
	defer release()

	if cached, found, err := r.lookupCached(ctx, rv.ID, variantKey, platform); err != nil {
		return "", err
	} else if found {
		return cached.ImageRef, nil
	}

	if r.synthesize == nil {
		return "", fmt.Errorf("%w: runtime variant synthesis is not configured", registry.ErrRuntimeVariantsUnsupported)
	}
	syn, err := r.synthesize(ctx, rv.ImageRef, platform, norm)
	if err != nil {
		return "", err
	}
	clis := syn.InstalledCLIs
	if clis == nil {
		clis = map[string]string{}
	}
	clisRaw, err := json.Marshal(clis)
	if err != nil {
		return "", fmt.Errorf("marshal variant installed clis: %w", err)
	}
	features := syn.Features
	if features == nil {
		features = []string{}
	}
	var saved sqlc.RuntimeVersionVariant
	if err := r.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		saved, err = q.UpsertRuntimeVersionVariant(ctx, sqlc.UpsertRuntimeVersionVariantParams{
			RuntimeVersionID: rv.ID,
			VariantKey:       variantKey,
			Platform:         platform,
			ImageRef:         syn.ImageRef,
			InstalledClis:    clisRaw,
			Features:         features,
		})
		return err
	}); err != nil {
		return "", fmt.Errorf("cache runtime variant %s/%s (%s): %w", rv.ID, variantKey, platform, err)
	}
	r.logger.InfoContext(ctx, "synthesized runtime variant base",
		"runtime_version_id", rv.ID, "variant_key", variantKey, "platform", platform, "image_ref", saved.ImageRef)
	return saved.ImageRef, nil
}

func (r *RuntimeVariantResolver) lookupCached(ctx context.Context, runtimeVersionID, variantKey, platform string) (sqlc.RuntimeVersionVariant, bool, error) {
	var out sqlc.RuntimeVersionVariant
	err := r.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		out, err = q.GetRuntimeVersionVariant(ctx, sqlc.GetRuntimeVersionVariantParams{
			RuntimeVersionID: runtimeVersionID,
			VariantKey:       variantKey,
			Platform:         platform,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.RuntimeVersionVariant{}, false, nil
	}
	if err != nil {
		return sqlc.RuntimeVersionVariant{}, false, fmt.Errorf("lookup runtime variant %s/%s (%s): %w", runtimeVersionID, variantKey, platform, err)
	}
	return out, true, nil
}
