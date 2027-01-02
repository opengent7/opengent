package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func Test10WHB6_EvaluatePreloadedInstanceAccessMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	validGrantID := ids.New(ids.BreakGlassGrant)

	baseRow := instanceAccessRow{
		ID:               "ins_1",
		TenantID:         "tnt_1",
		ProjectID:        "prj_1",
		OwnerID:          "usr_owner",
		TenantStatus:     "active",
		ProjectStatus:    "active",
		MembershipStatus: "active",
		OwnerInProject:   true,
	}

	makeGrant := func(kind string) sqlc.BreakGlassGrant {
		return sqlc.BreakGlassGrant{
			ID:                validGrantID,
			TenantID:          baseRow.TenantID,
			ProjectID:         baseRow.ProjectID,
			InstanceID:        baseRow.ID,
			OwnerID:           baseRow.OwnerID,
			RequesterID:       "usr_guest",
			Kind:              kind,
			Status:            domain.BreakGlassActive,
			ExpiresAt:         pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true},
			IncludeFilesystem: true,
		}
	}

	cases := []struct {
		name            string
		row             instanceAccessRow
		userID          string
		allowBreakGlass bool
		preloaded       preloadedGrantAccess
		wantKind        instanceAccessKind
		wantReason      instanceAccessReason
		wantGrant       bool
	}{
		{
			name:            "owner active",
			row:             baseRow,
			userID:          "usr_owner",
			allowBreakGlass: true,
			wantKind:        instanceAccessOwner,
			wantReason:      accessReasonAllowed,
		},
		{
			name:            "owner tenant suspended",
			row:             func() instanceAccessRow { r := baseRow; r.TenantStatus = "suspended"; return r }(),
			userID:          "usr_owner",
			allowBreakGlass: true,
			wantKind:        instanceAccessOwner,
			wantReason:      accessReasonTenantSuspended,
		},
		{
			name:            "owner project archived",
			row:             func() instanceAccessRow { r := baseRow; r.ProjectStatus = "archived"; return r }(),
			userID:          "usr_owner",
			allowBreakGlass: true,
			wantKind:        instanceAccessOwner,
			wantReason:      accessReasonProjectArchived,
		},
		{
			name:            "owner revoked membership",
			row:             func() instanceAccessRow { r := baseRow; r.MembershipStatus = "disabled"; return r }(),
			userID:          "usr_owner",
			allowBreakGlass: true,
			wantKind:        instanceAccessOwner,
			wantReason:      accessReasonOwnerRevoked,
		},
		{
			name:            "owner removed from project",
			row:             func() instanceAccessRow { r := baseRow; r.OwnerInProject = false; return r }(),
			userID:          "usr_owner",
			allowBreakGlass: true,
			wantKind:        instanceAccessOwner,
			wantReason:      accessReasonOwnerRevoked,
		},
		{
			name:            "non-owner without grant",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded:       preloadedGrantAccess{found: false},
			wantKind:        instanceAccessNone,
			wantReason:      accessReasonNotFound,
		},
		{
			name:            "share valid active project member",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: false,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindShare),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    "member",
				granteeInProject:     true,
				granteeProjectRole:   authz.ProjectMember,
			},
			wantKind:   instanceAccessShare,
			wantReason: accessReasonAllowed,
			wantGrant:  true,
		},
		{
			name:            "share rejected when grantee not in project",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindShare),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    authz.TenantAdmin,
				granteeInProject:     false,
			},
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "share rejected when grantee membership disabled",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindShare),
				granteeHasMembership: true,
				granteeMemberStatus:  "suspended",
				granteeInProject:     true,
			},
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "share rejected when grantee has no tenant membership",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:               true,
				grant:               makeGrant(domain.GrantKindShare),
				granteeUserFound:    true,
				granteeUserStatus:   "active",
				granteeIsSuperAdmin: true,
				granteeInProject:    true,
			},
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "share owner revoked returns owner_revoked",
			row:             func() instanceAccessRow { r := baseRow; r.OwnerInProject = false; return r }(),
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindShare),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeInProject:     true,
			},
			wantKind:   instanceAccessShare,
			wantReason: accessReasonOwnerRevoked,
			wantGrant:  true,
		},
		{
			name:            "break glass disallowed when allowBreakGlass false",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: false,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    authz.TenantAdmin,
			},
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "break glass allowed for tenant admin even when owner revoked",
			row:             func() instanceAccessRow { r := baseRow; r.OwnerInProject = false; return r }(),
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    authz.TenantAdmin,
			},
			wantKind:   instanceAccessBreakGlass,
			wantReason: accessReasonAllowed,
			wantGrant:  true,
		},
		{
			name:            "break glass allowed for project admin",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    "member",
				granteeInProject:     true,
				granteeProjectRole:   authz.ProjectAdmin,
			},
			wantKind:   instanceAccessBreakGlass,
			wantReason: accessReasonAllowed,
			wantGrant:  true,
		},
		{
			name:            "break glass rejected for demoted project member",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    "member",
				granteeInProject:     true,
				granteeProjectRole:   authz.ProjectMember,
			},
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "break glass allowed for active super admin without tenant membership",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:               true,
				grant:               makeGrant(domain.GrantKindBreakGlass),
				granteeUserFound:    true,
				granteeUserStatus:   "active",
				granteeIsSuperAdmin: true,
			},
			wantKind:   instanceAccessBreakGlass,
			wantReason: accessReasonAllowed,
			wantGrant:  true,
		},
		{
			name:            "break glass allowed for active super admin with regular membership",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    "member",
				granteeUserFound:     true,
				granteeUserStatus:    "active",
				granteeIsSuperAdmin:  true,
			},
			wantKind:   instanceAccessBreakGlass,
			wantReason: accessReasonAllowed,
			wantGrant:  true,
		},
		{
			name:            "break glass rejected for disabled super admin without membership",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:               true,
				grant:               makeGrant(domain.GrantKindBreakGlass),
				granteeUserFound:    true,
				granteeUserStatus:   "disabled",
				granteeIsSuperAdmin: true,
			},
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "break glass expired boundary rejected",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: func() preloadedGrantAccess {
				g := makeGrant(domain.GrantKindBreakGlass)
				g.ExpiresAt = pgtype.Timestamptz{Time: now, Valid: true}
				return preloadedGrantAccess{
					found:                true,
					grant:                g,
					granteeHasMembership: true,
					granteeMemberStatus:  "active",
					granteeMemberRole:    authz.TenantAdmin,
				}
			}(),
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "break glass owner mismatch rejected after transfer",
			row:             baseRow,
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: func() preloadedGrantAccess {
				g := makeGrant(domain.GrantKindBreakGlass)
				g.OwnerID = "usr_prev_owner"
				return preloadedGrantAccess{
					found:                true,
					grant:                g,
					granteeHasMembership: true,
					granteeMemberStatus:  "active",
					granteeMemberRole:    authz.TenantAdmin,
				}
			}(),
			wantKind:   instanceAccessNone,
			wantReason: accessReasonNotFound,
		},
		{
			name:            "break glass suspended tenant returns tenant_suspended",
			row:             func() instanceAccessRow { r := baseRow; r.TenantStatus = "suspended"; return r }(),
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    authz.TenantAdmin,
			},
			wantKind:   instanceAccessBreakGlass,
			wantReason: accessReasonTenantSuspended,
			wantGrant:  true,
		},
		{
			name:            "break glass archived project returns project_archived",
			row:             func() instanceAccessRow { r := baseRow; r.ProjectStatus = "archived"; return r }(),
			userID:          "usr_guest",
			allowBreakGlass: true,
			preloaded: preloadedGrantAccess{
				found:                true,
				grant:                makeGrant(domain.GrantKindBreakGlass),
				granteeHasMembership: true,
				granteeMemberStatus:  "active",
				granteeMemberRole:    authz.TenantAdmin,
			},
			wantKind:   instanceAccessBreakGlass,
			wantReason: accessReasonProjectArchived,
			wantGrant:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := evaluatePreloadedInstanceAccess(tc.row, tc.userID, now, tc.allowBreakGlass, tc.preloaded)
			if got.Kind != tc.wantKind || got.Reason != tc.wantReason || (got.Grant != nil) != tc.wantGrant {
				t.Fatalf("got (kind=%q, reason=%q, grant=%v), want (kind=%q, reason=%q, grant=%v)",
					got.Kind, got.Reason, got.Grant != nil, tc.wantKind, tc.wantReason, tc.wantGrant)
			}
		})
	}
}

func Test10WHB6_CapZipLRUBoundsIsolationAndConcurrency(t *testing.T) {
	t.Parallel()

	cache := newCapZipLRU(16, 3)

	if _, ok := cache.Get(capZipCacheKey{kind: capZipKindSkill, tenantID: "", versionID: "v1", sha256: "abc"}); ok {
		t.Fatal("empty tenantID must never hit")
	}
	cache.Put(capZipCacheKey{kind: capZipKindSkill, tenantID: "t1", versionID: "v1", sha256: ""}, []byte("abcd"))
	if len(cache.entries) != 0 {
		t.Fatal("empty sha256 must not be cached")
	}

	k1 := capZipCacheKey{kind: capZipKindSkill, tenantID: "t1", versionID: "v1", sha256: "s1"}
	k1OtherTenant := capZipCacheKey{kind: capZipKindSkill, tenantID: "t2", versionID: "v1", sha256: "s1"}
	k1Plugin := capZipCacheKey{kind: capZipKindPlugin, tenantID: "t1", versionID: "v1", sha256: "s1"}
	k2 := capZipCacheKey{kind: capZipKindSkill, tenantID: "t1", versionID: "v2", sha256: "s2"}
	k3 := capZipCacheKey{kind: capZipKindSkill, tenantID: "t1", versionID: "v3", sha256: "s3"}
	k4 := capZipCacheKey{kind: capZipKindSkill, tenantID: "t1", versionID: "v4", sha256: "s4"}

	src := []byte("123456")
	cache.Put(k1, src)
	src[0] = 'X'

	got, ok := cache.Get(k1)
	if !ok || string(got) != "123456" {
		t.Fatalf("expected immutable copy %q, got %q (ok=%v)", "123456", string(got), ok)
	}
	if cap(got) != len(got) {
		t.Fatalf("expected cap==len for cached slice, got cap=%d len=%d", cap(got), len(got))
	}
	got[0] = 'Z'
	gotAgain, ok := cache.Get(k1)
	if !ok || string(gotAgain) != "123456" {
		t.Fatalf("mutating returned slice must not corrupt cache: got %q (ok=%v)", string(gotAgain), ok)
	}
	if cap(gotAgain) != len(gotAgain) {
		t.Fatalf("expected cap==len on subsequent get, got cap=%d len=%d", cap(gotAgain), len(gotAgain))
	}
	if _, ok := cache.Get(k1OtherTenant); ok {
		t.Fatal("cross-tenant lookup must miss")
	}
	if _, ok := cache.Get(k1Plugin); ok {
		t.Fatal("cross-kind lookup must miss")
	}

	cache.Put(k2, []byte("abcdef"))
	if _, ok := cache.Get(k1); !ok {
		t.Fatal("k1 should still be cached")
	}
	cache.Put(k3, []byte("123456"))
	if _, ok := cache.Get(k2); ok {
		t.Fatal("k2 should be evicted by byte cap (16) because k1 was recently touched")
	}
	if _, ok := cache.Get(k1); !ok {
		t.Fatal("k1 should remain cached after touching")
	}

	cache.Put(k4, make([]byte, 17))
	if _, ok := cache.Get(k4); ok {
		t.Fatal("oversize entry > maxBytes must be skipped")
	}
	if _, ok := cache.Get(k1); !ok {
		t.Fatal("oversize put must not evict existing entries")
	}

	entryCap := newCapZipLRU(1024, 2)
	entryCap.Put(k1, []byte("a"))
	entryCap.Put(k2, []byte("b"))
	entryCap.Put(k3, []byte("c"))
	if _, ok := entryCap.Get(k1); ok {
		t.Fatal("k1 should be evicted when maxEntries=2 exceeded")
	}
	if len(entryCap.entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entryCap.entries))
	}

	conc := newCapZipLRU(4096, 32)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 64 {
				k := capZipCacheKey{
					kind:      capZipKindSkill,
					tenantID:  fmt.Sprintf("t%d", worker%2),
					versionID: fmt.Sprintf("v%d", i%16),
					sha256:    fmt.Sprintf("h%d", i%16),
				}
				conc.Put(k, bytes.Repeat([]byte{byte(i)}, 64))
				conc.Get(k)
			}
		}(g)
	}
	wg.Wait()
	if conc.totalBytes > 4096 || len(conc.entries) > 32 {
		t.Fatalf("bounds violated: totalBytes=%d entries=%d", conc.totalBytes, len(conc.entries))
	}
}

func Test10WHB6_ParsePersistedSHA256AndDesiredDigestParity(t *testing.T) {
	t.Parallel()

	zipA := []byte("fake-skill-zip-payload-alpha")
	zipB := []byte("fake-plugin-zip-payload-beta")
	sumA := sha256.Sum256(zipA)
	sumB := sha256.Sum256(zipB)
	hexA := hex.EncodeToString(sumA[:])
	hexB := hex.EncodeToString(sumB[:])

	if got, ok := parsePersistedSHA256(hexA); !ok || !bytes.Equal(got, sumA[:]) {
		t.Fatalf("valid hex failed: ok=%v", ok)
	}
	if got, ok := parsePersistedSHA256(hex.EncodeToString(sumA[:16])); ok || got != nil {
		t.Fatalf("short hex must fail")
	}
	if got, ok := parsePersistedSHA256(""); ok || got != nil {
		t.Fatalf("empty hex must fail")
	}
	if got, ok := parsePersistedSHA256(string(bytes.Repeat([]byte("z"), 64))); ok || got != nil {
		t.Fatalf("non-hex must fail")
	}

	box, err := secret.New(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc := &CapabilityService{box: box}
	caps := runtimeagent.Capabilities{
		Skills:  []capsync.Skill{{ID: "skl_1", Name: "alpha", Tag: hexA, Zip: zipA}},
		Plugins: []runtimeagent.PluginPayload{{Plugin: capsync.Plugin{ID: "plg_1", Name: "beta", Zip: zipB}}},
	}
	dFallback := delivery{s: svc, inst: sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1"}}
	dPrecomputed := delivery{
		s:               svc,
		inst:            sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1"},
		skillZipSHA256:  map[string][]byte{"skl_1": sumA[:]},
		pluginZipSHA256: map[string][]byte{"plg_1": sumB[:]},
	}
	capsNoTag := caps
	capsNoTag.Skills = []capsync.Skill{{ID: "skl_1", Name: "alpha", Tag: "not-a-sha", Zip: zipA}}

	wantDigest, err := dFallback.desiredDigest(caps)
	if err != nil {
		t.Fatalf("fallback digest: %v", err)
	}
	gotDigest, err := dPrecomputed.desiredDigest(caps)
	if err != nil {
		t.Fatalf("precomputed digest: %v", err)
	}
	if !bytes.Equal(wantDigest, gotDigest) {
		t.Fatalf("digest mismatch: precomputed %x != fallback %x", gotDigest, wantDigest)
	}
	_ = hexB
	if _, err := dFallback.desiredDigest(capsNoTag); err != nil {
		t.Fatalf("non-hex tag fallback failed: %v", err)
	}
}

func Test10WHB6_CanSkipForwardCandidateContinueMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	idleInst := sqlc.AgentInstance{
		ID:               "ins_1",
		State:            string(domain.StateRunning),
		RuntimeVersionID: "rtv_old",
		StateChangedAt:   pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
		LastActiveAt:     pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
	}
	busyInst := idleInst
	busyInst.LastActiveAt = pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}

	targetKnown := []int{1, 2, 3}
	targetRaw, _ := json.Marshal(targetKnown)
	targetRV := sqlc.RuntimeVersion{ID: "rtv_new", T3V2Migrations: targetRaw}

	incompatRaw, _ := json.Marshal([]domain.T3RecordedMigration{{ID: 1}, {ID: 2}, {ID: 99}})
	incompatInst := idleInst
	incompatInst.T3RecordedMigrations = incompatRaw

	customInst := idleInst
	customInst.CustomImageID = pgtype.Text{String: "cim_1", Valid: true}

	unverifiedInst := idleInst
	unverifiedInst.T3MigrationUnverifiedRuntimeID = "rtv_other"

	cases := []struct {
		name        string
		strategy    string
		inst        sqlc.AgentInstance
		targetMigOK bool
		hasActivity bool
		windowOpen  bool
		wantSkip    bool
	}{
		{"on_next_start idle skipped", "on_next_start", idleInst, true, true, true, true},
		{"scheduled closed window skipped", "scheduled", idleInst, true, true, false, true},
		{"scheduled open window idle not skipped", "scheduled", idleInst, true, true, true, false},
		{"scheduled open window busy skipped", "scheduled", busyInst, true, true, true, true},
		{"when_idle busy skipped", "when_idle", busyInst, true, true, true, true},
		{"when_idle no activity reader skipped", "when_idle", idleInst, true, false, true, true},
		{"when_idle eligible not skipped", "when_idle", idleInst, true, true, true, false},
		{"custom image never skipped", "on_next_start", customInst, true, false, false, false},
		{"incompatible migration never skipped", "on_next_start", incompatInst, true, false, false, false},
		{"unverified other runtime never skipped", "on_next_start", unverifiedInst, true, false, false, false},
		{"unparsed target migrations never skipped", "on_next_start", idleInst, false, false, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := sqlc.RuntimeRollout{ID: "rro_1", RuntimeVersionID: targetRV.ID, Strategy: tc.strategy}
			got := canSkipForwardCandidateContinue(r, tc.inst, targetRV, targetKnown, tc.targetMigOK, tc.hasActivity, tc.windowOpen, now)
			if got != tc.wantSkip {
				t.Fatalf("got skip=%v, want %v", got, tc.wantSkip)
			}
		})
	}
}
