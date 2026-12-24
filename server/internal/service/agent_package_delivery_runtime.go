package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type agentRuntimeTarget int

const (
	agentRuntimeDesired agentRuntimeTarget = iota
	agentRuntimeRunning
	agentRuntimePreview
)

type agentDeliveryRuntime struct {
	inventoryKnown bool
	blocked        bool
	runtimeVersionContext
	features  []string
	platforms []string
}

func sameImageObservation(before, current sqlc.AgentInstance) bool {
	return sameInstanceRun(before, current) && before.T3MigrationConfigSeq == current.T3MigrationConfigSeq &&
		before.T3MigrationBootEpoch == current.T3MigrationBootEpoch && before.SandboxImage == current.SandboxImage
}

func (rt *agentDeliveryRuntime) observeImage(versions map[string]string) {
	if versions != nil {
		rt.installedCLIs = versions
		rt.inventoryKnown = true
	}
}

func loadAgentDeliveryRuntime(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, target agentRuntimeTarget) (agentDeliveryRuntime, error) {
	rv, platforms, err := agentRuntimeMetadata(ctx, q, inst, target)
	if err != nil {
		return agentDeliveryRuntime{}, err
	}
	return deliveryRuntimeFromMetadata(rv, platforms)
}

func deliveryRuntimeFromMetadata(rv sqlc.RuntimeVersion, platforms []string) (agentDeliveryRuntime, error) {
	out := agentDeliveryRuntime{features: rv.Features, platforms: platforms, blocked: rv.Status == domain.RuntimeBlocked}
	out.version = rv.Version
	if len(rv.AgentConstraints) > 0 {
		if err := json.Unmarshal(rv.AgentConstraints, &out.constraints); err != nil {
			return out, fmt.Errorf("decode agent constraints of %s: %w", rv.ID, err)
		}
	}
	if len(rv.InstalledClis) > 0 {
		if err := json.Unmarshal(rv.InstalledClis, &out.installedCLIs); err != nil {
			return out, fmt.Errorf("decode CLI inventory of %s: %w", rv.ID, err)
		}
	}
	out.inventoryKnown = rv.InstalledClisKnown || len(out.installedCLIs) > 0
	return out, nil
}

func agentRuntimeRow(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, target agentRuntimeTarget) (sqlc.AgentInstance, sqlc.RuntimeVersion, error) {
	if target == agentRuntimePreview {
		preview, _, err := lifecycle.PreviewPending(ctx, q, inst)
		if err != nil {
			return inst, sqlc.RuntimeVersion{}, err
		}
		inst = preview
	}
	id := inst.RuntimeVersionID
	if target == agentRuntimeRunning {
		id = effectiveInstanceRuntimeVersionID(inst)
	}
	if id == "" {
		return inst, sqlc.RuntimeVersion{}, nil
	}
	rv, err := q.GetRuntimeVersionByID(ctx, id)
	return inst, rv, err
}

func agentRuntimeMetadata(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, target agentRuntimeTarget) (sqlc.RuntimeVersion, []string, error) {
	inst, rv, err := agentRuntimeRow(ctx, q, inst, target)
	if errors.Is(err, pgx.ErrNoRows) && inst.TenantID != "" {
		return sqlc.RuntimeVersion{}, nil, nil
	}
	if err != nil || inst.TenantID == "" || rv.ID == "" {
		return rv, nil, err
	}
	rv, platforms, err := agentRuntimeInventory(ctx, q, inst, target, rv)
	if rv.Status == domain.RuntimeBlocked {
		blocked := sqlc.RuntimeVersion{ID: rv.ID, Version: rv.Version, Status: rv.Status}
		if domain.RuntimeSupportsProviderHotReload(rv.Features) {
			blocked.Features = []string{domain.RuntimeFeatureProviderHotReload}
		}
		return blocked, nil, err
	}
	return rv, platforms, err
}

func agentRuntimeInventory(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, target agentRuntimeTarget, rv sqlc.RuntimeVersion) (sqlc.RuntimeVersion, []string, error) {
	platforms, err := agentPackagePlatforms(ctx, q, inst)
	if err != nil {
		return rv, nil, err
	}
	image := inst.Image
	retained := target == agentRuntimeRunning && inst.SandboxImage.Valid && inst.SandboxImage.String != "" &&
		(inst.SandboxImage.String != inst.Image || rv.ID != inst.RuntimeVersionID)
	if retained {
		image, platforms, err = retainedSandboxBase(ctx, q, inst, rv, platforms)
	} else if inst.CustomImageID.Valid || inst.CustomImageBuildID.Valid {
		image, platforms, err = agentCustomImageBase(ctx, q, inst, platforms, rv)
	}
	if err != nil {
		return rv, nil, err
	}
	if len(platforms) > 0 && image == rv.ImageRef && domain.ValidateImageRef(image) == nil {
		return rv, platforms, nil
	}
	rv.InstalledClis, rv.InstalledClisKnown = nil, false
	if !retained && image == "" && !inst.TargetID.Valid && !inst.NodeID.Valid && !inst.CustomImageID.Valid && !inst.CustomImageBuildID.Valid {
		return rv, platforms, nil
	}
	rv.Features = nil
	if len(platforms) == 0 || domain.ValidateImageRef(image) != nil {
		return rv, platforms, nil
	}
	variants, err := q.ListRuntimeVersionVariants(ctx, rv.ID)
	if err != nil {
		return rv, nil, err
	}
	if variant, ok := matchingAgentVariant(variants, image, platforms); ok {
		rv.InstalledClis, rv.InstalledClisKnown = variant.InstalledClis, true
		rv.Features = variant.Features
	}
	return rv, platforms, nil
}

func retainedSandboxBase(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rv sqlc.RuntimeVersion, platforms []string) (string, []string, error) {
	image := inst.SandboxImage.String
	if image == rv.ImageRef || domain.ValidateImageRef(image) != nil || !inst.SandboxRuntimeVersionID.Valid || inst.SandboxRuntimeVersionID.String == "" {
		return image, platforms, nil
	}
	bases, err := q.ListRetainedSandboxBases(ctx, sqlc.ListRetainedSandboxBasesParams{
		TenantID: inst.TenantID, ProjectID: inst.ProjectID, RuntimeVersionID: rv.ID, ImageRef: image,
	})
	if err != nil {
		return "", nil, err
	}
	if len(bases) == 0 {
		return image, platforms, nil
	}
	if len(bases) != 1 {
		return "", nil, nil
	}
	return customBaseForPlatform(bases[0].BaseImageRef, bases[0].Platform, platforms)
}

func agentCustomImageBase(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, platforms []string, rv sqlc.RuntimeVersion) (string, []string, error) {
	if !inst.CustomImageID.Valid || !inst.CustomImageBuildID.Valid || len(platforms) == 0 {
		return "", nil, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if img.ProjectID.Valid && img.ProjectID.String != inst.ProjectID {
		return "", nil, nil
	}
	b, err := q.GetEnsureImageBuild(ctx, sqlc.GetEnsureImageBuildParams{
		TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String, CustomImageID: inst.CustomImageID.String, RuntimeVersionID: rv.ID,
		ImageRef: inst.Image, InstanceID: inst.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if b.CustomImageID != inst.CustomImageID.String || b.RuntimeVersionID != rv.ID || b.ImageRef != inst.Image ||
		(b.ProjectID.Valid && b.ProjectID.String != inst.ProjectID) || domain.ValidateImageRef(b.ImageRef) != nil {
		return "", nil, nil
	}
	return customBaseForPlatform(b.BaseImageRef, b.Platform, platforms)
}

func customBaseForPlatform(base, buildPlatform string, platforms []string) (string, []string, error) {
	platform := agentArtifactPlatform(buildPlatform)
	if platform == "" || !slices.Contains(platforms, platform) || domain.ValidateImageRef(base) != nil {
		return "", nil, nil
	}
	return base, []string{platform}, nil
}

func agentArtifactPlatform(platform string) string {
	switch platform {
	case domain.PlatformAMD64:
		return "linux-x64"
	case domain.PlatformARM64:
		return "linux-arm64"
	}
	return ""
}

func matchingAgentVariant(variants []sqlc.RuntimeVersionVariant, image string, platforms []string) (sqlc.RuntimeVersionVariant, bool) {
	var match sqlc.RuntimeVersionVariant
	covered := map[string]bool{}
	for _, v := range variants {
		platform := agentArtifactPlatform(v.Platform)
		if v.ImageRef != image || !slices.Contains(platforms, platform) {
			continue
		}
		if len(covered) > 0 && (!bytes.Equal(match.InstalledClis, v.InstalledClis) || !slices.Equal(match.Features, v.Features)) {
			return sqlc.RuntimeVersionVariant{}, false
		}
		match = v
		covered[platform] = true
	}
	return match, coversPlatforms(platforms, func(p string) bool { return covered[p] })
}

func agentDeliveryDrivers(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (map[string]bool, error) {
	onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, err
	}
	policy, err := resolveInstanceProviderPolicy(ctx, q, inst.TenantID, nil, onPool)
	if err != nil {
		return nil, err
	}
	drivers := map[string]bool{}
	for _, dp := range policy.driverPolicies {
		drivers[dp.Driver] = true
	}
	for _, driver := range policy.personalLoginDrivers {
		drivers[driver] = true
	}
	return drivers, nil
}
