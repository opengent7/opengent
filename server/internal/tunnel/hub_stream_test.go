package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/url"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type pendingDataStream struct {
	grpc.ServerStream
	ctx   context.Context
	first *tunnelv1.DataFrame
}

func (s *pendingDataStream) Context() context.Context           { return s.ctx }
func (s *pendingDataStream) Recv() (*tunnelv1.DataFrame, error) { return s.first, nil }
func (*pendingDataStream) Send(*tunnelv1.DataFrame) error       { return nil }

func TestOpenDataAbandonedRequest(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name := "connection"
		if failed {
			name = "dial error"
		}
		t.Run(name, func(t *testing.T) {
			nodeID := ids.New(ids.Node)
			cert := &x509.Certificate{
				Subject: pkix.Name{CommonName: nodeID}, SerialNumber: big.NewInt(1),
				URIs: []*url.URL{pki.NodeURI(nodeID)},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
				State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}},
			}})
			p := &pendingStream{nodeID: nodeID, ready: make(chan openResult), done: make(chan struct{})}
			// 模拟 OpenData 已领取 pending、但 OpenStream 在结果交付前取消的情况。
			close(p.done)
			h := NewHub(HubConfig{})
			h.pending["abandoned"] = p
			first := &tunnelv1.DataFrame{StreamId: "abandoned"}
			if failed {
				first.Error = "dial failed"
			}
			finished := make(chan error, 1)
			go func() { finished <- h.OpenData(&pendingDataStream{ctx: ctx, first: first}) }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("OpenData retained a stream whose opening request had ended")
			}
		})
	}
}
