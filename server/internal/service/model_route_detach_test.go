package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func boolPtr(v bool) *bool { return &v }

func TestPruneRouteGroupDraft(t *testing.T) {
	t.Parallel()

	t.Run("filters members, reindexes priority, preserves surviving IDs, and remaps content rules", func(t *testing.T) {
		t.Parallel()
		hasTools := true
		hasImages := true
		members := []domain.RouteMember{
			{ID: "mrm_a", ProviderID: "mgw_del", BackendModel: "m1", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: boolPtr(true)},
			{ID: "mrm_b", ProviderID: "mgw_keep", BackendModel: "m2", Protocol: "anthropic", Priority: 1, Weight: 2, Enabled: boolPtr(true)},
			{ID: "mrm_c", ProviderID: "mgw_keep2", BackendModel: "m3", Protocol: "anthropic", Priority: 2, Weight: 1, Enabled: boolPtr(true)},
		}
		cr := &domain.ContentRoutingPolicy{
			DecisionModel: &domain.DecisionModelConfig{ProviderID: "mgw_del", BackendModel: "mini", Protocol: "chat"},
			Rules: []domain.ContentRoutingRule{
				{Name: "to-deleted-ref", HasTools: &hasTools, TargetMemberRef: "mrm_a", TargetMemberIndex: 0},
				{Name: "to-kept-ref", HasImages: &hasImages, TargetMemberRef: "mrm_c", TargetMemberIndex: 2},
				{Name: "to-kept-index", HasTools: &hasTools, TargetMemberIndex: 1},
			},
		}

		res := pruneRouteGroupDraft(
			domain.RouteStrategyOrder, "", cr, members,
			func(m domain.RouteMember) bool { return m.ProviderID == "mgw_del" },
			func(dm *domain.DecisionModelConfig) bool { return dm.ProviderID == "mgw_del" },
		)

		if !res.Changed || !res.MembersChanged || !res.ContentChanged {
			t.Fatalf("expected changed=true, got %+v", res)
		}
		if len(res.Members) != 2 || res.Members[0].ID != "mrm_b" || res.Members[0].Priority != 0 ||
			res.Members[1].ID != "mrm_c" || res.Members[1].Priority != 1 {
			t.Fatalf("unexpected surviving members: %+v", res.Members)
		}
		if res.ContentRouting == nil || res.ContentRouting.DecisionModel != nil {
			t.Fatalf("expected decision_model cleared, got %+v", res.ContentRouting)
		}
		if len(res.ContentRouting.Rules) != 2 {
			t.Fatalf("expected 2 surviving rules, got %+v", res.ContentRouting.Rules)
		}
		if res.ContentRouting.Rules[0].Name != "to-kept-ref" || res.ContentRouting.Rules[0].TargetMemberIndex != 1 || res.ContentRouting.Rules[0].TargetMemberRef != "mrm_c" {
			t.Fatalf("unexpected rule 0: %+v", res.ContentRouting.Rules[0])
		}
		if res.ContentRouting.Rules[1].Name != "to-kept-index" || res.ContentRouting.Rules[1].TargetMemberIndex != 0 {
			t.Fatalf("unexpected rule 1: %+v", res.ContentRouting.Rules[1])
		}
	})

	t.Run("manual strategy flags ManualPickRemoved when explicit or implicit first enabled pick is removed", func(t *testing.T) {
		t.Parallel()
		members := []domain.RouteMember{
			{ID: "mrm_a", ProviderID: "mgw_del", BackendModel: "m1", Protocol: "anthropic", Priority: 0, Enabled: boolPtr(true)},
			{ID: "mrm_b", ProviderID: "mgw_keep", BackendModel: "m2", Protocol: "anthropic", Priority: 1, Enabled: boolPtr(true)},
		}
		matchDel := func(m domain.RouteMember) bool { return m.ProviderID == "mgw_del" }

		r1 := pruneRouteGroupDraft(domain.RouteStrategyManual, "mrm_a", nil, members, matchDel, nil)
		if !r1.ManualPickRemoved || r1.ManualMemberRef != "" || !r1.ManualRefChanged {
			t.Fatalf("expected explicit manual pick removal flagged, got %+v", r1)
		}

		r2 := pruneRouteGroupDraft(domain.RouteStrategyManual, "mrm_b", nil, members, matchDel, nil)
		if r2.ManualPickRemoved || r2.ManualMemberRef != "mrm_b" || r2.ManualRefChanged {
			t.Fatalf("expected surviving manual pick preserved, got %+v", r2)
		}

		r3 := pruneRouteGroupDraft(domain.RouteStrategyManual, "", nil, members, matchDel, nil)
		if !r3.ManualPickRemoved {
			t.Fatalf("expected implicit first-enabled manual pick removal flagged, got %+v", r3)
		}
	})
}

func TestPublishedRevisionMatches(t *testing.T) {
	t.Parallel()
	membersRaw, _ := json.Marshal([]domain.RouteMember{
		{ID: "mrm_1", ProviderID: "mgw_a", BackendModel: "claude-5", Protocol: "anthropic"},
	})
	stratRaw, _ := json.Marshal(domain.RouteStrategySnapshot{
		Strategy: domain.RouteStrategyOrder,
		ContentRouting: &domain.ContentRoutingPolicy{
			DecisionModel: &domain.DecisionModelConfig{ProviderID: "mgw_dec", BackendModel: "fast", Protocol: "chat"},
		},
	})
	if !publishedRevisionMatches(stratRaw, membersRaw, func(m domain.RouteMember) bool { return m.ProviderID == "mgw_a" }, nil) {
		t.Fatal("expected match on member provider_id")
	}
	if !publishedRevisionMatches(stratRaw, membersRaw, nil, func(dm *domain.DecisionModelConfig) bool { return dm.ProviderID == "mgw_dec" }) {
		t.Fatal("expected match on decision_model provider_id")
	}
	if publishedRevisionMatches(stratRaw, membersRaw, func(m domain.RouteMember) bool { return m.ProviderID == "mgw_other" }, func(dm *domain.DecisionModelConfig) bool { return dm.ProviderID == "mgw_other" }) {
		t.Fatal("unexpected match for unrelated provider")
	}
}

type fakeDetachDB struct {
	groups    map[string]*sqlc.ModelRouteGroup
	members   map[string][]sqlc.ModelRouteMember
	revisions map[string]sqlc.ModelRouteRevision
	providers map[string]sqlc.ModelGatewayProvider
	catalog   map[string]sqlc.ModelCatalogEntry
	audits    []string
}

func (d *fakeDetachDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "-- name: DeleteModelRouteMembersByGroups"):
		for _, gid := range args[1].([]string) {
			d.members[gid] = nil
		}
	case strings.Contains(sql, "DELETE FROM model_route_members"):
		gid := args[1].(string)
		d.members[gid] = nil
	case strings.Contains(sql, "-- name: CreateModelRouteMembersMultiGroupBatch"):
		ids := args[0].([]string)
		tid := args[1].(string)
		gids := args[2].([]string)
		pids := args[3].([]string)
		models := args[4].([]string)
		refs := args[5].([]string)
		protos := args[6].([]string)
		prios := args[7].([]int32)
		weights := args[8].([]int32)
		enableds := args[9].([]bool)
		efforts := args[10].([]string)
		for i := range ids {
			d.members[gids[i]] = append(d.members[gids[i]], sqlc.ModelRouteMember{
				ID: ids[i], TenantID: tid, RouteGroupID: gids[i],
				ProviderID: pids[i], BackendModel: models[i], BackendRouteRef: refs[i],
				Protocol: protos[i], Priority: prios[i], Weight: weights[i],
				Enabled: enableds[i], ReasoningEffort: efforts[i],
			})
		}
	case strings.Contains(sql, "-- name: CreateModelRouteMembersBatch"):
		ids := args[0].([]string)
		tid := args[1].(string)
		gid := args[2].(string)
		pids := args[3].([]string)
		models := args[4].([]string)
		refs := args[5].([]string)
		protos := args[6].([]string)
		prios := args[7].([]int32)
		weights := args[8].([]int32)
		enableds := args[9].([]bool)
		efforts := args[10].([]string)
		for i := range ids {
			d.members[gid] = append(d.members[gid], sqlc.ModelRouteMember{
				ID: ids[i], TenantID: tid, RouteGroupID: gid,
				ProviderID: pids[i], BackendModel: models[i], BackendRouteRef: refs[i],
				Protocol: protos[i], Priority: prios[i], Weight: weights[i],
				Enabled: enableds[i], ReasoningEffort: efforts[i],
			})
		}
	case strings.Contains(sql, "-- name: CreateModelRouteRevisionsBatch"):
		ids := args[0].([]string)
		tid := args[1].(string)
		gids := args[2].([]string)
		revNos := args[3].([]int32)
		strats := args[4].([]string)
		members := args[5].([]string)
		pubBy := args[6].(pgtype.Text)
		pubAt := args[7].(pgtype.Timestamptz)
		for i := range ids {
			r := sqlc.ModelRouteRevision{
				ID: ids[i], TenantID: tid, RouteGroupID: gids[i], RevisionNo: revNos[i],
				StrategySnapshot: []byte(strats[i]), MembersSnapshot: []byte(members[i]),
				PublishedBy: pubBy, PublishedAt: pubAt,
			}
			d.revisions[r.ID] = r
		}
	case strings.Contains(sql, "INSERT INTO model_route_members"):
		gid := args[2].(string)
		d.members[gid] = append(d.members[gid], sqlc.ModelRouteMember{
			ID: args[0].(string), TenantID: args[1].(string), RouteGroupID: gid,
			ProviderID: args[3].(string), BackendModel: args[4].(string), BackendRouteRef: args[5].(string),
			Protocol: args[6].(string), Priority: args[7].(int32), Weight: args[8].(int32),
			Enabled: args[9].(bool), ReasoningEffort: args[10].(string),
		})
	case strings.Contains(sql, "-- name: InsertAuditLogsBatch"):
		if actions, ok := args[7].([]string); ok {
			d.audits = append(d.audits, actions...)
		}
	case strings.Contains(sql, "INSERT INTO audit_logs"):
		if action, ok := args[7].(string); ok {
			d.audits = append(d.audits, action)
		}
	}
	return pgconn.CommandTag{}, nil
}

type fakeGroupRows struct {
	pgx.Rows
	items []sqlc.ModelRouteGroup
	idx   int
}

func (r *fakeGroupRows) Close()     {}
func (r *fakeGroupRows) Err() error { return nil }
func (r *fakeGroupRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeGroupRows) Scan(dest ...any) error {
	g := r.items[r.idx-1]
	scanRouteGroup(g, dest)
	return nil
}

type fakeMemberRows struct {
	pgx.Rows
	items []sqlc.ModelRouteMember
	idx   int
}

func (r *fakeMemberRows) Close()     {}
func (r *fakeMemberRows) Err() error { return nil }
func (r *fakeMemberRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeMemberRows) Scan(dest ...any) error {
	m := r.items[r.idx-1]
	*dest[0].(*string) = m.ID
	*dest[1].(*string) = m.TenantID
	*dest[2].(*string) = m.RouteGroupID
	*dest[3].(*string) = m.ProviderID
	*dest[4].(*string) = m.BackendModel
	*dest[5].(*string) = m.BackendRouteRef
	*dest[6].(*string) = m.Protocol
	*dest[7].(*int32) = m.Priority
	*dest[8].(*int32) = m.Weight
	*dest[9].(*[]byte) = m.Constraints
	*dest[10].(*pgtype.Timestamptz) = m.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = m.UpdatedAt
	*dest[12].(*bool) = m.Enabled
	*dest[13].(*string) = m.ReasoningEffort
	return nil
}

func scanRouteGroup(g sqlc.ModelRouteGroup, dest []any) {
	*dest[0].(*string) = g.ID
	*dest[1].(*string) = g.TenantID
	*dest[2].(*string) = g.Name
	*dest[3].(*string) = g.ModelSlug
	*dest[4].(*string) = g.Description
	*dest[5].(*string) = g.Strategy
	*dest[6].(*string) = g.Status
	*dest[7].(*int64) = g.DraftVersion
	*dest[8].(*pgtype.Text) = g.PublishedRevisionID
	*dest[9].(*pgtype.Timestamptz) = g.PublishedAt
	*dest[10].(*[]string) = g.AllowedProjectIds
	*dest[11].(*pgtype.Text) = g.CreatedBy
	*dest[12].(*pgtype.Timestamptz) = g.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = g.UpdatedAt
	*dest[14].(*[]byte) = g.ContentRouting
	*dest[15].(*string) = g.AffinityMode
	*dest[16].(*string) = g.SinkMode
	*dest[17].(*int32) = g.FirstTokenTimeoutSec
	*dest[18].(*int32) = g.PatienceSec
	*dest[19].(*string) = g.ManualMemberRef
	*dest[20].(*pgtype.Int8) = g.PublishedDraftVersion
	*dest[21].(*string) = g.ManagedMode
	*dest[22].(*string) = g.AutoModelKey
	*dest[23].(*string) = g.PiiMaskingOverride
}

func (d *fakeDetachDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "-- name: ListModelRouteGroupsForUpdateByIDs"):
		gids := args[1].([]string)
		var items []sqlc.ModelRouteGroup
		for _, gid := range gids {
			if g, ok := d.groups[gid]; ok {
				items = append(items, *g)
			}
		}
		return &fakeGroupRows{items: items}, nil
	case strings.Contains(sql, "-- name: ListModelRouteMembersByGroups"):
		gids := args[1].([]string)
		var items []sqlc.ModelRouteMember
		for _, gid := range gids {
			items = append(items, d.members[gid]...)
		}
		return &fakeMemberRows{items: items}, nil
	case strings.Contains(sql, "-- name: ListModelRouteRevisionsByIDs"):
		rids := args[1].([]string)
		var items []sqlc.ModelRouteRevision
		for _, rid := range rids {
			if r, ok := d.revisions[rid]; ok {
				items = append(items, r)
			}
		}
		return &t3StructRows[sqlc.ModelRouteRevision]{rows: items}, nil
	case strings.Contains(sql, "-- name: NextModelRouteRevisionNosByGroups"):
		gids := args[1].([]string)
		var items []sqlc.NextModelRouteRevisionNosByGroupsRow
		for _, gid := range gids {
			var maxNo int32
			for _, r := range d.revisions {
				if r.RouteGroupID == gid && r.RevisionNo > maxNo {
					maxNo = r.RevisionNo
				}
			}
			if maxNo > 0 {
				items = append(items, sqlc.NextModelRouteRevisionNosByGroupsRow{
					RouteGroupID:   gid,
					NextRevisionNo: maxNo + 1,
				})
			}
		}
		return &t3StructRows[sqlc.NextModelRouteRevisionNosByGroupsRow]{rows: items}, nil
	case strings.Contains(sql, "-- name: UpdateModelRouteGroupsDraftBatch"):
		gids := args[1].([]string)
		expVers := args[2].([]int64)
		deltas := args[3].([]int32)
		setStrats := args[4].([]bool)
		strats := args[5].([]string)
		setStatuses := args[6].([]bool)
		statuses := args[7].([]string)
		setRefs := args[8].([]bool)
		refs := args[9].([]string)
		setCRs := args[12].([]bool)
		crs := args[13].([]string)
		var items []sqlc.ModelRouteGroup
		for i, gid := range gids {
			g, ok := d.groups[gid]
			if !ok || g.DraftVersion != expVers[i] {
				continue
			}
			if setStrats[i] {
				g.Strategy = strats[i]
			}
			if setStatuses[i] {
				g.Status = statuses[i]
			}
			if setRefs[i] {
				g.ManualMemberRef = refs[i]
			}
			if setCRs[i] {
				g.ContentRouting = []byte(crs[i])
			}
			g.DraftVersion += int64(deltas[i])
			items = append(items, *g)
		}
		return &fakeGroupRows{items: items}, nil
	case strings.Contains(sql, "-- name: PublishModelRouteGroupsBatch"):
		pubAt := args[0].(pgtype.Timestamptz)
		gids := args[2].([]string)
		expVers := args[3].([]int64)
		revIDs := args[4].([]string)
		var items []sqlc.ModelRouteGroup
		for i, gid := range gids {
			g, ok := d.groups[gid]
			if !ok || g.DraftVersion != expVers[i] {
				continue
			}
			g.PublishedRevisionID = text(revIDs[i])
			g.PublishedAt = pubAt
			g.Status = domain.RouteGroupPublished
			g.DraftVersion++
			g.PublishedDraftVersion = pgtype.Int8{Int64: g.DraftVersion, Valid: true}
			items = append(items, *g)
		}
		return &fakeGroupRows{items: items}, nil
	case strings.Contains(sql, "-- name: ListPublishedModelRouteRevisions"):
		var items []sqlc.ModelRouteRevision
		for _, g := range d.groups {
			if g.Status == domain.RouteGroupPublished && g.PublishedRevisionID.Valid {
				if r, ok := d.revisions[g.PublishedRevisionID.String]; ok {
					items = append(items, r)
				}
			}
		}
		return &t3StructRows[sqlc.ModelRouteRevision]{rows: items}, nil
	case strings.Contains(sql, "-- name: ListAllModelRouteMembers"):
		var items []sqlc.ModelRouteMember
		for _, ms := range d.members {
			items = append(items, ms...)
		}
		return &fakeMemberRows{items: items}, nil
	case strings.Contains(sql, "-- name: ListModelGatewayProvidersForShareByIDs"):
		pids := args[1].([]string)
		var items []sqlc.ModelGatewayProvider
		for _, pid := range pids {
			if p, ok := d.providers[pid]; ok {
				items = append(items, p)
			}
		}
		return &t3StructRows[sqlc.ModelGatewayProvider]{rows: items}, nil
	case strings.Contains(sql, "-- name: ListModelCatalogEntriesForShareByKeys"):
		pids := args[1].([]string)
		models := args[2].([]string)
		refs := args[3].([]string)
		seen := map[string]bool{}
		var items []sqlc.ModelCatalogEntry
		for i := range pids {
			key := pids[i] + "\x00" + models[i] + "\x00" + refs[i]
			if seen[key] {
				continue
			}
			seen[key] = true
			if e, ok := d.catalog[key]; ok {
				items = append(items, e)
			}
		}
		return &t3StructRows[sqlc.ModelCatalogEntry]{rows: items}, nil
	case strings.Contains(sql, "FROM model_route_groups"):
		items := make([]sqlc.ModelRouteGroup, 0, len(d.groups))
		for _, g := range d.groups {
			items = append(items, *g)
		}
		return &fakeGroupRows{items: items}, nil
	case strings.Contains(sql, "FROM model_route_members"):
		gid := args[1].(string)
		return &fakeMemberRows{items: append([]sqlc.ModelRouteMember(nil), d.members[gid]...)}, nil
	}
	return fakeEmptyRows{}, nil
}

func (d *fakeDetachDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "current_setting('lock_timeout')"):
		return fakeSingleRow{scanFn: func(dest ...any) error { *dest[0].(*string) = "0"; return nil }}
	case strings.Contains(sql, "FROM model_route_groups WHERE tenant_id"):
		gid := args[1].(string)
		g, ok := d.groups[gid]
		if !ok {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error { scanRouteGroup(*g, dest); return nil }}
	case strings.Contains(sql, "FROM model_route_revisions") && strings.Contains(sql, "max(revision_no)"):
		gid := args[1].(string)
		var maxNo int32
		for _, r := range d.revisions {
			if r.RouteGroupID == gid && r.RevisionNo > maxNo {
				maxNo = r.RevisionNo
			}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error { *dest[0].(*int32) = maxNo + 1; return nil }}
	case strings.Contains(sql, "FROM model_route_revisions"):
		revID := args[2].(string)
		r, ok := d.revisions[revID]
		if !ok {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.RouteGroupID
			*dest[3].(*int32) = r.RevisionNo
			*dest[4].(*[]byte) = r.StrategySnapshot
			*dest[5].(*[]byte) = r.MembersSnapshot
			*dest[6].(*pgtype.Text) = r.PublishedBy
			*dest[7].(*pgtype.Timestamptz) = r.PublishedAt
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO model_route_revisions"):
		r := sqlc.ModelRouteRevision{
			ID: args[0].(string), TenantID: args[1].(string), RouteGroupID: args[2].(string),
			RevisionNo: args[3].(int32), StrategySnapshot: args[4].([]byte), MembersSnapshot: args[5].([]byte),
			PublishedBy: args[6].(pgtype.Text), PublishedAt: args[7].(pgtype.Timestamptz),
		}
		d.revisions[r.ID] = r
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.RouteGroupID
			*dest[3].(*int32) = r.RevisionNo
			*dest[4].(*[]byte) = r.StrategySnapshot
			*dest[5].(*[]byte) = r.MembersSnapshot
			*dest[6].(*pgtype.Text) = r.PublishedBy
			*dest[7].(*pgtype.Timestamptz) = r.PublishedAt
			return nil
		}}
	case strings.Contains(sql, "UPDATE model_route_groups") && strings.Contains(sql, "published_revision_id ="):
		revID := args[0].(pgtype.Text)
		pubAt := args[1].(pgtype.Timestamptz)
		gid := args[3].(string)
		expVer := args[4].(int64)
		g := d.groups[gid]
		if g == nil || g.DraftVersion != expVer {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		g.PublishedRevisionID = revID
		g.PublishedAt = pubAt
		g.Status = domain.RouteGroupPublished
		g.DraftVersion++
		g.PublishedDraftVersion = pgtype.Int8{Int64: g.DraftVersion, Valid: true}
		return fakeSingleRow{scanFn: func(dest ...any) error { scanRouteGroup(*g, dest); return nil }}
	case strings.Contains(sql, "UPDATE model_route_groups"):
		gid := args[17].(string)
		g := d.groups[gid]
		if g == nil {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		if v, ok := args[8].(pgtype.Text); ok && v.Valid {
			g.ManualMemberRef = v.String
		}
		if v, ok := args[9].(pgtype.Text); ok && v.Valid {
			g.Status = v.String
		}
		if raw, ok := args[11].([]byte); ok && raw != nil {
			g.ContentRouting = raw
		}
		g.DraftVersion++
		return fakeSingleRow{scanFn: func(dest ...any) error { scanRouteGroup(*g, dest); return nil }}
	case strings.Contains(sql, "FROM model_gateway_providers"):
		pid := args[1].(string)
		p, ok := d.providers[pid]
		if !ok {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = p.ID
			*dest[1].(*string) = p.TenantID
			*dest[2].(*string) = p.PluginKey
			*dest[3].(*string) = p.PluginVersion
			*dest[4].(*string) = p.ProviderKind
			*dest[5].(*string) = p.Name
			*dest[6].(*string) = p.UpstreamProvider
			*dest[7].(*string) = p.UpstreamBaseUrl
			*dest[8].(*string) = p.BackendVersion
			*dest[9].(*string) = p.InferenceBaseUrl
			*dest[10].(*pgtype.Text) = p.InferenceSecretID
			*dest[11].(*string) = p.ManagementBaseUrl
			*dest[12].(*pgtype.Text) = p.ManagementSecretID
			*dest[13].(*string) = p.ExternalScopeRef
			*dest[14].(*string) = p.Status
			*dest[15].(*[]string) = p.AllowedProjectIds
			*dest[16].(*pgtype.Text) = p.CreatedBy
			*dest[17].(*pgtype.Timestamptz) = p.CreatedAt
			*dest[18].(*pgtype.Timestamptz) = p.UpdatedAt
			*dest[19].(*string) = p.Conversion
			*dest[20].(*string) = p.ModelSync
			*dest[21].(*bool) = p.AutoDisableMissing
			*dest[22].(*pgtype.Timestamptz) = p.LastSyncedAt
			*dest[23].(*string) = p.LastSyncResult
			*dest[24].(*[]byte) = p.LastSyncModels
			*dest[25].(*pgtype.Timestamptz) = p.LastSyncModelsAt
			*dest[26].(*bool) = p.LastSyncTruncated
			*dest[27].(*bool) = p.DisableOnEmptyList
			*dest[28].(*bool) = p.NotifyEmail
			*dest[29].(*string) = p.EffortRounding
			*dest[30].(*string) = p.ManagementScope
			*dest[31].(*string) = p.ManagementIdentity
			*dest[32].(*pgtype.Timestamptz) = p.ManagementCheckedAt
			*dest[33].(*string) = p.ManagementResult
			*dest[34].(*pgtype.Text) = p.DedicatedAttestedBy
			*dest[35].(*pgtype.Timestamptz) = p.DedicatedAttestedAt
			*dest[36].(*string) = p.ManagementBackendKey
			*dest[37].(*pgtype.Text) = p.InferenceHostKey
			*dest[38].(*pgtype.Text) = p.ManagementHostKey
			*dest[39].(*[]string) = p.ManagementGrants
			*dest[40].(*bool) = p.ReconcileQuotaPerUnit
			*dest[41].(*string) = p.ReconcileScope
			*dest[42].(*bool) = p.RotationDeleteOriginalKey
			*dest[43].(*bool) = p.SingleUpstreamAccount
			*dest[44].(*pgtype.Timestamptz) = p.BackendCostsSyncedAt
			*dest[45].(*string) = p.BaseApi
			*dest[46].(*string) = p.ChatBaseUrl
			*dest[47].(*string) = p.ResponsesBaseUrl
			*dest[48].(*string) = p.AnthropicBaseUrl
			*dest[49].(*string) = p.ModelsUrl
			*dest[50].(*string) = p.AuthHeader
			*dest[51].(*bool) = p.FetchModels
			*dest[52].(*pgtype.Numeric) = p.PriceRate
			*dest[53].(*bool) = p.CountFree
			if len(dest) > 54 {
				*dest[54].(*[]byte) = p.UpstreamConfig
			}
			if len(dest) > 55 {
				*dest[55].(*string) = p.GeminiBaseUrl
			}
			return nil
		}}
	case strings.Contains(sql, "FROM model_catalog_entries"):
		key := args[1].(string) + "\x00" + args[2].(string) + "\x00" + args[3].(string)
		e, ok := d.catalog[key]
		if !ok {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = e.ID
			*dest[1].(*string) = e.TenantID
			*dest[2].(*string) = e.ProviderID
			*dest[3].(*string) = e.BackendModel
			*dest[4].(*string) = e.BackendRouteRef
			*dest[5].(*string) = e.ModelSlug
			*dest[6].(*string) = e.DisplayName
			*dest[7].(*[]string) = e.Protocols
			*dest[8].(*pgtype.Int4) = e.ContextTokens
			*dest[9].(*[]byte) = e.PriceSnapshot
			*dest[10].(*string) = e.Source
			*dest[11].(*bool) = e.Enabled
			*dest[12].(*pgtype.Text) = e.CreatedBy
			*dest[13].(*pgtype.Timestamptz) = e.CreatedAt
			*dest[14].(*pgtype.Timestamptz) = e.UpdatedAt
			*dest[15].(*string) = e.DisabledReason
			*dest[16].(*pgtype.Timestamptz) = e.DisabledAt
			*dest[17].(*string) = e.PriceSource
			return nil
		}}
	}
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func TestDetachFromRouteGroupsTxScenarios(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 9, 17, 0, 0, 0, time.UTC))
	rec := audit.NewRecorder(clk)

	revMultiRaw, _ := json.Marshal([]domain.RouteMember{
		{ID: "mrm_1", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic"},
		{ID: "mrm_2", ProviderID: "mgw_keep", BackendModel: "claude-5", Protocol: "anthropic"},
	})
	revSingleRaw, _ := json.Marshal([]domain.RouteMember{
		{ID: "mrm_3", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic"},
	})
	revManualRaw, _ := json.Marshal([]domain.RouteMember{
		{ID: "mrm_4", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic"},
		{ID: "mrm_5", ProviderID: "mgw_keep", BackendModel: "claude-5", Protocol: "anthropic"},
	})
	stratOrder, _ := json.Marshal(domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
	stratManual, _ := json.Marshal(domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyManual, ManualMemberRef: "mrm_4"})

	db := &fakeDetachDB{
		providers: map[string]sqlc.ModelGatewayProvider{
			"mgw_keep": {
				ID: "mgw_keep", TenantID: "ten_1", PluginKey: "opengent", ProviderKind: domain.GatewayKindNative,
				UpstreamProvider: "anthropic", Status: domain.GatewayStatusActive,
			},
		},
		catalog: map[string]sqlc.ModelCatalogEntry{
			"mgw_keep\x00claude-5\x00": {
				ID: "mce_keep", TenantID: "ten_1", ProviderID: "mgw_keep", BackendModel: "claude-5",
				Protocols: []string{"anthropic"}, Enabled: true,
			},
		},
		groups: map[string]*sqlc.ModelRouteGroup{
			"mrg_1_multi": {
				ID: "mrg_1_multi", TenantID: "ten_1", Name: "Multi", ModelSlug: "multi",
				Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
				DraftVersion: 2, PublishedRevisionID: text("mrr_1"), ManagedMode: domain.RouteGroupManagedManual,
				AffinityMode: domain.RouteAffinitySession, SinkMode: domain.RouteSinkSink, ContentRouting: []byte("{}"),
			},
			"mrg_2_single": {
				ID: "mrg_2_single", TenantID: "ten_1", Name: "Single", ModelSlug: "single",
				Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
				DraftVersion: 2, PublishedRevisionID: text("mrr_2"), ManagedMode: domain.RouteGroupManagedManual,
				AffinityMode: domain.RouteAffinitySession, SinkMode: domain.RouteSinkSink, ContentRouting: []byte("{}"),
			},
			"mrg_3_manual": {
				ID: "mrg_3_manual", TenantID: "ten_1", Name: "Manual", ModelSlug: "manual",
				Strategy: domain.RouteStrategyManual, ManualMemberRef: "mrm_4", Status: domain.RouteGroupPublished,
				DraftVersion: 2, PublishedRevisionID: text("mrr_3"), ManagedMode: domain.RouteGroupManagedManual,
				AffinityMode: domain.RouteAffinitySession, SinkMode: domain.RouteSinkSink, ContentRouting: []byte("{}"),
			},
			"mrg_4_draft": {
				ID: "mrg_4_draft", TenantID: "ten_1", Name: "DraftOnly", ModelSlug: "draft-only",
				Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupDraft,
				DraftVersion: 1, ManagedMode: domain.RouteGroupManagedManual,
				AffinityMode: domain.RouteAffinitySession, SinkMode: domain.RouteSinkSink, ContentRouting: []byte("{}"),
			},
			"mrg_5_stale_pub": {
				ID: "mrg_5_stale_pub", TenantID: "ten_1", Name: "StalePub", ModelSlug: "stale-pub",
				Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
				DraftVersion: 3, PublishedRevisionID: text("mrr_5"), ManagedMode: domain.RouteGroupManagedManual,
				AffinityMode: domain.RouteAffinitySession, SinkMode: domain.RouteSinkSink, ContentRouting: []byte("{}"),
			},
		},
		members: map[string][]sqlc.ModelRouteMember{
			"mrg_1_multi": {
				{ID: "mrm_1", TenantID: "ten_1", RouteGroupID: "mrg_1_multi", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: true},
				{ID: "mrm_2", TenantID: "ten_1", RouteGroupID: "mrg_1_multi", ProviderID: "mgw_keep", BackendModel: "claude-5", Protocol: "anthropic", Priority: 1, Weight: 1, Enabled: true},
			},
			"mrg_2_single": {
				{ID: "mrm_3", TenantID: "ten_1", RouteGroupID: "mrg_2_single", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: true},
			},
			"mrg_3_manual": {
				{ID: "mrm_4", TenantID: "ten_1", RouteGroupID: "mrg_3_manual", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: true},
				{ID: "mrm_5", TenantID: "ten_1", RouteGroupID: "mrg_3_manual", ProviderID: "mgw_keep", BackendModel: "claude-5", Protocol: "anthropic", Priority: 1, Weight: 1, Enabled: true},
			},
			"mrg_4_draft": {
				{ID: "mrm_6", TenantID: "ten_1", RouteGroupID: "mrg_4_draft", ProviderID: "mgw_del", BackendModel: "claude-5", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: true},
			},
			"mrg_5_stale_pub": {
				{ID: "mrm_7", TenantID: "ten_1", RouteGroupID: "mrg_5_stale_pub", ProviderID: "mgw_keep", BackendModel: "claude-5", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: true},
			},
		},
		revisions: map[string]sqlc.ModelRouteRevision{
			"mrr_1": {ID: "mrr_1", TenantID: "ten_1", RouteGroupID: "mrg_1_multi", RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: revMultiRaw},
			"mrr_2": {ID: "mrr_2", TenantID: "ten_1", RouteGroupID: "mrg_2_single", RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: revSingleRaw},
			"mrr_3": {ID: "mrr_3", TenantID: "ten_1", RouteGroupID: "mrg_3_manual", RevisionNo: 1, StrategySnapshot: stratManual, MembersSnapshot: revManualRaw},
			"mrr_5": {ID: "mrr_5", TenantID: "ten_1", RouteGroupID: "mrg_5_stale_pub", RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: revMultiRaw},
		},
	}

	q := sqlc.New(db)
	detached, err := detachFromRouteGroupsTx(
		context.Background(), q, clk, rec, "ten_1", "usr_1", "provider_deleted",
		func(m domain.RouteMember) bool { return m.ProviderID == "mgw_del" },
		func(dm *domain.DecisionModelConfig) bool { return dm != nil && dm.ProviderID == "mgw_del" },
	)
	if err != nil {
		t.Fatalf("detachFromRouteGroupsTx failed: %v", err)
	}

	actions := map[string]string{}
	for _, d := range detached {
		actions[d.ID] = d.Action
	}
	want := map[string]string{
		"mrg_1_multi":     routeDetachActionRepublished,
		"mrg_2_single":    routeDetachActionDisabled,
		"mrg_3_manual":    routeDetachActionDisabled,
		"mrg_4_draft":     routeDetachActionDraftUpdated,
		"mrg_5_stale_pub": routeDetachActionRepublished,
	}
	if len(actions) != len(want) {
		t.Fatalf("detached actions = %v, want %v", actions, want)
	}
	for gid, wantAct := range want {
		if actions[gid] != wantAct {
			t.Errorf("group %s action = %q, want %q", gid, actions[gid], wantAct)
		}
	}

	if db.groups["mrg_1_multi"].Status != domain.RouteGroupPublished || db.groups["mrg_1_multi"].DraftVersion != 4 || len(db.members["mrg_1_multi"]) != 1 || db.members["mrg_1_multi"][0].ProviderID != "mgw_keep" {
		t.Fatalf("mrg_1_multi unexpected state: group=%+v members=%+v", db.groups["mrg_1_multi"], db.members["mrg_1_multi"])
	}
	if db.groups["mrg_1_multi"].PublishedRevisionID.String == "mrr_1" {
		t.Fatal("mrg_1_multi must advance published_revision_id to new revision")
	}
	if db.groups["mrg_2_single"].Status != domain.RouteGroupDisabled || db.groups["mrg_2_single"].DraftVersion != 4 || len(db.members["mrg_2_single"]) != 0 {
		t.Fatalf("mrg_2_single must be disabled with draft_version=4 and 0 members: group=%+v members=%+v", db.groups["mrg_2_single"], db.members["mrg_2_single"])
	}
	if db.groups["mrg_3_manual"].Status != domain.RouteGroupDisabled || db.groups["mrg_3_manual"].DraftVersion != 4 || db.groups["mrg_3_manual"].ManualMemberRef != "" || len(db.members["mrg_3_manual"]) != 1 {
		t.Fatalf("mrg_3_manual must be disabled with draft_version=4, manual_member_ref cleared and surviving member kept: group=%+v members=%+v", db.groups["mrg_3_manual"], db.members["mrg_3_manual"])
	}
	if db.groups["mrg_4_draft"].Status != domain.RouteGroupDraft || db.groups["mrg_4_draft"].DraftVersion != 2 || len(db.members["mrg_4_draft"]) != 0 {
		t.Fatalf("mrg_4_draft must stay draft with draft_version=2 and 0 members: group=%+v members=%+v", db.groups["mrg_4_draft"], db.members["mrg_4_draft"])
	}
	if db.groups["mrg_5_stale_pub"].Status != domain.RouteGroupPublished || db.groups["mrg_5_stale_pub"].DraftVersion != 4 || db.groups["mrg_5_stale_pub"].PublishedRevisionID.String == "mrr_5" {
		t.Fatalf("mrg_5_stale_pub must republish a fresh revision with draft_version=4 without mgw_del: %+v", db.groups["mrg_5_stale_pub"])
	}
}

func TestRouteGroupDraftBatchBuilderCASAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("rejects duplicate group IDs before querying", func(t *testing.T) {
		t.Parallel()
		b := newRouteGroupDraftBatchBuilder("ten_1", 2)
		if err := b.add("mrg_a", 1, routeGroupDraftUpdate{SetStatus: true, Status: domain.RouteGroupDisabled}); err != nil {
			t.Fatalf("first add failed: %v", err)
		}
		err := b.add("mrg_a", 1, routeGroupDraftUpdate{SetStatus: true, Status: domain.RouteGroupDraft})
		if err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("expected invalid argument on duplicate id, got %v", err)
		}
	})

	t.Run("returns version conflict on partial hit or missing row", func(t *testing.T) {
		t.Parallel()
		db := &fakeDetachDB{
			groups: map[string]*sqlc.ModelRouteGroup{
				"mrg_ok":    {ID: "mrg_ok", TenantID: "ten_1", Status: domain.RouteGroupPublished, DraftVersion: 3},
				"mrg_stale": {ID: "mrg_stale", TenantID: "ten_1", Status: domain.RouteGroupPublished, DraftVersion: 5},
			},
		}
		q := sqlc.New(db)
		b := newRouteGroupDraftBatchBuilder("ten_1", 2)
		if err := b.add("mrg_ok", 3, routeGroupDraftUpdate{VersionDelta: 1, SetStatus: true, Status: domain.RouteGroupDisabled}); err != nil {
			t.Fatalf("add mrg_ok: %v", err)
		}
		if err := b.add("mrg_stale", 4, routeGroupDraftUpdate{VersionDelta: 1, SetStatus: true, Status: domain.RouteGroupDisabled}); err != nil {
			t.Fatalf("add mrg_stale: %v", err)
		}
		_, err := b.execute(context.Background(), q)
		if err == nil || errs.From(err).Code != errs.CodeConflict {
			t.Fatalf("expected conflict on stale expected_version, got %v", err)
		}

		bMissing := newRouteGroupDraftBatchBuilder("ten_1", 1)
		if err := bMissing.add("mrg_missing", 1, routeGroupDraftUpdate{VersionDelta: 1, SetStatus: true, Status: domain.RouteGroupDisabled}); err != nil {
			t.Fatalf("add mrg_missing: %v", err)
		}
		_, err = bMissing.execute(context.Background(), q)
		if err == nil || errs.From(err).Code != errs.CodeConflict {
			t.Fatalf("expected conflict on missing row, got %v", err)
		}
	})
}
