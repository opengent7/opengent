package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type benchDataStream struct {
	grpc.ServerStream
	ctx    context.Context
	cancel context.CancelFunc
	first  *tunnelv1.DataFrame
	sent   atomic.Bool
}

func (s *benchDataStream) Context() context.Context { return s.ctx }

func (s *benchDataStream) Recv() (*tunnelv1.DataFrame, error) {
	if s.sent.CompareAndSwap(false, true) {
		return s.first, nil
	}
	<-s.ctx.Done()
	return nil, io.EOF
}

func (s *benchDataStream) Send(f *tunnelv1.DataFrame) error {
	if f.GetFin() {
		s.cancel()
	}
	return nil
}

func BenchmarkHubOpenStreamAndConnected(b *testing.B) {
	const numSessions = 100

	h := NewHub(HubConfig{Logger: quiet})
	nodeIDs := make([]string, numSessions)
	peerCtxs := make([]context.Context, numSessions)
	sessions := make([]*session, numSessions)

	var pumpWg sync.WaitGroup
	for i := range numSessions {
		nodeID := ids.New(ids.Node)
		nodeIDs[i] = nodeID
		cert := &x509.Certificate{
			Subject:      pkix.Name{CommonName: nodeID},
			SerialNumber: big.NewInt(int64(i + 1)),
			URIs:         []*url.URL{pki.NodeURI(nodeID)},
		}
		pctx := peer.NewContext(context.Background(), &peer.Peer{
			AuthInfo: credentials.TLSInfo{
				State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}},
			},
		})
		peerCtxs[i] = pctx
		s := &session{
			nodeID:     nodeID,
			certSerial: cert.SerialNumber.Text(16),
			send:       make(chan queuedControl, 256),
			done:       make(chan struct{}),
			cancel:     func() {},
		}
		sessions[i] = s
		h.sessions[nodeID] = s

		pumpWg.Add(1)
		go func(sess *session, baseCtx context.Context) {
			defer pumpWg.Done()
			for {
				select {
				case q := <-sess.send:
					open := q.msg.GetOpenStream()
					if open == nil {
						continue
					}
					ctx, cancel := context.WithCancel(baseCtx)
					ds := &benchDataStream{
						ctx:    ctx,
						cancel: cancel,
						first:  &tunnelv1.DataFrame{StreamId: open.GetStreamId()},
					}
					go func() {
						if err := h.OpenData(ds); err != nil {
							b.Error(err)
						}
					}()
				case <-sess.done:
					return
				}
			}
		}(s, pctx)
	}
	b.Cleanup(func() {
		for _, s := range sessions {
			close(s.done)
		}
		pumpWg.Wait()
	})

	stopReaders := make(chan struct{})
	var readerWg sync.WaitGroup
	for r := range 4 {
		readerWg.Add(1)
		go func(offset int) {
			defer readerWg.Done()
			i := offset
			for {
				select {
				case <-stopReaders:
					return
				default:
					_ = h.Connected(nodeIDs[i%numSessions])
					i++
				}
			}
		}(r)
	}
	b.Cleanup(func() {
		close(stopReaders)
		readerWg.Wait()
	})

	var seq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for pb.Next() {
			idx := int(seq.Add(1) % numSessions)
			conn, err := h.OpenStream(ctx, nodeIDs[idx], "ins_1", 3774)
			if err != nil {
				b.Error(err)
				return
			}
			_ = conn.Close()
		}
	})
	b.StopTimer()
}
