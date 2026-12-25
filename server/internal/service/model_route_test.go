package service

import (
	"fmt"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCatalogIndexMatchesLinearScan(t *testing.T) {
	entries := []sqlc.ListModelRouteCatalogEntriesRow{
		{ID: "mce_1", ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "", Protocols: []string{domain.GatewayProtocolChat}},
		{ID: "mce_2", ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "v2", Protocols: []string{domain.GatewayProtocolResponses}},
		{ID: "mce_3", ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "", Protocols: []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses}},
		{ID: "mce_4", ProviderID: "mgw_2", BackendModel: "claude-3", BackendRouteRef: "", Protocols: []string{domain.GatewayProtocolAnthropic}},
	}
	idx := newCatalogIndex(entries)
	queries := []domain.RouteMember{
		{ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "", Protocol: domain.GatewayProtocolChat},
		{ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "", Protocol: domain.GatewayProtocolResponses},
		{ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "v2", Protocol: domain.GatewayProtocolResponses},
		{ProviderID: "mgw_1", BackendModel: "gpt-4o", BackendRouteRef: "v2", Protocol: domain.GatewayProtocolChat},
		{ProviderID: "mgw_2", BackendModel: "claude-3", BackendRouteRef: "", Protocol: domain.GatewayProtocolAnthropic},
		{ProviderID: "mgw_3", BackendModel: "missing", BackendRouteRef: "", Protocol: domain.GatewayProtocolChat},
	}
	for _, m := range queries {
		got, gotOK := idx.serves(m)
		want, wantOK := catalogServes(entries, m)
		if gotOK != wantOK || got.ID != want.ID {
			t.Errorf("serves(%+v) = (%q, %v), want (%q, %v)", m, got.ID, gotOK, want.ID, wantOK)
		}
	}
}

func BenchmarkCatalogResolution(b *testing.B) {
	const numProviders = 10
	const modelsPerProvider = 50
	entries := make([]sqlc.ListModelRouteCatalogEntriesRow, 0, numProviders*modelsPerProvider)
	for p := range numProviders {
		pid := fmt.Sprintf("mgw_%02d", p)
		for m := range modelsPerProvider {
			entries = append(entries, sqlc.ListModelRouteCatalogEntriesRow{
				ID:           fmt.Sprintf("mce_%02d_%03d", p, m),
				ProviderID:   pid,
				BackendModel: fmt.Sprintf("model-%03d", m),
				Protocols:    []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses},
			})
		}
	}
	members := make([]domain.RouteMember, 0, 40)
	for i := range 40 {
		members = append(members, domain.RouteMember{
			ProviderID:   fmt.Sprintf("mgw_%02d", i%numProviders),
			BackendModel: fmt.Sprintf("model-%03d", (i*7)%modelsPerProvider),
			Protocol:     domain.GatewayProtocolResponses,
		})
	}
	b.Run("linear-scan", func(b *testing.B) {
		for b.Loop() {
			found := 0
			for _, m := range members {
				if _, ok := catalogServes(entries, m); ok {
					found++
				}
			}
			if found != len(members) {
				b.Fatalf("found=%d", found)
			}
		}
	})
	b.Run("indexed", func(b *testing.B) {
		for b.Loop() {
			idx := newCatalogIndex(entries)
			found := 0
			for _, m := range members {
				if _, ok := idx.serves(m); ok {
					found++
				}
			}
			if found != len(members) {
				b.Fatalf("found=%d", found)
			}
		}
	})
}

func BenchmarkHighFanoutCatalogRoutes(b *testing.B) {
	const (
		numProviders = 40
		modelsPerPro = 50
		numGroups    = 100
		membersPerG  = 8
	)
	entries := make([]sqlc.ListModelRouteCatalogEntriesRow, 0, numProviders*modelsPerPro)
	for p := range numProviders {
		pid := fmt.Sprintf("mgw_%03d", p)
		for m := range modelsPerPro {
			entries = append(entries, sqlc.ListModelRouteCatalogEntriesRow{
				ID:           fmt.Sprintf("mce_%03d_%03d", p, m),
				ProviderID:   pid,
				BackendModel: fmt.Sprintf("model-%03d", m),
				Protocols:    []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic},
			})
		}
	}
	type groupMembers struct {
		members []domain.RouteMember
	}
	groups := make([]groupMembers, numGroups)
	for g := range numGroups {
		ms := make([]domain.RouteMember, membersPerG)
		for j := range membersPerG {
			p := (g*membersPerG + j) % numProviders
			m := (g + j*7) % modelsPerPro
			ms[j] = domain.RouteMember{
				ProviderID:   fmt.Sprintf("mgw_%03d", p),
				BackendModel: fmt.Sprintf("model-%03d", m),
				Protocol:     domain.GatewayProtocolResponses,
			}
		}
		groups[g] = groupMembers{members: ms}
	}
	protocols := []string{
		domain.GatewayProtocolAnthropic,
		domain.GatewayProtocolResponses,
		domain.GatewayProtocolChat,
		"gemini",
	}

	b.Run("2000entries-100groups-8members-4protos/before-linear-scan", func(b *testing.B) {
		for b.Loop() {
			var providerIDs []string
			for _, g := range groups {
				for _, m := range g.members {
					if !containsStr(providerIDs, m.ProviderID) {
						providerIDs = append(providerIDs, m.ProviderID)
					}
				}
			}
			hits := 0
			for _, g := range groups {
				for range protocols {
					for _, m := range g.members {
						if _, ok := catalogServes(entries, m); ok {
							hits++
						}
					}
				}
			}
			if hits != numGroups*len(protocols)*membersPerG || len(providerIDs) != numProviders {
				b.Fatalf("hits=%d providers=%d", hits, len(providerIDs))
			}
		}
	})

	b.Run("2000entries-100groups-8members-4protos/after-catalog-index", func(b *testing.B) {
		for b.Loop() {
			seen := make(map[string]struct{}, numProviders)
			var providerIDs []string
			for _, g := range groups {
				for _, m := range g.members {
					if _, ok := seen[m.ProviderID]; !ok {
						seen[m.ProviderID] = struct{}{}
						providerIDs = append(providerIDs, m.ProviderID)
					}
				}
			}
			catalog := newCatalogIndex(entries)
			hits := 0
			for _, g := range groups {
				for range protocols {
					for _, m := range g.members {
						if _, ok := catalog.serves(m); ok {
							hits++
						}
					}
				}
			}
			if hits != numGroups*len(protocols)*membersPerG || len(providerIDs) != numProviders {
				b.Fatalf("hits=%d providers=%d", hits, len(providerIDs))
			}
		}
	})
}

func containsStr(ss []string, target string) bool {
	for _, s := range ss {
		if s == target {
			return true
		}
	}
	return false
}
