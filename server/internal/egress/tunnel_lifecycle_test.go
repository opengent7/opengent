package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const flowIP = "93.184.216.34"

func flowRule(host string) *tunnelv1.EgressRule {
	return &tunnelv1.EgressRule{Domain: host, Action: ActionAllow, Ports: []uint32{443}}
}

func flowMessage(id string, rules ...*tunnelv1.EgressRule) *tunnelv1.EgressPolicy {
	return &tunnelv1.EgressPolicy{
		Instances: []*tunnelv1.EgressInstance{{InstanceId: id, TenantId: "tenant", ProjectId: "project", Policy: "policy"}},
		Policies:  map[string]*tunnelv1.EgressRules{"policy": {Rules: rules}},
	}
}

func setFlowRules(t *testing.T, proxy *TunnelEgress, id string, rules ...*tunnelv1.EgressRule) {
	t.Helper()
	if err := proxy.SetPolicy(id, flowMessage(id, rules...)); err != nil {
		t.Fatal(err)
	}
}

func flowProxy() *TunnelEgress {
	resolve := func(_ context.Context, name string) ([]netip.Addr, error) {
		ip := flowIP
		switch name {
		case "private.example":
			ip = "10.1.1.1"
		case "metadata.example":
			ip = "169.254.169.254"
		}
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	}
	return NewTunnelEgress(TunnelEgressConfig{
		BlockPrivate: true, Logger: slog.Default(),
		Resolve:    resolve,
		ResolveAll: resolve,
		Dial: func(_ context.Context, _, _ string) (net.Conn, error) {
			conn, peer := net.Pipe()
			go func() {
				defer func() { _ = peer.Close() }()
				_, _ = io.Copy(peer, peer)
			}()
			return conn, nil
		},
	})
}

type flowStream struct {
	net.Conn
	done <-chan struct{}
}

func startFlow(t *testing.T, serve func(net.Conn), host string, transparent, publicOnly bool, status int) flowStream {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = server.Close() }()
		serve(server)
	}()
	stream := flowStream{client, done}
	if transparent {
		stream.echo(t, "GET / HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
		return stream
	}
	header := ""
	if publicOnly {
		header = HeaderPublicOnly + ": 1\r\n"
	}
	go func() {
		_, _ = fmt.Fprintf(client, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n%s\r\n", host, host, header)
	}()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("%s CONNECT response: %v", host, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != status {
		t.Fatalf("%s CONNECT status %d, want %d", host, resp.StatusCode, status)
	}
	return stream
}

func tunnelFlow(t *testing.T, proxy *TunnelEgress, id, host string, status int) flowStream {
	t.Helper()
	return startFlow(t, func(conn net.Conn) {
		proxy.Serve(t.Context(), id, TunnelModeConnect, 0, conn)
	}, host, false, false, status)
}

func (s flowStream) echo(t *testing.T, message string) {
	t.Helper()
	_ = s.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(s, message); err != nil {
		t.Fatalf("flow write: %v", err)
	}
	buf := make([]byte, len(message))
	if _, err := io.ReadFull(s, buf); err != nil || string(buf) != message {
		t.Fatalf("flow echo: got %q, %v", buf, err)
	}
}

func (s flowStream) closed(t *testing.T) {
	t.Helper()
	synctest.Wait()
	select {
	case <-s.done:
		if _, err := io.WriteString(s, "late"); err == nil {
			t.Fatal("revoked stream still accepts data")
		}
	default:
		t.Fatal("revoked stream still running")
	}
}

func TestTunnelFlowExpiryWithoutRefresh(t *testing.T) {
	for _, cause := range []string{"allow expiry", "missing refresh"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				proxy := flowProxy()
				rule := flowRule("api.example")
				if cause == "allow expiry" {
					rule.ExpiresAtUnix = time.Now().Add(15 * time.Second).Unix()
				}
				setFlowRules(t, proxy, "lost", rule)
				setFlowRules(t, proxy, "live", flowRule("api.example"))
				lost := tunnelFlow(t, proxy, "lost", "api.example", 200)
				live := tunnelFlow(t, proxy, "live", "api.example", 200)
				for i := 1; i <= 60; i++ {
					time.Sleep(time.Second)
					if i%30 == 0 {
						setFlowRules(t, proxy, "live", flowRule("api.example"))
					}
					live.echo(t, "live")
					if i < 15 || (cause == "missing refresh" && i < 55) {
						lost.echo(t, "lost")
					}
					if cause == "allow expiry" && i == 18 {
						lost.closed(t)
					}
				}
				lost.closed(t)
				tunnelFlow(t, proxy, "lost", "api.example", 403)
				setFlowRules(t, proxy, "lost", flowRule("api.example"))
				tunnelFlow(t, proxy, "lost", "api.example", 200).echo(t, "restored")
				live.echo(t, "live")
			})
		})
	}
}

func TestTunnelFlowPolicyReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		api, other, unrelated := flowRule("api.example"), flowRule("other.example"), flowRule("another.example")
		setFlowRules(t, proxy, "one", api, other)
		a := tunnelFlow(t, proxy, "one", "API.example.", 200)
		b := startFlow(t, func(c net.Conn) {
			proxy.Serve(t.Context(), "one", TunnelModeTransparent, 443, c)
		}, "other.example", true, false, 200)
		for _, rules := range [][]*tunnelv1.EgressRule{{api, other}, {api, other, unrelated}, {unrelated, other, api}} {
			setFlowRules(t, proxy, "one", rules...)
			synctest.Wait()
			a.echo(t, "api")
			b.echo(t, "other")
		}
		api.Ports = []uint32{80}
		setFlowRules(t, proxy, "one", api, other)
		a.closed(t)
		b.echo(t, "other")
		tunnelFlow(t, proxy, "one", "api.example", 403)
		proxy.Forget("one")
		setFlowRules(t, proxy, "one", other)
		b.closed(t)
		tunnelFlow(t, proxy, "one", "other.example", 200).echo(t, "new")
	})
}

func TestTunnelFlowPinnedAddressAndPrivatePolicy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		api, private, metadata := flowRule("api.example"), flowRule("private.example"), flowRule("metadata.example")
		private.Platform, metadata.Platform = true, true
		setFlowRules(t, proxy, "one", api, private, metadata)
		var calls atomic.Int32
		resolve := proxy.proxy.Resolve
		proxy.proxy.Resolve = func(ctx context.Context, name string) ([]netip.Addr, error) {
			if name == api.Domain && calls.Add(1) > 1 {
				return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
			}
			return resolve(ctx, name)
		}
		a := tunnelFlow(t, proxy, "one", api.Domain, 200)
		b := tunnelFlow(t, proxy, "one", private.Domain, 200)
		tunnelFlow(t, proxy, "one", metadata.Domain, 403)
		startFlow(t, func(c net.Conn) {
			proxy.Serve(t.Context(), "one", TunnelModeConnect, 0, c)
		}, private.Domain, false, true, 403)
		deny := &tunnelv1.EgressRule{Cidr: flowIP + "/32", Action: ActionDeny}
		setFlowRules(t, proxy, "one", api, private, deny)
		a.closed(t)
		b.echo(t, "private")
		if calls.Load() != 1 {
			t.Fatal("active flow re-resolved its original destination")
		}
		private.Platform = false
		setFlowRules(t, proxy, "one", api, private)
		b.closed(t)
		tunnelFlow(t, proxy, "one", private.Domain, 403)
		tunnelFlow(t, proxy, "one", api.Domain, 200).echo(t, "new IP")
	})
}

func TestTunnelFlowRejectsStaleDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		api := flowRule("api.example")
		setFlowRules(t, proxy, "one", api)
		dial := proxy.proxy.Dial
		proxy.proxy.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			proxy.Forget("one")
			setFlowRules(t, proxy, "one", api)
			return dial(ctx, network, address)
		}
		tunnelFlow(t, proxy, "one", api.Domain, 403)
	})
}

func TestTunnelFlowExpiredBeforeRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		api := flowRule("api.example")
		api.ExpiresAtUnix = time.Now().Add(time.Second).Unix()
		setFlowRules(t, proxy, "one", api)
		s := tunnelFlow(t, proxy, "one", api.Domain, 200)
		time.Sleep(time.Second)
		setFlowRules(t, proxy, "one", flowRule("api.example"))
		s.closed(t)
		fresh := tunnelFlow(t, proxy, "one", api.Domain, 200)
		fresh.echo(t, "renewed")
		setFlowRules(t, proxy, "one", api)
		fresh.closed(t)
		tunnelFlow(t, proxy, "one", api.Domain, 403)
	})
}

func TestTunnelFlowRevokeAndResume(t *testing.T) {
	for _, cause := range []string{"empty", "other instance", "malformed", "negative expiry", "ambiguous", "different tenant", "different project", "cancel"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				proxy := flowProxy()
				api := flowRule("api.example")
				setFlowRules(t, proxy, "one", api)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stream := startFlow(t, func(c net.Conn) { proxy.Serve(ctx, "one", TunnelModeConnect, 0, c) }, api.Domain, false, false, 200)
				msg := flowMessage("one", api)
				switch cause {
				case "empty":
					msg.Instances = nil
				case "other instance":
					msg.Instances[0].InstanceId = "two"
				case "malformed":
					api.Ports = []uint32{65536}
				case "negative expiry":
					api.ExpiresAtUnix = -1
				case "ambiguous":
					msg.Instances = append(msg.Instances, msg.Instances[0])
				case "different tenant":
					msg.Instances[0].TenantId = "other"
				case "different project":
					msg.Instances[0].ProjectId = "other"
				case "cancel":
					cancel()
				}
				err := proxy.SetPolicy("one", msg)
				if (err != nil) != (cause == "malformed" || cause == "negative expiry" || cause == "ambiguous") {
					t.Fatalf("policy update: %v", err)
				}
				stream.closed(t)
				switch cause {
				case "empty", "other instance", "malformed", "negative expiry", "ambiguous":
					tunnelFlow(t, proxy, "one", api.Domain, 403)
				}
				setFlowRules(t, proxy, "one", flowRule("api.example"))
				tunnelFlow(t, proxy, "one", api.Domain, 200).echo(t, "new")
			})
		})
	}
}

func TestTunnelFlowChecksAfterResolutionAndDial(t *testing.T) {
	for _, stage := range []string{"resolve", "dial"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				proxy := flowProxy()
				api := flowRule("api.example")
				api.ExpiresAtUnix = time.Now().Add(time.Second).Unix()
				setFlowRules(t, proxy, "one", api)
				dial := proxy.proxy.Dial
				resolve := proxy.proxy.Resolve
				var dials atomic.Int32
				proxy.proxy.Resolve = func(ctx context.Context, name string) ([]netip.Addr, error) {
					if stage == "resolve" {
						time.Sleep(time.Second)
					}
					return resolve(ctx, name)
				}
				proxy.proxy.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
					dials.Add(1)
					if stage == "dial" {
						time.Sleep(time.Second)
					}
					return dial(ctx, network, address)
				}
				tunnelFlow(t, proxy, "one", api.Domain, 403)
				if stage == "resolve" && dials.Load() != 0 {
					t.Fatal("dialed after authorization expired")
				}
			})
		})
	}
}

func TestTunnelPolicyRefreshKeepsEquivalentFlowAndClosesRevokedFlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		upstreams := make(chan net.Conn, 1)
		dial := proxy.proxy.Dial
		proxy.proxy.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			upstreams <- conn
			return conn, err
		}
		api := flowRule("api.example")
		setFlowRules(t, proxy, "one", api)
		s := tunnelFlow(t, proxy, "one", api.Domain, 200)
		conn := <-upstreams
		setFlowRules(t, proxy, "one", api)
		s.echo(t, "equivalent")
		_ = conn.Close()
		s.closed(t)
		renewed := tunnelFlow(t, proxy, "one", api.Domain, 200)
		setFlowRules(t, proxy, "one")
		renewed.closed(t)
	})
}

func TestTunnelFlowDenySelectedIP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		proxy.proxy.Resolve = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr(flowIP)}, nil
		}
		dial := proxy.proxy.Dial
		proxy.proxy.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == "8.8.8.8:443" {
				return nil, net.ErrClosed
			}
			return dial(ctx, network, address)
		}
		api := flowRule("api.example")
		setFlowRules(t, proxy, "one", api)
		s := tunnelFlow(t, proxy, "one", api.Domain, 200)
		setFlowRules(t, proxy, "one", api, &tunnelv1.EgressRule{Cidr: "8.8.8.8/32", Action: ActionDeny})
		synctest.Wait()
		s.echo(t, "still authorized on the second address")
		setFlowRules(t, proxy, "one", api, &tunnelv1.EgressRule{Cidr: flowIP + "/32", Action: ActionDeny})
		s.closed(t)
		tunnelFlow(t, proxy, "one", api.Domain, 403)
	})
}

func TestTunnelFlowDirectIPAndPolicyAlias(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy()
		api := flowRule("api.example")
		ip := &tunnelv1.EgressRule{Cidr: flowIP + "/32", Action: ActionAllow}
		setFlowRules(t, proxy, "one", api, ip)
		direct := tunnelFlow(t, proxy, "one", flowIP, 200)
		domain := tunnelFlow(t, proxy, "one", api.Domain, 200)
		msg := flowMessage("one", api, ip)
		msg.Instances[0].Policy = "renamed"
		msg.Policies["renamed"] = msg.Policies["policy"]
		delete(msg.Policies, "policy")
		if err := proxy.SetPolicy("one", msg); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		direct.echo(t, "renamed")
		domain.echo(t, "renamed")
		setFlowRules(t, proxy, "one", api)
		direct.closed(t)
		domain.echo(t, "domain stays open")
		tunnelFlow(t, proxy, "one", flowIP, 403)
	})
}
