package docker_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/provider/docker"
)

type dockerNode struct{ *docker.Provider }

func (dockerNode) Info(context.Context) (docker.Capacity, error)       { return docker.Capacity{}, nil }
func (dockerNode) ExternalUsage(context.Context) (int64, int64, error) { return 0, 0, nil }

func TestDockerNodeReportsProtectedIdentityCapabilities(t *testing.T) {
	node := nodeagent.New(dockerNode{&docker.Provider{}}, "test", slog.Default())
	if info := node.NodeInfo(); info.GetDataProtection() || info.GetInPlaceIdentityRepair() {
		t.Fatal("unconfigured WAL advertised protection")
	}
	node.SetStateDir(t.TempDir())
	if info := node.NodeInfo(); !info.GetDataProtection() || !info.GetInPlaceIdentityRepair() {
		t.Fatal("Docker node missing protection or identity repair capability")
	}
}
