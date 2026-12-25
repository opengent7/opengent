package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestObserveAgentVersions(t *testing.T) {
	const version = "0.162.1"
	ready := runtimeagent.ACPAgentStatus{Key: "codex", Version: version, State: runtimeagent.ACPReady}
	pkg := runtimeagent.AgentPackageStatus{Key: "codex", Version: version, State: runtimeagent.AgentPackageReady}
	for _, tc := range []struct {
		name                         string
		change                       func(*runtimeagent.StatusResponse)
		wantDelivered, wantInstalled string
	}{
		{"override ready", nil, version, version},
		{"installed build", func(st *runtimeagent.StatusResponse) {
			st.CLIOverrides[0].Version = "8.1.0+aaa"
		}, "8.1.0+aaa", "8.1.0+aaa"},
		{"override failed", func(st *runtimeagent.StatusResponse) { st.CLIOverrides[0].State = runtimeagent.ACPInstallFailed }, version, ""},
		{"unknown state", func(st *runtimeagent.StatusResponse) { st.CLIOverrides[0].State = "pending" }, "", ""},
		{"missing state", func(st *runtimeagent.StatusResponse) { st.CLIOverrides[0].State = "" }, "", ""},
		{"package ready", func(st *runtimeagent.StatusResponse) {
			st.CLIOverrides = nil
			st.AgentPackages = []runtimeagent.AgentPackageStatus{pkg}
		}, version, version},
		{"package missing", func(st *runtimeagent.StatusResponse) {
			st.CLIOverrides = nil
			st.AgentPackages = []runtimeagent.AgentPackageStatus{pkg}
			st.AgentPackages[0].State = runtimeagent.AgentPackageMissing
		}, version, ""},
		{"unknown package", func(st *runtimeagent.StatusResponse) {
			st.CLIOverrides = nil
			st.AgentPackages = []runtimeagent.AgentPackageStatus{pkg}
			st.AgentPackages[0].State = "other"
		}, "", ""},
		{"ambiguous", func(st *runtimeagent.StatusResponse) { st.AgentPackages = []runtimeagent.AgentPackageStatus{pkg} }, "", ""},
		{"duplicate", func(st *runtimeagent.StatusResponse) { st.CLIOverrides = append(st.CLIOverrides, ready) }, "", ""},
		{"other key", func(st *runtimeagent.StatusResponse) { st.CLIOverrides[0].Key = "other" }, "", ""},
		{"invalid", func(st *runtimeagent.StatusResponse) { st.CLIOverrides[0].Version = "bad/version" }, "", ""},
		{"oversize", func(st *runtimeagent.StatusResponse) { st.CLIOverrides[0].Version = strings.Repeat("1", 65) }, "", ""},
		{"wrong run", func(st *runtimeagent.StatusResponse) { st.ObservedRunOpID = "earlier" }, "", ""},
		{"draining another run", func(st *runtimeagent.StatusResponse) { st.DrainRunID = "earlier" }, "", ""},
		{"old epoch", func(st *runtimeagent.StatusResponse) { st.OgInitBootEpoch = "earlier" }, "", ""},
		{"previous process", func(st *runtimeagent.StatusResponse) { st.ObservedProcessBootID-- }, "", ""},
		{"replayed boot", func(st *runtimeagent.StatusResponse) { st.ObservedProcessBootID--; st.CurrentProcessBootID-- }, "", ""},
		{"old seq", func(st *runtimeagent.StatusResponse) { st.ObservedConfigSeq-- }, "", ""},
		{"future seq", func(st *runtimeagent.StatusResponse) { st.ObservedConfigSeq++ }, "", ""},
		{"stopped", func(st *runtimeagent.StatusResponse) { st.RuntimeRunning = false }, "", ""},
		{"config pending", func(st *runtimeagent.StatusResponse) { st.ConfigApplied = false }, "", ""},
		{"proxy pending", func(st *runtimeagent.StatusResponse) { st.CredentialProxy = runtimeagent.CredentialProxyPending }, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := currentPolicyInstance(t)
			in.T3MigrationMaxSeenBootID = 3
			svc := InstanceService{}
			svc.conn.RuntimeStatus = func(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				if _, ok := ctx.Deadline(); !ok || inst.TenantID != in.TenantID || inst.ID != in.ID {
					t.Fatal("unbounded or incorrectly scoped status read")
				}
				st := runtimeagent.StatusResponse{
					ConfigApplied: true, RuntimeRunning: true, ObservedRunOpID: in.RuntimeRunOpID.String, DrainRunID: in.RuntimeRunOpID.String,
					OgInitBootEpoch: in.T3MigrationBootEpoch, ObservedConfigSeq: in.T3MigrationConfigSeq,
					CurrentProcessBootID: 3, ObservedProcessBootID: 3, CLIOverrides: []runtimeagent.ACPAgentStatus{ready},
				}
				if tc.change != nil {
					tc.change(&st)
				}
				return st, nil
			}
			out := AgentVersionChoice{MemberVersionChoice: true, Agents: []AgentVersionChoiceAgent{{Key: "codex", Selected: "0.161.0"}}}
			ctx := t3HumanCtx(in.OwnerID, false, in.TenantID, authz.Member)
			if !svc.canObserveAgentVersions(ctx, in, out) {
				t.Fatal("owner observation disabled")
			}
			applyAgentVersionObservation(currentRuntimeObservation(ctx, in, svc.conn.RuntimeStatus), &out, false)
			got := out.Agents[0]
			if got.Delivered != tc.wantDelivered || got.Installed != tc.wantInstalled || got.Selected != "0.161.0" {
				t.Fatalf("delivered=%q installed=%q selected=%q", got.Delivered, got.Installed, got.Selected)
			}
		})
	}
}

func TestObserveAgentVersionsScope(t *testing.T) {
	in := currentPolicyInstance(t)
	for _, tc := range []struct {
		name, user, state string
		enabled, wantRead bool
	}{
		{"other member", "usr_other", "running", true, false},
		{"no user", "", "running", true, false},
		{"no session", in.OwnerID, "running", true, false},
		{"API token", in.OwnerID, "running", true, false},
		{"disabled", in.OwnerID, "running", false, false},
		{"stopped", in.OwnerID, "stopped", true, false},
		{"read unavailable", in.OwnerID, "running", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := in
			inst.State = tc.state
			read := false
			svc := InstanceService{}
			svc.conn.RuntimeStatus = func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
				read = true
				return runtimeagent.StatusResponse{}, errors.New("offline")
			}
			out := AgentVersionChoice{MemberVersionChoice: tc.enabled, Agents: []AgentVersionChoiceAgent{{Key: "codex"}}}
			id := auth.Identity{UserID: tc.user, SessionID: "ses_owner"}
			switch tc.name {
			case "no session":
				id.SessionID = ""
			case "API token":
				id.TokenID = "tok_read"
			}
			ctx := auth.WithIdentity(t.Context(), id)
			if svc.canObserveAgentVersions(ctx, inst, out) {
				applyAgentVersionObservation(currentRuntimeObservation(ctx, inst, svc.conn.RuntimeStatus), &out, false)
			}
			if read != tc.wantRead || out.Agents[0].Delivered != "" || out.Agents[0].Installed != "" {
				t.Fatalf("read=%t unexpected status", read)
			}
		})
	}
}

func TestPolicyFailedCLIDoesNotFallBackToImage(t *testing.T) {
	status := &runtimeagent.StatusResponse{
		CLIOverrides:  []runtimeagent.ACPAgentStatus{{Key: "codex", State: runtimeagent.ACPInstallFailed}},
		AgentPackages: []runtimeagent.AgentPackageStatus{{Key: "claude-code", State: runtimeagent.AgentPackageMissing}},
	}
	for _, rv := range []sqlc.RuntimeVersion{{}, {InstalledClis: []byte(`{"codex":"1.1","claude-code":"2.0","other":"1"}`)}} {
		got := policyInstalledCLIs(rv, status)
		for _, key := range []string{"codex", "claude-code"} {
			if ready, ok := got[key]; !ok || ready {
				t.Fatalf("failed %s inherited image or legacy fallback", key)
			}
		}
		if len(rv.InstalledClis) > 0 && !got["other"] {
			t.Fatal("unrelated image CLI lost")
		}
	}
}

func TestObserveAgentVersionsWithPackageAndOverride(t *testing.T) {
	pkg := runtimeagent.AgentPackageStatus{Key: "codex", Version: "90.2.0", State: runtimeagent.AgentPackageReady}
	override := runtimeagent.ACPAgentStatus{Key: "codex", Version: "92.0.0", State: runtimeagent.ACPReady}
	failed := override
	failed.State = runtimeagent.ACPInstallFailed
	for _, tc := range []struct {
		name                 string
		overrides            []runtimeagent.ACPAgentStatus
		delivered, installed string
	}{
		{"package", nil, pkg.Version, pkg.Version},
		{"emergency", []runtimeagent.ACPAgentStatus{override}, override.Version, override.Version},
		{"failed", []runtimeagent.ACPAgentStatus{failed}, failed.Version, ""},
		{"duplicate", []runtimeagent.ACPAgentStatus{override, override}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := runtimeagent.StatusResponse{ConfigApplied: true, RuntimeRunning: true, AgentPackages: []runtimeagent.AgentPackageStatus{pkg}, CLIOverrides: tc.overrides}
			choice := AgentVersionChoice{Agents: []AgentVersionChoiceAgent{{Key: "codex"}}}
			applyAgentVersionObservation(&status, &choice, true)
			got := choice.Agents[0]
			if got.Delivered != tc.delivered || got.Installed != tc.installed {
				t.Fatalf("delivered=%q installed=%q", got.Delivered, got.Installed)
			}
		})
	}
}
