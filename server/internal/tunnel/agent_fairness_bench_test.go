package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func startFairnessBenchAgent(b *testing.B, dial Dialer) (*Hub, string) {
	b.Helper()
	ca, _, _, err := pki.GenerateCA("Fairness Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	rec := newRecorder()
	red := &redeemer{tokens: map[string]string{"bench-token": "tgt_1"}}
	hub := NewHub(HubConfig{Logger: quiet, Handler: rec, CA: ca, HeartbeatInterval: 10 * time.Second})

	enrollCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	enrollSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{enrollCert},
	})))
	tunnelv1.RegisterEnrollmentServiceServer(enrollSrv, &EnrollmentServer{
		CA: ca, Redeemer: red, CertTTL: time.Hour, Logger: quiet,
	})
	enrollLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	go func() { _ = enrollSrv.Serve(enrollLn) }()
	b.Cleanup(enrollSrv.Stop)

	hubCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	hubLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	hubSrv := grpc.NewServer(ServerOptions(ServerTLSConfig(hubCert, ca))...)
	hub.Register(hubSrv)
	go func() { _ = hubSrv.Serve(hubLn) }()
	b.Cleanup(hubSrv.Stop)

	e, err := Enroll(context.Background(), enrollLn.Addr().String(), "localhost",
		CertificateFingerprint(ca.Certificate()), "bench-token", &tunnelv1.NodeInfo{Hostname: "bench-node"})
	if err != nil {
		b.Fatal(err)
	}

	agent := NewAgent(AgentConfig{
		Address:           hubLn.Addr().String(),
		ServerName:        "localhost",
		CA:                e.CA,
		Certs:             NewMemoryCertStore(e.Cert),
		Node:              func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "bench-node"} },
		heartbeatInterval: 10 * time.Second,
		Handler:           make(controls, 16),
		Dial:              dial,
		Logger:            quiet,
	})
	actx, acancel := context.WithCancel(context.Background())
	adone := make(chan struct{})
	go func() { _ = agent.Run(actx); close(adone) }()
	b.Cleanup(func() { acancel(); <-adone })

	select {
	case <-rec.connected:
	case <-time.After(10 * time.Second):
		b.Fatal("agent did not connect")
	}
	for !hub.Connected(e.NodeID) {
		time.Sleep(time.Millisecond)
	}
	return hub, e.NodeID
}

func BenchmarkAgentOpenStreamFairness(b *testing.B) {
	const (
		healthyInstances = 4
		opensPerInstance = 8
		healthyBatch     = healthyInstances * opensPerInstance
		noisyBurst       = 160
	)

	for _, withNoisy := range []bool{false, true} {
		name := "Normal"
		if withNoisy {
			name = "NoisyNeighborFlood"
		}
		b.Run(name, func(b *testing.B) {
			releaseNoisy := make(chan struct{})
			var (
				noisyInflight atomic.Int64
				noisyRejected atomic.Int64
			)
			dial := func(dctx context.Context, instanceID string, _ uint32) (net.Conn, error) {
				if instanceID == "ins_noisy" {
					noisyInflight.Add(1)
					defer noisyInflight.Add(-1)
					select {
					case <-releaseNoisy:
						return nil, errors.New("released")
					case <-dctx.Done():
						return nil, dctx.Err()
					}
				}
				c1, c2 := net.Pipe()
				go func() {
					_, _ = io.Copy(io.Discard, c2)
					_ = c2.Close()
				}()
				return c1, nil
			}

			hub, nodeID := startFairnessBenchAgent(b, dial)

			noisyCtx, cancelNoisy := context.WithCancel(context.Background())
			var noisyWg sync.WaitGroup
			b.Cleanup(func() {
				cancelNoisy()
				select {
				case <-releaseNoisy:
				default:
					close(releaseNoisy)
				}
				noisyWg.Wait()
			})

			if withNoisy {
				for range noisyBurst {
					noisyWg.Add(1)
					go func() {
						defer noisyWg.Done()
						for noisyCtx.Err() == nil {
							c, err := hub.OpenStream(noisyCtx, nodeID, "ins_noisy", 3774)
							if err != nil {
								noisyRejected.Add(1)
								select {
								case <-time.After(20 * time.Millisecond):
								case <-noisyCtx.Done():
									return
								}
								continue
							}
							_ = c.Close()
						}
					}()
				}
				deadline := time.Now().Add(5 * time.Second)
				for noisyInflight.Load() < maxPerInstanceDataOpens || noisyRejected.Load() < int64(noisyBurst-maxPerInstanceDataOpens) {
					if time.Now().After(deadline) {
						b.Fatalf("noisy flood did not settle: inflight=%d rejected=%d", noisyInflight.Load(), noisyRejected.Load())
					}
					time.Sleep(time.Millisecond)
				}
			}

			var (
				healthyOK       atomic.Int64
				healthyRejected atomic.Int64
			)

			b.ReportAllocs()
			b.ResetTimer()
			start := time.Now()
			for range b.N {
				var wg sync.WaitGroup
				for inst := range healthyInstances {
					instID := fmt.Sprintf("ins_healthy_%d", inst)
					for range opensPerInstance {
						wg.Add(1)
						go func(id string) {
							defer wg.Done()
							ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
							defer cancel()
							conn, err := hub.OpenStream(ctx, nodeID, id, 3774)
							if err != nil {
								healthyRejected.Add(1)
								return
							}
							healthyOK.Add(1)
							_ = conn.Close()
						}(instID)
					}
				}
				wg.Wait()
			}
			elapsed := time.Since(start)
			endInflight := noisyInflight.Load()
			b.StopTimer()

			totalAttempts := float64(healthyBatch * b.N)
			okCount := float64(healthyOK.Load())
			b.ReportMetric(okCount/totalAttempts*100, "healthy_ok_%")
			b.ReportMetric(okCount/elapsed.Seconds(), "healthy_opens/s")
			b.ReportMetric(float64(healthyRejected.Load())/float64(b.N), "healthy_rej/op")
			b.ReportMetric(float64(endInflight), "noisy_inflight")
		})
	}
}
