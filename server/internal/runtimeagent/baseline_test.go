package runtimeagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type captureSyncCapInit struct {
	fakeInit
	lastSyncPlan capsync.Plan
	syncCalls    int
}

func (f *captureSyncCapInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpSyncCapabilities {
		f.syncCalls++
		var plan capsync.Plan
		if err := json.Unmarshal(req.Capabilities, &plan); err != nil {
			return &oginit.Response{OK: false, Error: err.Error()}, nil
		}
		f.lastSyncPlan = plan
	}
	return f.fakeInit.Do(ctx, req)
}

func TestPutCapabilitiesPreservesManagedSkillStates(t *testing.T) {
	wantStates := []capsync.ManagedSkillState{
		{
			SkillName:           "skill-opt",
			WinningCapabilityID: "cap_1",
			EffectiveMode:       domain.ModeOptional,
			MemberSet:           false,
		},
		{
			SkillName:           "skill-def",
			WinningCapabilityID: "cap_2",
			EffectiveMode:       domain.ModeDefault,
			MemberSet:           true,
			Enabled:             false,
		},
	}

	baseline, err := buildCapabilityBaseline(map[string]string{}, map[string]string{}, nil, false, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	caps := &Capabilities{
		Revision:           5,
		ManagedSkillStates: wantStates,
	}
	coldPlan, _ := capabilityPlan(caps, map[string]string{}, func(string, ...any) {})
	livePlan, _, _ := capabilityPlanAgainstBaseline(caps, &baseline, false, func(string, ...any) {})
	if !slices.Equal(coldPlan.ManagedSkillStates, wantStates) {
		t.Fatalf("cold capabilityPlan dropped ManagedSkillStates: got %+v, want %+v", coldPlan.ManagedSkillStates, wantStates)
	}
	if !slices.Equal(livePlan.ManagedSkillStates, wantStates) {
		t.Fatalf("live capabilityPlanAgainstBaseline dropped ManagedSkillStates: got %+v, want %+v", livePlan.ManagedSkillStates, wantStates)
	}

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	init := &captureSyncCapInit{}
	agent, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Version: "test", Logger: quiet, Init: init,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgBody, _ := json.Marshal(ConfigRequest{Capabilities: caps})
	wCfg := httptest.NewRecorder()
	agent.putConfig(wCfg, httptest.NewRequest(http.MethodPut, "/v1/config", strings.NewReader(string(cfgBody))))
	if wCfg.Code != http.StatusOK {
		t.Fatalf("putConfig status = %d body = %s", wCfg.Code, wCfg.Body.String())
	}

	syncCaps := *caps
	syncCaps.Revision = 6
	syncBody, _ := json.Marshal(syncCaps)
	wSync := httptest.NewRecorder()
	agent.putCapabilities(wSync, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if wSync.Code != http.StatusOK {
		t.Fatalf("putCapabilities status = %d body = %s", wSync.Code, wSync.Body.String())
	}
	if init.syncCalls != 1 {
		t.Fatalf("OpSyncCapabilities calls = %d, want 1", init.syncCalls)
	}
	if !slices.Equal(init.lastSyncPlan.ManagedSkillStates, wantStates) {
		t.Fatalf("OpSyncCapabilities plan ManagedSkillStates = %+v, want %+v", init.lastSyncPlan.ManagedSkillStates, wantStates)
	}
}
