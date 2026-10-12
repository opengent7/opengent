package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/opengent7/opengent/server/internal/egress"
)

func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return uint16(l.Addr().(*net.TCPAddr).Port) //nolint:gosec // 端口在 uint16 范围内
}

func writePolicy(t *testing.T, path string, domains ...string) {
	t.Helper()
	pol := egress.Policy{}
	for _, d := range domains {
		pol.Rules = append(pol.Rules, egress.Rule{Domain: d, Action: egress.ActionAllow})
	}
	raw, _ := json.Marshal(egress.PolicyFile{
		Instances: []egress.Client{{IP: netip.MustParseAddr("127.0.0.1"), InstanceID: "ins_1", Policy: "p"}},
		Policies:  map[string]egress.Policy{"p": pol},
	})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// 经真实的 UDP / TCP 监听查询：白名单内应答代理地址；策略文件修改后在重载间隔内生效。
func TestRunEgressDNSAndReload(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.json")
	writePolicy(t, policy, "github.com")
	dnsPort := freePort(t)
	cfg := EgressConfig{
		PolicyFile: policy, ListenIP: netip.MustParseAddr("127.0.0.1"), ProxyIP: netip.MustParseAddr("172.30.0.2"),
		Ports: []uint16{freePort(t)}, DNSPort: dnsPort, ReloadInterval: 100 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunEgress(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("RunEgress: %v", err)
		}
	})

	lookup := func(network, host string) ([]netip.Addr, error) {
		return queryA(network, net.JoinHostPort("127.0.0.1", strconv.Itoa(int(dnsPort))), host)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		addrs, err := lookup("udp", "github.com")
		if err == nil && len(addrs) == 1 && addrs[0] == cfg.ProxyIP {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("allowed domain over udp: %v %v", addrs, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if addrs, err := lookup("tcp", "github.com"); err != nil || len(addrs) != 1 {
		t.Fatalf("allowed domain over tcp: %v %v", addrs, err)
	}
	if _, err := lookup("udp", "npmjs.org"); err == nil {
		t.Fatal("domain outside the allowlist must not resolve")
	}

	writePolicy(t, policy, "github.com", "npmjs.org")
	deadline = time.Now().Add(5 * time.Second)
	for {
		if _, err := lookup("udp", "npmjs.org"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("policy change must take effect after reload")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// queryA 直接发送 A 查询（不经过系统解析器）；NXDOMAIN 等返回错误。
func queryA(network, server, host string) ([]netip.Addr, error) {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(host + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	q, err := b.Finish()
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout(network, server, 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1500)
	var n int
	if network == "tcp" {
		if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...)); err != nil { //nolint:gosec // 查询很短
			return nil, err
		}
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return nil, err
		}
		n = int(binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, buf[:n]); err != nil {
			return nil, err
		}
	} else {
		if _, err := conn.Write(q); err != nil {
			return nil, err
		}
		if n, err = conn.Read(buf); err != nil {
			return nil, err
		}
	}
	var m dnsmessage.Message
	if err := m.Unpack(buf[:n]); err != nil {
		return nil, err
	}
	if m.RCode != dnsmessage.RCodeSuccess {
		return nil, fmt.Errorf("rcode %v", m.RCode)
	}
	var out []netip.Addr
	for _, a := range m.Answers {
		if r, ok := a.Body.(*dnsmessage.AResource); ok {
			out = append(out, netip.AddrFrom4(r.A))
		}
	}
	return out, nil
}
