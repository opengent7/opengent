package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestPolicyApplicationPendingInputs(t *testing.T) {
	for _, tc := range []struct {
		name              string
		desired           int64
		synced            int64
		capabilityRestart bool
		modelRestart      bool
		want              string
	}{
		{"legacy desired revision", 0, 3, false, false, "loaded"},
		{"current receipt", 3, 3, false, false, "loaded"},
		{"new capability revision", 4, 3, false, false, "pending"},
		{"new revision with restart", 4, 3, true, false, "pending"},
		{"nonzero desired behind applied", 2, 3, false, false, "pending"},
		{"capability restart", 3, 3, true, false, "pending"},
		{"model restart", 3, 3, false, true, "pending"},
		{"both restarts", 3, 3, true, true, "pending"},
		{"legacy model restart", 0, 3, false, true, "pending"},
		{"previous receipt after sync", 4, 4, false, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := currentPolicyInstance(t)
			inst.CapabilityDesiredRevision = tc.desired
			inst.CapabilitySyncRevision = tc.synced
			if tc.capabilityRestart {
				inst.CapabilityRestartRequiredAt = ts(time.Now())
			}
			if tc.modelRestart {
				inst.ModelRestartRequiredAt = ts(time.Now())
			}
			var receipt domain.PolicyReceipt
			require.NoError(t, json.Unmarshal(inst.PolicyReceipt, &receipt))
			projection := runtimeagent.Expanded{
				ManagedProjection: &domain.ManagedProjection{NormalizedDigest: receipt.NormalizedDigest},
				ManagedPolicy:     []byte("{}"),
			}
			inst.AppliedManagedPolicyDigest = projection.ManagedPolicyDigest()
			inst.DesiredManagedPolicyDigest = inst.AppliedManagedPolicyDigest
			status := &runtimeagent.StatusResponse{
				ManagedPolicy: true, Ready: true, RuntimeRunning: true, ConfigApplied: true,
				PolicyReceipt: &receipt, AppliedPolicyRunOpID: receipt.RunOpID,
				ManagedPolicyDigest: inst.AppliedManagedPolicyDigest,
			}
			list := newInstanceViews([]sqlc.AgentInstance{inst})
			detail := newInstanceView(inst)
			require.Equal(t, tc.capabilityRestart, detail.CapabilityRestartRequiredAt != nil)
			require.Equal(t, tc.modelRestart, detail.ModelRestartRequiredAt != nil)
			for path, view := range map[string]*PolicyApplicationView{
				"list":    list[0].PolicyApplication(),
				"detail":  detail.PolicyApplication(),
				"preview": previewPolicyApplication(inst, status, projection),
			} {
				assert.Equal(t, tc.want, view.State, path)
				if tc.want != "loaded" {
					assert.Empty(t, view.PolicyReceipt, path)
				}
			}
			if tc.want == "pending" {
				absent := previewPolicyApplication(inst, nil, projection)
				assert.Equal(t, "pending", absent.State)
				receipt.Loaded = false
				receipt.Failures = []string{"reload_failed"}
				failed := previewPolicyApplication(inst, status, projection)
				assert.Equal(t, "pending", failed.State)
				require.Empty(t, failed.PolicyReceipt)
			}
		})
	}
}
