package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestTableFlowReplacement(t *testing.T) {
	for _, change := range []string{"remove", "swap instance", "swap tenant", "swap project", "revoke IP", "ambiguous IP", "allow expiry"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				proxy := flowProxy().proxy
				proxy.Tables = &Tables{}
				client := Client{IP: loopback, InstanceID: "one", TenantID: "tenant", ProjectID: "project", Policy: "p"}
				pol := Policy{Rules: []Rule{{Domain: "api.example", Action: ActionAllow, ExpiresAt: time.Now().Add(55 * time.Second)}}}
				set := func(clients ...Client) {
					table, err := NewTable(PolicyFile{Instances: clients, Policies: map[string]Policy{"p": pol}})
					if err != nil {
						t.Fatal(err)
					}
					proxy.Tables.Set(table)
				}
				set(client)
				stream := startFlow(t, func(c net.Conn) {
					proxy.ConnectAs(t.Context(), c, client, pol)
				}, "api.example", false, true, 200)
				pol.Rules = append(pol.Rules, Rule{Domain: "other.example", Action: ActionDeny})
				set(client)
				stream.echo(t, "still active")
				switch change {
				case "remove":
					set()
					set(client)
				case "swap instance":
					client.InstanceID = "two"
					set(client)
				case "swap tenant":
					client.TenantID = "other"
					set(client)
				case "swap project":
					client.ProjectID = "other"
					set(client)
				case "revoke IP":
					pol.Rules = append(pol.Rules, Rule{CIDR: netip.MustParsePrefix(flowIP + "/32"), Action: ActionDeny})
					set(client)
				case "ambiguous IP":
					other := client
					other.IP = netip.MustParseAddr("::ffff:127.0.0.1")
					other.InstanceID = "other"
					set(client, other, client)
					if _, _, ok := proxy.Tables.Current().Lookup(loopback); ok {
						t.Fatal("ambiguous source address was assigned to an instance")
					}
				case "allow expiry":
					time.Sleep(time.Minute)
				}
				stream.closed(t)
			})
		})
	}
}

type sourceConn struct {
	net.Conn
	source netip.Addr
}

func (c sourceConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(c.source, 1234))
}

func TestTableFlowProxyEntrypoints(t *testing.T) {
	for _, mode := range []string{"CONNECT", "transparent", "ConnectAs", "TransparentAs"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				proxy := flowProxy().proxy
				proxy.Tables = &Tables{}
				one := Client{IP: netip.MustParseAddr("10.0.1.11"), InstanceID: "one", TenantID: "tenant", ProjectID: "project", Policy: "p"}
				two := one
				two.InstanceID, two.IP, two.Policy = "two", netip.MustParseAddr("10.0.1.12"), "q"
				allowed := Rule{Domain: "api.example", Action: ActionAllow}
				other := Rule{Domain: "other.example", Action: ActionAllow}
				set := func(clients []Client, rules ...Rule) {
					t.Helper()
					table, err := NewTable(PolicyFile{Instances: clients, Policies: map[string]Policy{
						"p": {Rules: rules}, "q": {Rules: []Rule{allowed}},
					}})
					if err != nil {
						t.Fatal(err)
					}
					proxy.Tables.Set(table)
				}
				open := func(c Client, host string) flowStream {
					t.Helper()
					return startFlow(t, func(conn net.Conn) {
						conn = sourceConn{Conn: conn, source: c.IP}
						_, pol, _ := proxy.Tables.Current().Lookup(c.IP)
						switch mode {
						case "CONNECT":
							proxy.handleConnect(t.Context(), conn)
						case "transparent":
							proxy.handleTransparent(t.Context(), conn, 443)
						case "ConnectAs":
							proxy.ConnectAs(t.Context(), conn, c, pol)
						case "TransparentAs":
							proxy.TransparentAs(t.Context(), conn, 443, c, pol)
						}
					}, host, mode == "transparent" || mode == "TransparentAs", false, 200)
				}
				set([]Client{one, two}, allowed, other)
				api, unaffected, peer := open(one, "api.example"), open(one, "other.example"), open(two, "api.example")
				for i := 0; i < 3; i++ {
					time.Sleep(30 * time.Second)
					allowed.ExpiresAt = time.Now().Add(55 * time.Second)
					set([]Client{two, one}, other, allowed)
					api.echo(t, "renewed")
					unaffected.echo(t, "unaffected")
					peer.echo(t, "peer")
				}
				set([]Client{one, two}, other)
				api.closed(t)
				unaffected.echo(t, "same IP, different domain")
				peer.echo(t, "peer")
				one.IP = netip.MustParseAddr("10.0.1.13")
				set([]Client{one, two}, other)
				unaffected.closed(t)
				moved := open(one, "other.example")
				moved.echo(t, "moved")
				set([]Client{two}, other)
				moved.closed(t)
				peer.echo(t, "still authorized")
				for range 54 {
					time.Sleep(time.Second)
					peer.echo(t, "live")
				}
				time.Sleep(5 * time.Second)
				peer.closed(t)
				startFlow(t, func(c net.Conn) {
					proxy.handleConnect(t.Context(), sourceConn{Conn: c, source: two.IP})
				}, "api.example", false, false, 403)
				allowed.ExpiresAt = time.Now().Add(55 * time.Second)
				set([]Client{two}, other)
				open(two, "api.example").echo(t, "restored")
			})
		})
	}
}

func TestTableFlowLiveTCP(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = echo.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := echo.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.Copy(conn, conn)
	}()
	env := startProxy(t, loopback, map[string]string{"github.com": flowIP}, echo.Addr().String())
	c, err := net.DialTimeout("tcp", env.connect, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(c, "CONNECT github.com:443 HTTP/1.1\r\nHost: github.com:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT status: %d", resp.StatusCode)
	}
	stream := flowStream{Conn: c}
	stream.echo(t, "before")
	client, pol, _ := env.p.Tables.Current().Lookup(loopback)
	apply := func(rule Rule) {
		t.Helper()
		pol.Rules = append(pol.Rules, rule)
		table, err := NewTable(PolicyFile{Instances: []Client{client}, Policies: map[string]Policy{client.Policy: pol}})
		if err != nil {
			t.Fatal(err)
		}
		env.p.Tables.Set(table)
	}
	apply(Rule{Domain: "unrelated.example", Action: ActionDeny})
	stream.echo(t, "after unrelated change")
	apply(Rule{CIDR: netip.MustParsePrefix(flowIP + "/32"), Action: ActionDeny})
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("client after revocation: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream TCP connection survived revocation")
	}
}

func TestTableFlowRevocationDuringLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy().proxy
		proxy.Tables = testTables(t, loopback)
		initial := proxy.Tables.Current()
		resolve := proxy.Resolve
		proxy.Resolve = func(ctx context.Context, name string) ([]netip.Addr, error) {
			proxy.Tables.Set(nil)
			proxy.Tables.Set(initial)
			return resolve(ctx, name)
		}
		var dials atomic.Int32
		proxy.Dial = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, net.ErrClosed
		}
		startFlow(t, func(c net.Conn) {
			proxy.handleConnect(t.Context(), sourceConn{Conn: c, source: loopback})
		}, "github.com", false, false, 403)
		if dials.Load() != 0 {
			t.Fatal("stale lookup dialed after remove and re-add")
		}
	})
}

func TestTableFlowNodePolicyReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	synctest.Test(t, func(t *testing.T) {
		proxy := flowProxy().proxy
		proxy.Tables = &Tables{}
		modTime := time.Now()
		write := func(expiry int64) {
			t.Helper()
			rule := flowRule("api.example")
			rule.ExpiresAtUnix = expiry
			file, err := BuildPolicyFile(flowMessage("one", rule), func(*tunnelv1.EgressInstance) (netip.Addr, bool, error) {
				return loopback, true, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			tmp := path + ".new"
			if err := os.WriteFile(tmp, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(tmp, modTime, modTime); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
		}
		open := func(status int) flowStream {
			t.Helper()
			return startFlow(t, func(c net.Conn) {
				proxy.handleConnect(t.Context(), sourceConn{Conn: c, source: loopback})
			}, "api.example", false, false, status)
		}

		write(0)
		go proxy.Tables.Watch(t.Context(), path, time.Second, slog.New(slog.DiscardHandler))
		synctest.Wait()
		stream := open(200)
		stream.echo(t, "legacy")
		first := time.Now().Add(55 * time.Second).Unix()
		write(first)
		time.Sleep(30 * time.Second)
		stream.echo(t, "managed")
		next := time.Now().Add(55 * time.Second).Unix()
		write(next)
		time.Sleep(30 * time.Second)
		stream.echo(t, "renewed")
		write(first)
		time.Sleep(2 * time.Second)
		stream.closed(t)
		open(403)
		write(next)
		time.Sleep(2 * time.Second)
		restored := open(200)
		restored.echo(t, "restored")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Second)
		restored.closed(t)
		open(403)
	})
}
