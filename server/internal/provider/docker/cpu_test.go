package docker

import (
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestContainerCPUMillis(t *testing.T) {
	for _, tc := range []struct {
		name string
		hc   *container.HostConfig
		want int64
	}{
		{"nil host config", nil, 0},
		{"unlimited", &container.HostConfig{}, 0},
		{"nano cpus", &container.HostConfig{Resources: container.Resources{NanoCPUs: 1_500_000_000, CPUQuota: 50_000}}, 1500},
		{"quota with explicit period", &container.HostConfig{Resources: container.Resources{CPUQuota: 100_000, CPUPeriod: 50_000}}, 2000},
		{"quota with default cfs period", &container.HostConfig{Resources: container.Resources{CPUQuota: 250_000}}, 2500},
		{"negative quota unlimited", &container.HostConfig{Resources: container.Resources{CPUQuota: -1, CPUPeriod: 100_000}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := containerCPUMillis(tc.hc); got != tc.want {
				t.Fatalf("containerCPUMillis() = %d, want %d", got, tc.want)
			}
		})
	}
}
