package docker

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

type StorageSealProbeRequest struct {
	TenantID               string
	ProjectID              string
	InstanceID             string
	ExpectedDataGeneration int32
	ExpectedDataOwnerOpID  string
}

type StorageSealProbeResult struct {
	ContainerExists   bool
	ContainerRunning  bool
	ContainerID       string
	StorageExists     bool
	AllObjectsAbsent  bool
	DataGeneration    int32
	DataOwnerOpID     string
	OwnershipVerified bool
}

func (p *Provider) InspectInstanceStorageReadOnly(ctx context.Context, req StorageSealProbeRequest) (StorageSealProbeResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return StorageSealProbeResult{}, err
		}
	}
	if p == nil || p.cli == nil {
		return StorageSealProbeResult{}, errors.New("docker client is not configured")
	}
	if strings.TrimSpace(req.InstanceID) == "" || req.InstanceID != strings.TrimSpace(req.InstanceID) || !dataID.MatchString(req.InstanceID) {
		return StorageSealProbeResult{}, errors.New("invalid instance_id")
	}
	if req.TenantID != "" && !dataID.MatchString(req.TenantID) {
		return StorageSealProbeResult{}, errors.New("invalid tenant_id")
	}
	if req.ExpectedDataGeneration < 0 {
		return StorageSealProbeResult{}, errors.New("expected_data_generation must be non-negative")
	}

	var (
		c               container.InspectResponse
		containerExists bool
	)
	cRes, err := p.cli.ContainerInspect(ctx, containerName(req.InstanceID), client.ContainerInspectOptions{})
	if err == nil {
		c = cRes.Container
		containerExists = true
	} else if !errdefs.IsNotFound(err) {
		return StorageSealProbeResult{}, fmt.Errorf("inspect container %s: %w", req.InstanceID, err)
	}

	volNames := [2]string{homeVolume(req.InstanceID), workVolume(req.InstanceID)}
	var (
		vols     [2]volume.Volume
		volFound [2]bool
	)
	for i, name := range volNames {
		vRes, verr := p.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
		if verr == nil {
			vols[i] = vRes.Volume
			volFound[i] = true
			continue
		}
		if !errdefs.IsNotFound(verr) {
			return StorageSealProbeResult{}, fmt.Errorf("inspect volume %s: %w", name, verr)
		}
	}

	storageExists := volFound[0] || volFound[1]
	allAbsent := !containerExists && !storageExists
	out := StorageSealProbeResult{
		ContainerExists:  containerExists,
		StorageExists:    storageExists,
		AllObjectsAbsent: allAbsent,
	}
	if containerExists {
		out.ContainerID = c.ID
		out.ContainerRunning = statusOf(req.InstanceID, c.State).State == StateRunning
	}

	var metaLabels map[string]string
	switch {
	case volFound[0] && hasDataLabels(vols[0].Labels):
		metaLabels = vols[0].Labels
	case volFound[1] && hasDataLabels(vols[1].Labels):
		metaLabels = vols[1].Labels
	case containerExists && c.Config != nil && hasDataLabels(c.Config.Labels):
		metaLabels = c.Config.Labels
	}
	if metaLabels != nil {
		if gen, ok := parseDataGenerationLabel(metaLabels[LabelDataGeneration]); ok {
			out.DataGeneration = gen
		}
		out.DataOwnerOpID = metaLabels[LabelDataOwnerOpID]
	}

	if allAbsent {
		return out, nil
	}
	out.OwnershipVerified = p.verifyDockerStorageOwnership(req, containerExists, c, volFound, vols, volNames)
	return out, nil
}

func parseDataGenerationLabel(raw string) (int32, bool) {
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || v < 0 {
		return 0, false
	}
	return int32(v), true
}

func (p *Provider) verifyDockerStorageOwnership(
	req StorageSealProbeRequest,
	containerExists bool,
	c container.InspectResponse,
	volFound [2]bool,
	vols [2]volume.Volume,
	volNames [2]string,
) bool {
	if !volFound[0] || !volFound[1] {
		return false
	}
	var tenantID string
	for i, v := range vols {
		if v.Name != volNames[i] || v.Driver != "local" || v.Scope != "local" || len(v.Options) != 0 {
			return false
		}
		vTenant := v.Labels[LabelTenant]
		if vTenant == "" || !p.managed(v.Labels, Spec{InstanceID: req.InstanceID, TenantID: vTenant}) {
			return false
		}
		if req.TenantID != "" && vTenant != req.TenantID {
			return false
		}
		if i == 0 {
			tenantID = vTenant
		} else if vTenant != tenantID {
			return false
		}
	}

	volProtected := hasDataLabels(vols[0].Labels) || hasDataLabels(vols[1].Labels)
	var (
		pairKey  string
		volGen   int32
		volOwner string
	)
	if volProtected {
		pairKey = vols[0].Labels[LabelDataPair]
		volOwner = vols[0].Labels[LabelDataOwnerOpID]
		var ok bool
		volGen, ok = parseDataGenerationLabel(vols[0].Labels[LabelDataGeneration])
		if !ok || pairKey == "" || volOwner == "" {
			return false
		}
		want := dataGrant{generation: volGen, owner: volOwner, pair: pairKey}
		for i, v := range vols {
			if !want.matches(v.Labels) || v.Labels[LabelDataKind] != dataKinds[i] {
				return false
			}
		}
		if req.ExpectedDataGeneration > 0 && volGen != req.ExpectedDataGeneration {
			return false
		}
		if req.ExpectedDataOwnerOpID != "" && volOwner != req.ExpectedDataOwnerOpID {
			return false
		}
	} else if req.ExpectedDataGeneration > 0 || req.ExpectedDataOwnerOpID != "" {
		return false
	}

	if containerExists {
		if c.ID == "" || c.Config == nil {
			return false
		}
		if !p.managed(c.Config.Labels, Spec{InstanceID: req.InstanceID, TenantID: tenantID}) {
			return false
		}
		if !hasExpectedVolumeMounts(c.Mounts, volNames[0], volNames[1]) {
			return false
		}
		cProtected := hasDataLabels(c.Config.Labels)
		if volProtected {
			want := dataGrant{generation: volGen, owner: volOwner, pair: pairKey}
			if !want.matches(c.Config.Labels) {
				return false
			}
		} else if cProtected {
			return false
		}
	}
	return true
}

func hasExpectedVolumeMounts(mounts []container.MountPoint, homeVol, workVol string) bool {
	want := map[string]string{"/home/agent": homeVol, "/workspace": workVol}
	for _, m := range mounts {
		if m.Destination != "/home/agent" && m.Destination != "/workspace" {
			continue
		}
		if m.Type != mount.TypeVolume || m.Name == "" || m.Name != want[m.Destination] || !m.RW {
			return false
		}
		delete(want, m.Destination)
	}
	return len(want) == 0
}
