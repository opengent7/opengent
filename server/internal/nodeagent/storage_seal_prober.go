package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const nodeStorageSealMode = "local_digest_readonly"

type storageSealInspector interface {
	InspectInstanceStorageReadOnly(ctx context.Context, req docker.StorageSealProbeRequest) (docker.StorageSealProbeResult, error)
}

type ProviderStorageSealProber struct {
	prov Provider
}

var _ StorageSealProber = (*ProviderStorageSealProber)(nil)

func NewProviderStorageSealProber(prov Provider) *ProviderStorageSealProber {
	return &ProviderStorageSealProber{prov: prov}
}

func (p *ProviderStorageSealProber) InspectInstanceResourcesReadOnly(
	ctx context.Context,
	req *tunnelv1.ProbeInstanceStorageSealRequest,
) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if req == nil || strings.TrimSpace(req.GetInstanceId()) == "" {
		return nil, errors.New("instance_id is required")
	}
	if p == nil || p.prov == nil {
		return nil, errors.New("node provider is not configured")
	}
	inspector, ok := p.prov.(storageSealInspector)
	if !ok {
		return nil, errors.New("node provider does not support read-only storage seal inspection")
	}
	snap, err := inspector.InspectInstanceStorageReadOnly(ctx, docker.StorageSealProbeRequest{
		TenantID:               req.GetTenantId(),
		ProjectID:              req.GetProjectId(),
		InstanceID:             req.GetInstanceId(),
		ExpectedDataGeneration: req.GetExpectedDataGeneration(),
		ExpectedDataOwnerOpID:  req.GetExpectedDataOwnerOpId(),
	})
	if err != nil {
		return nil, fmt.Errorf("inspect node instance storage %s: %w", req.GetInstanceId(), err)
	}
	allAbsent := snap.AllObjectsAbsent && !snap.StorageExists && !snap.ContainerExists && snap.ContainerID == ""
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:         req.GetRequestId(),
		Ok:                true,
		StorageSealMode:   nodeStorageSealMode,
		PvcExists:         snap.StorageExists,
		AllObjectsAbsent:  allAbsent,
		CrDataGeneration:  snap.DataGeneration,
		CrDataOwnerOpId:   snap.DataOwnerOpID,
		OwnershipVerified: snap.OwnershipVerified && !allAbsent,
		CurrentPodUid:     snap.ContainerID,
	}, nil
}
