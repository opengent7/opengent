package systemd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func (p *Provider) InspectInstanceStorageReadOnly(ctx context.Context, req docker.StorageSealProbeRequest) (docker.StorageSealProbeResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return docker.StorageSealProbeResult{}, err
		}
	}
	if p == nil {
		return docker.StorageSealProbeResult{}, errors.New("systemd provider is not configured")
	}
	if strings.TrimSpace(req.InstanceID) == "" || req.InstanceID != strings.TrimSpace(req.InstanceID) || !safeID.MatchString(req.InstanceID) {
		return docker.StorageSealProbeResult{}, errors.New("invalid instance_id")
	}
	if req.TenantID != "" && !safeID.MatchString(req.TenantID) {
		return docker.StorageSealProbeResult{}, errors.New("invalid tenant_id")
	}
	if req.ExpectedDataGeneration < 0 {
		return docker.StorageSealProbeResult{}, errors.New("expected_data_generation must be non-negative")
	}

	r, tracked, err := p.readRecordReadOnly(req.InstanceID)
	if err != nil {
		return docker.StorageSealProbeResult{}, err
	}

	unitName := UnitName(req.InstanceID)
	unitPath := filepath.Join(p.o.UnitDir, unitName)
	unitFileExists, err := pathExistsLstat(unitPath)
	if err != nil {
		return docker.StorageSealProbeResult{}, fmt.Errorf("stat unit %s: %w", unitPath, err)
	}

	dir := p.instanceDir(req.InstanceID)
	dirExists, err := pathExistsLstat(dir)
	if err != nil {
		return docker.StorageSealProbeResult{}, fmt.Errorf("stat instance dir %s: %w", dir, err)
	}

	bootstrapExists, err := pathExistsLstat(p.bootstrapEnvPath(req.InstanceID))
	if err != nil {
		return docker.StorageSealProbeResult{}, fmt.Errorf("stat bootstrap env for %s: %w", req.InstanceID, err)
	}

	states, err := p.unitStates(ctx, []string{unitName})
	if err != nil {
		return docker.StorageSealProbeResult{}, fmt.Errorf("inspect unit %s: %w", unitName, err)
	}
	st := states[unitName]
	unitActive := !isInactiveUnitState(st.activeState)
	running := st.activeState == "active" || st.activeState == "activating" || st.activeState == "reloading"

	var containerID string
	if unitActive {
		containerID = st.invocationID
		if containerID == "" {
			containerID = unitName
		}
	}

	allAbsent := !tracked && !unitFileExists && !dirExists && !bootstrapExists && !unitActive
	out := docker.StorageSealProbeResult{
		ContainerExists:  unitActive || unitFileExists,
		ContainerRunning: running,
		ContainerID:      containerID,
		StorageExists:    dirExists,
		AllObjectsAbsent: allAbsent,
	}
	if tracked && r.Data != nil {
		out.DataGeneration = r.Data.Generation
		out.DataOwnerOpID = r.Data.Owner
	}
	if allAbsent {
		return out, nil
	}
	out.OwnershipVerified = p.verifySystemdStorageOwnership(req, tracked, r, dirExists, dir)
	return out, nil
}

func (p *Provider) readRecordReadOnly(instanceID string) (record, bool, error) {
	b, err := readOwnedFile(p.stateFile, 16<<20)
	if errors.Is(err, fs.ErrNotExist) {
		r, ok := p.lookup(instanceID)
		return r, ok, nil
	}
	if err != nil {
		return record{}, false, fmt.Errorf("read systemd allocation state: %w", err)
	}
	var records map[string]record
	if err := json.Unmarshal(b, &records); err != nil || records == nil {
		return record{}, false, fmt.Errorf("invalid systemd allocation state in %s", p.stateFile)
	}
	r, ok := records[instanceID]
	return r, ok, nil
}

func pathExistsLstat(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (p *Provider) verifySystemdStorageOwnership(req docker.StorageSealProbeRequest, tracked bool, r record, dirExists bool, dir string) bool {
	if !tracked || !dirExists {
		return false
	}
	if r.Slot < 0 || r.Slot >= p.o.MaxInstances || r.TenantID == "" || r.Staged != "" {
		return false
	}
	if req.TenantID != "" && r.TenantID != req.TenantID {
		return false
	}
	if err := checkDir(filepath.Dir(dir)); err != nil {
		return false
	}
	if err := checkDir(dir); err != nil {
		return false
	}
	if r.Data != nil {
		d := r.Data
		if d.Instance != req.InstanceID || d.Tenant != r.TenantID || d.Slot != r.Slot || d.Owner == "" {
			return false
		}
		if req.ExpectedDataGeneration > 0 && d.Generation != req.ExpectedDataGeneration {
			return false
		}
		if req.ExpectedDataOwnerOpID != "" && d.Owner != req.ExpectedDataOwnerOpID {
			return false
		}
		return verifyData(dir, *d) == nil
	}
	if req.ExpectedDataGeneration > 0 || req.ExpectedDataOwnerOpID != "" {
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, dataOwnerFile)); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	_, err := inspectData(dir, dataOwnership{})
	return err == nil
}
