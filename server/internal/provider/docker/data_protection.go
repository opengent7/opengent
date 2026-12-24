package docker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/provider"
)

const (
	LabelDataProtected  = "opengent.data_protected"
	LabelDataGeneration = "opengent.data_generation"
	LabelDataOwnerOpID  = "opengent.data_owner_op_id"
	LabelDataPair       = "opengent.data_pair"
	LabelDataKind       = "opengent.data_kind"
)

var dataKinds = [2]string{"home", "workspace"}

var dataID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func (p *Provider) EnsureWithDataProtection(ctx context.Context, spec Spec, generation int32, ownerOpID string, allowCreate bool) (string, bool, error) {
	if generation < 0 || !dataID.MatchString(ownerOpID) || !dataID.MatchString(spec.InstanceID) || !dataID.MatchString(spec.TenantID) || (allowCreate && spec.InPlaceIdentityRepair) {
		return "", false, provider.ErrDataAuthorization
	}
	spec.data = &dataGrant{generation: generation, owner: ownerOpID, create: allowCreate}
	id, err := p.EnsureWithID(ctx, spec)
	return id, err == nil, err
}

func (*Provider) SupportsInPlaceIdentityRepair() bool { return true }

type dataGrant struct {
	generation int32
	owner      string
	create     bool
	pair       string
}

func dataError(reason string) error {
	return fmt.Errorf("%w: %s; verify or restore the original Docker data volumes", provider.ErrDataAuthorization, reason)
}

func (p *Provider) managed(labels map[string]string, spec Spec) bool {
	return labels[LabelManaged] == "true" && labels[LabelInstance] == spec.InstanceID && labels[LabelTenant] == spec.TenantID && p.inScope(labels)
}

func (d *dataGrant) label(labels map[string]string) {
	labels[LabelDataProtected] = "true"
	labels[LabelDataOwnerOpID] = d.owner
	labels[LabelDataGeneration] = strconv.FormatInt(int64(d.generation), 10)
	labels[LabelDataPair] = d.pair
}

func (d *dataGrant) matches(labels map[string]string) bool {
	return labels[LabelDataProtected] == "true" && labels[LabelDataOwnerOpID] == d.owner && labels[LabelDataGeneration] == strconv.FormatInt(int64(d.generation), 10) && labels[LabelDataPair] == d.pair && d.pair != ""
}

func hasDataLabels(labels map[string]string) bool {
	for _, k := range []string{LabelDataProtected, LabelDataGeneration, LabelDataOwnerOpID, LabelDataPair, LabelDataKind} {
		if _, ok := labels[k]; ok {
			return true
		}
	}
	return false
}

func (p *Provider) inspectPair(ctx context.Context, spec Spec) ([2]volume.Volume, error) {
	var pair [2]volume.Volume
	for i, name := range []string{homeVolume(spec.InstanceID), workVolume(spec.InstanceID)} {
		res, err := p.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return pair, fmt.Errorf("inspect Docker data volume: %w", err)
		}
		v := res.Volume
		if v.Name != name || v.Driver != "local" || v.Scope != "local" || len(v.Options) != 0 || !p.managed(v.Labels, spec) {
			return pair, dataError("unexpected volume driver or owner")
		}
		pair[i] = v
	}
	if (pair[0].Name == "") != (pair[1].Name == "") {
		return pair, dataError("incomplete home/workspace pair")
	}
	return pair, nil
}

func (p *Provider) ensureDataVolumes(ctx context.Context, spec Spec, existing *container.InspectResponse) error {
	pair, err := p.inspectPair(ctx, spec)
	if err != nil {
		return err
	}
	d := spec.data
	if pair[0].Name == "" {
		if existing != nil || spec.InPlaceIdentityRepair || (d != nil && !d.create) {
			return dataError("missing home/workspace pair")
		}
		labels := p.scoped(map[string]string{LabelManaged: "true", LabelInstance: spec.InstanceID, LabelTenant: spec.TenantID})
		if d != nil {
			d.pair = rand.Text()
			d.label(labels)
		}
		for i, name := range []string{homeVolume(spec.InstanceID), workVolume(spec.InstanceID)} {
			if d != nil {
				labels[LabelDataKind] = dataKinds[i]
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			v, err := p.cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: labels})
			if err != nil {
				return fmt.Errorf("create Docker volume %s: %w", name, err)
			}
			if v.Volume.Name != name || !maps.Equal(v.Volume.Labels, labels) {
				return dataError("concurrent volume creation conflict")
			}
		}
		pair, err = p.inspectPair(ctx, spec)
		if err != nil {
			return err
		}
		if pair[0].Name == "" {
			return dataError("new volumes disappeared")
		}
	}
	if err := verifyVolumePair(spec, pair, existing); err != nil {
		return err
	}
	if existing != nil && d != nil {
		return requireDataMounts(*existing, spec, true)
	}
	return nil
}

func verifyVolumePair(spec Spec, pair [2]volume.Volume, existing *container.InspectResponse) error {
	d := spec.data
	if d == nil {
		if hasDataLabels(pair[0].Labels) || hasDataLabels(pair[1].Labels) {
			return dataError("protected volumes require a protected request")
		}
		return nil
	}
	key := pair[0].Labels[LabelDataPair]
	if !hasDataLabels(pair[0].Labels) && !hasDataLabels(pair[1].Labels) {
		if d.create || (existing == nil && d.pair == "") || pair[0].CreatedAt == "" || pair[1].CreatedAt == "" {
			return dataError("legacy volumes lack a managed container binding")
		}
		key = fmt.Sprintf("legacy-%x", sha256.Sum256([]byte(pair[0].CreatedAt+"/"+pair[1].CreatedAt)))
	} else {
		expected := *d
		expected.pair = key
		for i, v := range pair {
			if !expected.matches(v.Labels) || v.Labels[LabelDataKind] != dataKinds[i] {
				return dataError("volume generation, pair or owner mismatch")
			}
		}
	}
	if d.pair != "" && d.pair != key {
		return dataError("volume pair changed")
	}
	d.pair = key
	return nil
}

func requireDataMounts(c container.InspectResponse, spec Spec, allowLegacy bool) error {
	labels := c.Config.Labels
	legacy := allowLegacy && !hasDataLabels(labels) && !spec.data.create && strings.HasPrefix(spec.data.pair, "legacy-")
	if !spec.data.matches(labels) && !legacy {
		return dataError("container data binding mismatch")
	}
	want := map[string]string{"/home/agent": homeVolume(spec.InstanceID), "/workspace": workVolume(spec.InstanceID)}
	for _, m := range c.Mounts {
		if m.Destination != "/home/agent" && m.Destination != "/workspace" {
			continue
		}
		if m.Type != mount.TypeVolume || m.Name == "" || m.Name != want[m.Destination] || !m.RW {
			return dataError("unexpected home/workspace mount")
		}
		delete(want, m.Destination)
	}
	if len(want) != 0 {
		return dataError("missing home/workspace mount")
	}
	return nil
}

func (p *Provider) verifyData(ctx context.Context, spec Spec, cid string) error {
	if spec.data == nil {
		return nil
	}
	res, err := p.cli.ContainerInspect(ctx, cid, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect protected container: %w", err)
	}
	c := res.Container
	if cid == "" || c.ID != cid || c.Config == nil || !p.managed(c.Config.Labels, spec) {
		return dataError("container ownership changed")
	}
	if err := requireDataMounts(c, spec, spec.InPlaceIdentityRepair); err != nil {
		return err
	}
	pair, err := p.inspectPair(ctx, spec)
	if err != nil {
		return err
	}
	if pair[0].Name == "" {
		return dataError("both volumes disappeared")
	}
	return verifyVolumePair(spec, pair, &c)
}
