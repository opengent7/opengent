package lifecycle

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func buildNodesJSON(count int, truncatedField string) string {
	items := make([]string, count)
	for i := range count {
		items[i] = fmt.Sprintf(`{"name":"n-%d","ready":true,"allocatable":{"cpu_millis":1000,"memory_bytes":1000}}`, i)
	}
	prefix := "{"
	if truncatedField != "" {
		prefix += truncatedField + ","
	}
	return prefix + `"nodes":[` + strings.Join(items, ",") + `]}`
}

func TestClusterMembersFree(t *testing.T) {
	want500 := make([]domain.Resources, 500)
	for i := range want500 {
		want500[i] = domain.Resources{CPUMillis: 1000, MemoryBytes: 1000}
	}
	for _, tc := range []struct {
		name    string
		cluster string
		want    []domain.Resources
	}{
		{"docker node", `{}`, nil},
		{"docker node with empty cluster info", `{"version":"","nodes":null}`, nil},
		{"invalid", `not json`, nil},
		{
			"ready members only",
			`{"nodes":[
				{"name":"a","ready":true,"allocatable":{"cpu_millis":4000,"memory_bytes":8000},"requested":{"cpu_millis":1500,"memory_bytes":3000}},
				{"name":"b","ready":false,"allocatable":{"cpu_millis":4000,"memory_bytes":8000}},
				{"name":"c","ready":true,"allocatable":{"cpu_millis":2000,"memory_bytes":4000}}
			]}`,
			[]domain.Resources{{CPUMillis: 2500, MemoryBytes: 5000}, {CPUMillis: 2000, MemoryBytes: 4000}},
		},
		{"no ready member", `{"nodes":[{"name":"a","ready":false}]}`, []domain.Resources{{}}},
		{
			"truncated member list leaves final decision to k8s",
			`{"nodes_truncated":true,"nodes":[{"name":"a","ready":true,"allocatable":{"cpu_millis":1000,"memory_bytes":1000}}]}`,
			nil,
		},
		{
			"legacy 500-node record without nodes_truncated falls back conservatively",
			buildNodesJSON(500, ""),
			nil,
		},
		{
			"explicit non-truncated 500-node record checks members",
			buildNodesJSON(500, `"nodes_truncated":false`),
			want500,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := clusterScheduleFilter("", []byte(tc.cluster), ""); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestClusterScheduleFilterMixedArch(t *testing.T) {
	mixedCluster := []byte(`{"nodes":[
		{"name":"arm-first","arch":"arm64","ready":true,"allocatable":{"cpu_millis":4000,"memory_bytes":8000}},
		{"name":"amd-second","arch":"amd64","ready":true,"allocatable":{"cpu_millis":4000,"memory_bytes":8000},"requested":{"cpu_millis":1000,"memory_bytes":2000}}
	]}`)

	members, ok := clusterScheduleFilter("arm64", mixedCluster, "amd64")
	if !ok || !reflect.DeepEqual(members, []domain.Resources{{CPUMillis: 3000, MemoryBytes: 6000}}) {
		t.Fatalf("mixed cluster filter for amd64 = (%+v, %v), want ([{3000 6000}], true)", members, ok)
	}

	armOnly := []byte(`{"nodes":[{"name":"arm-only","arch":"arm64","ready":true,"allocatable":{"cpu_millis":8000,"memory_bytes":16000}}]}`)
	if _, ok := clusterScheduleFilter("arm64", armOnly, "amd64"); ok {
		t.Fatal("arm64-only cluster must reject amd64 image")
	}

	if got, complete := NodeArchesKnown("arm64", mixedCluster); !complete || !reflect.DeepEqual(got, []string{"arm64", "amd64"}) {
		t.Fatalf("NodeArchesKnown = (%v, %v), want ([arm64 amd64], true)", got, complete)
	}

	allCordoned := []byte(`{"nodes_truncated":false,"nodes":[
		{"name":"n1","arch":"amd64","ready":false,"allocatable":{"cpu_millis":8000,"memory_bytes":16000}},
		{"name":"n2","arch":"arm64","ready":false,"allocatable":{"cpu_millis":8000,"memory_bytes":16000}}
	]}`)
	if got, complete := NodeArchesKnown("amd64", allCordoned); !complete || len(got) != 0 {
		t.Fatalf("NodeArchesKnown on all-cordoned cluster = (%v, %v), want (empty, true)", got, complete)
	}

	unpopulatedCluster := []byte(`{"version":"v1.36.2+k3s1","runtime_classes":[{"name":"gvisor","handler":"runsc"}]}`)
	if got := CandidateArches("amd64", unpopulatedCluster); !reflect.DeepEqual(got, []string{"amd64"}) {
		t.Fatalf("CandidateArches on cluster without member nodes = %v, want [amd64]", got)
	}
	unpopulatedZeroCount := []byte(`{"version":"v1.36.2+k3s1","node_count":0,"ready_node_count":0,"ready_arches":[]}`)
	if got := CandidateArches("amd64", unpopulatedZeroCount); !reflect.DeepEqual(got, []string{"amd64"}) {
		t.Fatalf("CandidateArches on zero-member cluster snapshot = %v, want [amd64]", got)
	}
	if _, ok := clusterScheduleFilter("amd64", unpopulatedZeroCount, "amd64"); !ok {
		t.Fatal("cluster without member list must fall back to node arch amd64")
	}
	unpopulatedEmptyArrays := []byte(`{"nodes":[],"ready_arches":[]}`)
	if got := CandidateArches("amd64", unpopulatedEmptyArrays); !reflect.DeepEqual(got, []string{"amd64"}) {
		t.Fatalf("CandidateArches on empty nodes/ready_arches without node_count = %v, want [amd64]", got)
	}
	if _, ok := clusterScheduleFilter("amd64", unpopulatedEmptyArrays, "amd64"); !ok {
		t.Fatal("empty nodes/ready_arches without node_count must fall back to node arch amd64")
	}

	legacyTruncated500 := []byte(buildNodesJSON(500, ""))
	if _, complete := NodeArchesKnown("arm64", legacyTruncated500); complete {
		t.Fatal("legacy 500-node snapshot without ready_arches must report complete=false")
	}
	if got := CandidateArches("arm64", legacyTruncated500); !reflect.DeepEqual(got, []string{"arm64", "amd64"}) {
		t.Fatalf("CandidateArches on legacy 500-node snapshot = %v, want [arm64 amd64]", got)
	}
	if got := CandidateArches("amd64", allCordoned); len(got) != 0 {
		t.Fatalf("CandidateArches on all-cordoned cluster = %v, want empty", got)
	}
	if _, ok := clusterScheduleFilter("arm64", legacyTruncated500, "amd64"); !ok {
		t.Fatal("legacy truncated snapshot without ready_arches must not reject amd64 before k8s scheduling")
	}

	truncatedArmOnly := []byte(`{"nodes_truncated":true,"ready_arches":["arm64"],"nodes":[
		{"name":"arm-1","arch":"arm64","ready":true,"allocatable":{"cpu_millis":4000,"memory_bytes":8000}}
	]}`)
	if _, ok := clusterScheduleFilter("arm64", truncatedArmOnly, "amd64"); ok {
		t.Fatal("truncated snapshot with ready_arches=[arm64] must reject amd64")
	}

	truncatedWithReadyArches := []byte(`{"nodes_truncated":true,"ready_arches":["amd64","arm64"],"nodes":[
		{"name":"arm-1","arch":"arm64","ready":true,"allocatable":{"cpu_millis":4000,"memory_bytes":8000}}
	]}`)
	arches, complete := NodeArchesKnown("arm64", truncatedWithReadyArches)
	if !complete || !reflect.DeepEqual(arches, []string{"amd64", "arm64"}) {
		t.Fatalf("NodeArchesKnown on truncated snapshot with ready_arches = (%v, %v), want ([amd64 arm64], true)", arches, complete)
	}
	if _, ok := clusterScheduleFilter("arm64", truncatedWithReadyArches, "amd64"); !ok {
		t.Fatal("truncated snapshot with ready_arches=[amd64,arm64] must accept amd64")
	}
}
