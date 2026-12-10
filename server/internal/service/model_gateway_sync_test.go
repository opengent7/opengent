package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestModelGatewaySyncModels(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		noTester  bool
		storeErr  error
		testerErr error
		code      errs.Code
		calls     int
		scopes    int
	}{
		{name: "member", role: authz.ProjectMember, code: errs.CodePermissionDenied},
		{name: "not a tenant member", role: "", code: errs.CodeNotFound},
		{name: "model gateway disabled", role: authz.TenantAdmin, noTester: true, code: errs.CodeUnavailable},
		{name: "other tenant's connection", role: authz.TenantAdmin, storeErr: errs.NotFound("model gateway provider"), code: errs.CodeNotFound, scopes: 1},
		{name: "deleted meanwhile", role: authz.TenantAdmin, testerErr: gateway.ErrModelConnectionNotFound, code: errs.CodeNotFound, calls: 1, scopes: 1},
		{name: "gateway unreachable is recorded", role: authz.TenantAdmin, testerErr: gateway.ErrModelGatewayUnavailable, code: errs.CodeUnavailable, calls: 1, scopes: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &scopeStore{err: tc.storeErr}
			tester := &fakeTester{err: tc.testerErr}
			s := NewModelGatewayService(st, nil, nil)
			if !tc.noTester {
				s.WithConnectionTester(tester)
			}
			_, err := s.SyncModels(gatewayCtx(tc.role), "mgw_1")
			if got := errCode(err); got != tc.code {
				t.Fatalf("error %v, want %s", err, tc.code)
			}
			if tester.calls != tc.calls || len(st.scopes) != tc.scopes {
				t.Fatalf("gateway calls %d, scopes %+v", tester.calls, st.scopes)
			}
			for _, sc := range st.scopes {
				if sc.TenantID != "tnt_a" || sc.Platform {
					t.Fatalf("scope %+v", sc)
				}
			}
		})
	}
}

func TestModelGatewaySweepModelSync(t *testing.T) {
	st := &scopeStore{}
	s := NewModelGatewayService(st, nil, nil)
	if err := s.SweepModelSync(context.Background(), time.Now()); err != nil || len(st.scopes) != 0 {
		t.Fatalf("without a tester: %v %+v", err, st.scopes)
	}
	st.err = errors.New("boom")
	s.WithConnectionTester(&fakeTester{})
	if err := s.SweepModelSync(context.Background(), time.Now()); err == nil || len(st.scopes) != 1 || !st.scopes[0].Platform {
		t.Fatalf("sweep: %v %+v", err, st.scopes)
	}
}

func TestReappearedEntriesDetectsOnlyUpstreamMissingDisabledModels(t *testing.T) {
	upstream := []modelgateway.UpstreamModel{
		{ID: "claude-sonnet-4-5"},
		{ID: "gpt-5"},
	}
	entries := []SyncDisabledEntry{
		{ID: "mce_1", BackendModel: "claude-sonnet-4-5", ModelSlug: "claude-sonnet"},
		{ID: "mce_2", BackendModel: "gpt-5", ModelSlug: "gpt-5"},
		{ID: "mce_3", BackendModel: "gemini-3", ModelSlug: "gemini-3"},
	}
	// mce_1 & mce_3 were auto-disabled because upstream_missing; mce_2 was manually disabled (not in map).
	disabledMissing := map[string]bool{"mce_1": true, "mce_3": true}
	got := reappearedEntries(upstream, entries, disabledMissing)
	if len(got) != 1 || got[0].ID != "mce_1" || got[0].BackendModel != "claude-sonnet-4-5" {
		t.Fatalf("unexpected reappeared entries: %+v", got)
	}
}
