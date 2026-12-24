package service

import (
	"context"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const personalGrant = "personal"

func (d *delivery) capabilityGrants(caps *runtimeagent.Capabilities) []string {
	grants := caps.MCPGrants()
	if !caps.ManagedOnly {
		grants = append(grants, personalGrant)
	}
	for _, plugin := range caps.Plugins {
		key := capKey(domain.CapabilityPlugin, plugin.ID)
		grants = append(grants, key)
		for _, ref := range d.pluginSecretRefs[plugin.ID] {
			if id, _, ok := strings.Cut(ref, "@"); ok && id != "" {
				grants = append(grants, capKey("secret", id), key+":secret:"+ref)
			}
		}
	}
	slices.Sort(grants)
	return slices.Compact(grants)
}

func (d *delivery) trackLegacyMCPGrants(ctx context.Context, caps *runtimeagent.Capabilities) error {
	inst := d.inst
	if len(caps.MCP) == 0 || (inst.CapabilityDesiredGrants == nil && inst.CapabilitySyncRevision > 0) {
		return nil
	}
	grants := append(caps.MCPGrants(), inst.CapabilityDesiredGrants...)
	slices.Sort(grants)
	grants = slices.Compact(grants)
	if slices.Equal(inst.CapabilityDesiredGrants, grants) {
		return nil
	}
	n, err := d.q.TrackLegacyMCPGrants(ctx, sqlc.TrackLegacyMCPGrantsParams{
		TenantID: inst.TenantID, ID: inst.ID, Grants: grants,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return runtimeagent.ErrStaleCapabilities
	}
	return d.s.audit.Record(ctx, d.q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "trackLegacyMCPGrants",
		ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"revision": caps.Revision, "count": len(grants)},
	})
}

func grantsWithdrawn(applied, desired []string) bool {
	if applied == nil {
		return true
	}
	for _, grant := range applied {
		if _, found := slices.BinarySearch(desired, grant); !found {
			return true
		}
	}
	return false
}
