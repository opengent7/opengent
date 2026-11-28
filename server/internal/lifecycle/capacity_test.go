package lifecycle

import (
	"reflect"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestClusterMembersFree(t *testing.T) {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := clusterMembersFree([]byte(tc.cluster)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
