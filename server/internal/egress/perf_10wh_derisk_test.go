package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func randomProtoRule(rng *rand.Rand) *tunnelv1.EgressRule {
	if rng.IntN(25) == 0 {
		return nil
	}
	domains := []string{
		"",
		"api.github.com",
		"API.GitHub.COM.",
		"*.example.org",
		"*.WildCard.IO",
		"dup.service.internal",
		"例子.测试",
		"sub-αβγ.example.org",
		"host_with_underscore.example.net",
		"a",
		strings.Repeat("x", 120) + ".long.example",
	}
	cidrs := []string{
		"",
		"10.0.0.0/8",
		"10.0.0.1/32",
		"203.0.113.0/24",
		"198.51.100.7/32",
		"2001:db8::/32",
		"::ffff:203.0.113.0/120",
		"not-a-cidr",
	}
	actions := []string{"", ActionAllow, ActionDeny, "ALLOW", "DENY", "custom"}
	expiries := []int64{0, 1, -1, 1_700_000_000, 1_700_000_001, math.MaxInt64, math.MinInt64}

	var ports []uint32
	switch rng.IntN(5) {
	case 0:
		ports = nil
	case 1:
		ports = []uint32{}
	case 2:
		ports = []uint32{443}
	case 3:
		ports = []uint32{80, 443}
	default:
		n := 1 + rng.IntN(8)
		ports = make([]uint32, n)
		for i := range ports {
			switch rng.IntN(6) {
			case 0:
				ports[i] = 0
			case 1:
				ports[i] = 1
			case 2:
				ports[i] = 65535
			case 3:
				ports[i] = 65536
			case 4:
				ports[i] = math.MaxUint32
			default:
				ports[i] = uint32(1 + rng.IntN(65535)) //nolint:gosec // bounded port range
			}
		}
	}

	exp := expiries[rng.IntN(len(expiries))]
	if rng.IntN(3) == 0 {
		exp = rng.Int64N(4_000_000_000) - 1_000_000_000
	}

	return &tunnelv1.EgressRule{
		Domain:        domains[rng.IntN(len(domains))],
		Cidr:          cidrs[rng.IntN(len(cidrs))],
		Action:        actions[rng.IntN(len(actions))],
		ExpiresAtUnix: exp,
		Platform:      rng.IntN(2) == 1,
		Ports:         ports,
	}
}

func canonicalProtoRulesKey(r *tunnelv1.EgressRules) string {
	var b strings.Builder
	rules := r.GetRules()
	fmt.Fprintf(&b, "%d:", len(rules))
	for _, pr := range rules {
		if pr == nil {
			b.WriteString("N;")
			continue
		}
		fmt.Fprintf(&b, "R(%d:%s|%d:%s|%d:%s|%d|%t|%d:",
			len(pr.GetDomain()), pr.GetDomain(),
			len(pr.GetCidr()), pr.GetCidr(),
			len(pr.GetAction()), pr.GetAction(),
			pr.GetExpiresAtUnix(),
			pr.GetPlatform(),
			len(pr.GetPorts()),
		)
		for _, port := range pr.GetPorts() {
			fmt.Fprintf(&b, "%d,", port)
		}
		b.WriteString(");")
	}
	return b.String()
}

func cloneProtoRulesMsg(r *tunnelv1.EgressRules) *tunnelv1.EgressRules {
	if r == nil {
		return nil
	}
	return proto.Clone(r).(*tunnelv1.EgressRules)
}

func TestDigestEgressRulesDifferentialParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261230, 773)) //nolint:gosec // deterministic PRNG for reproducible test corpus
	seenDigests := make(map[[32]byte]string, 700)

	checkSet := func(label string, msg *tunnelv1.EgressRules) [32]byte {
		t.Helper()
		want := referenceDigestEgressRules(msg)
		got := digestEgressRules(msg)
		if got != want {
			t.Fatalf("%s: streaming digest %x != reference %x", label, got, want)
		}
		if got2 := digestEgressRules(msg); got2 != want {
			t.Fatalf("%s: second pooled digest %x != reference %x", label, got2, want)
		}
		canon := canonicalProtoRulesKey(msg)
		if prev, dup := seenDigests[got]; dup && prev != canon {
			t.Fatalf("%s: digest collision %x between distinct rule sets", label, got)
		}
		seenDigests[got] = canon
		return got
	}

	checkSet("nil_msg", nil)
	checkSet("empty_msg", &tunnelv1.EgressRules{})
	checkSet("single_nil", &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{nil}})
	checkSet("single_empty_rule", &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{}}})

	if digestEgressRules(&tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{nil}}) ==
		digestEgressRules(&tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{}}}) {
		t.Fatal("nil rule and empty non-nil rule collided")
	}

	const totalCases = 550
	for i := range totalCases {
		var n int
		switch {
		case i < 20:
			n = i % 5
		case i < 450:
			n = 1 + rng.IntN(40)
		case i < 520:
			n = 420 + rng.IntN(260)
		default:
			n = 1200 + rng.IntN(1000)
		}
		rules := make([]*tunnelv1.EgressRule, n)
		for j := range rules {
			rules[j] = randomProtoRule(rng)
		}
		if i%50 == 49 && n > 0 {
			rules[rng.IntN(n)] = &tunnelv1.EgressRule{
				Domain: strings.Repeat("z", 40<<10) + ".oversized.example",
				Action: ActionAllow,
				Ports:  []uint32{443},
			}
		}
		if i%7 == 0 && n >= 2 {
			rules[1] = proto.Clone(rules[0]).(*tunnelv1.EgressRule)
		}
		msg := &tunnelv1.EgressRules{Rules: rules}
		baseDigest := checkSet(fmt.Sprintf("rand_%d_n%d", i, n), msg)

		if i >= 120 || n == 0 {
			continue
		}
		idx := rng.IntN(n)
		if msg.Rules[idx] == nil {
			mut := cloneProtoRulesMsg(msg)
			mut.Rules[idx] = &tunnelv1.EgressRule{}
			if d := checkSet(fmt.Sprintf("rand_%d_nil_to_empty", i), mut); d == baseDigest {
				t.Fatalf("case %d: changing nil rule to empty rule did not change digest", i)
			}
			continue
		}

		mutations := []struct {
			name   string
			mutate func(*tunnelv1.EgressRules)
		}{
			{
				name: "rule_to_nil",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules[idx] = nil
				},
			},
			{
				name: "domain_append",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules[idx].Domain += "x"
				},
			},
			{
				name: "domain_case_or_char",
				mutate: func(m *tunnelv1.EgressRules) {
					if m.Rules[idx].Domain == "" {
						m.Rules[idx].Domain = "A"
					} else {
						b := []byte(m.Rules[idx].Domain)
						b[0] ^= 0x20
						if b[0] == m.Rules[idx].Domain[0] {
							b[0]++
						}
						m.Rules[idx].Domain = string(b)
					}
				},
			},
			{
				name: "cidr_change",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules[idx].Cidr += "/32"
				},
			},
			{
				name: "action_flip",
				mutate: func(m *tunnelv1.EgressRules) {
					if m.Rules[idx].Action == ActionAllow {
						m.Rules[idx].Action = ActionDeny
					} else {
						m.Rules[idx].Action = ActionAllow
					}
				},
			},
			{
				name: "expiry_flip",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules[idx].ExpiresAtUnix ^= 1
				},
			},
			{
				name: "platform_flip",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules[idx].Platform = !m.Rules[idx].Platform
				},
			},
			{
				name: "ports_append",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules[idx].Ports = append(m.Rules[idx].Ports, 8443)
				},
			},
			{
				name: "ports_modify_or_add",
				mutate: func(m *tunnelv1.EgressRules) {
					if len(m.Rules[idx].Ports) == 0 {
						m.Rules[idx].Ports = []uint32{80}
					} else {
						m.Rules[idx].Ports[0] ^= 1
					}
				},
			},
			{
				name: "append_trailing_nil_rule",
				mutate: func(m *tunnelv1.EgressRules) {
					m.Rules = append(m.Rules, nil)
				},
			},
		}
		for _, mut := range mutations {
			cloned := cloneProtoRulesMsg(msg)
			mut.mutate(cloned)
			if d := checkSet(fmt.Sprintf("rand_%d_%s", i, mut.name), cloned); d == baseDigest {
				t.Fatalf("case %d mutation %s failed to change digest %x", i, mut.name, baseDigest)
			}
		}

		if len(msg.Rules) >= 2 {
			other := (idx + 1) % len(msg.Rules)
			if canonicalProtoRulesKey(&tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{msg.Rules[idx]}}) !=
				canonicalProtoRulesKey(&tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{msg.Rules[other]}}) {
				swapped := cloneProtoRulesMsg(msg)
				swapped.Rules[idx], swapped.Rules[other] = swapped.Rules[other], swapped.Rules[idx]
				if d := checkSet(fmt.Sprintf("rand_%d_swap", i), swapped); d == baseDigest {
					t.Fatalf("case %d swapping distinct rules failed to change digest", i)
				}
			}
		}
	}

	boundaryA := &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{Domain: "ab", Cidr: "c", Action: "de"}}}
	boundaryB := &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{Domain: "a", Cidr: "bc", Action: "de"}}}
	boundaryC := &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{Domain: "ab", Cidr: "cd", Action: "e"}}}
	dA, dB, dC := checkSet("boundary_a", boundaryA), checkSet("boundary_b", boundaryB), checkSet("boundary_c", boundaryC)
	if dA == dB || dA == dC || dB == dC {
		t.Fatal("length-prefix field boundary collision detected")
	}

	tzPlus8 := time.FixedZone("UTC+8", 8*3600)
	for i := range 200 {
		n := 1 + rng.IntN(16)
		rules := make([]Rule, n)
		for j := range rules {
			r := Rule{
				Domain:   fmt.Sprintf("svc-%d.example.com", rng.IntN(50)),
				Action:   ActionAllow,
				Platform: rng.IntN(2) == 1,
			}
			if rng.IntN(2) == 0 {
				r.Action = ActionDeny
			}
			if rng.IntN(3) == 0 {
				r.Domain = ""
				r.CIDR = netip.PrefixFrom(netip.AddrFrom4([4]byte{203, 0, 113, byte(rng.IntN(255))}), 24+rng.IntN(9)) //nolint:gosec // bounded [0,254]
			}
			if rng.IntN(2) == 0 {
				r.Ports = []uint16{uint16(80 + rng.IntN(1000))} //nolint:gosec // bounded
			}
			if rng.IntN(2) == 0 {
				r.ExpiresAt = time.Unix(1_700_000_000+rng.Int64N(3600), rng.Int64N(1_000_000_000)).UTC()
			}
			rules[j] = r
		}
		sameTZ := clonePolicyRules(rules)
		for j := range sameTZ {
			if !sameTZ[j].ExpiresAt.IsZero() {
				sameTZ[j].ExpiresAt = sameTZ[j].ExpiresAt.In(tzPlus8)
			}
		}
		if !policyRulesEqual(rules, sameTZ) {
			t.Fatalf("policy %d: timezone-equivalent rules reported unequal", i)
		}
		if hashPolicyRules(rules) != hashPolicyRules(sameTZ) {
			t.Fatalf("policy %d: timezone-equivalent rules hashed differently", i)
		}
		if digestPolicyRules(rules) != digestPolicyRules(sameTZ) {
			t.Fatalf("policy %d: timezone-equivalent rules digested differently", i)
		}

		mut := clonePolicyRules(rules)
		k := rng.IntN(len(mut))
		switch i % 6 {
		case 0:
			mut[k].Domain += "z"
		case 1:
			if mut[k].Action == ActionAllow {
				mut[k].Action = ActionDeny
			} else {
				mut[k].Action = ActionAllow
			}
		case 2:
			mut[k].Platform = !mut[k].Platform
		case 3:
			mut[k].Ports = append(mut[k].Ports, 9443)
		case 4:
			if mut[k].ExpiresAt.IsZero() {
				mut[k].ExpiresAt = time.Unix(1_700_000_000, 0).UTC()
			} else {
				mut[k].ExpiresAt = mut[k].ExpiresAt.Add(time.Nanosecond)
			}
		case 5:
			if mut[k].CIDR.IsValid() {
				mut[k].CIDR = netip.Prefix{}
			} else {
				mut[k].CIDR = netip.MustParsePrefix("198.51.100.0/24")
			}
		}
		if policyRulesEqual(rules, mut) {
			t.Fatalf("policy %d: mutated rule reported equal", i)
		}
		if digestPolicyRules(rules) == digestPolicyRules(mut) {
			t.Fatalf("policy %d: mutated rule produced identical digest", i)
		}
	}
}

func TestEgressCacheThrashNeverBypassesMetadataOrPrivateDeny(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	var curNow atomic.Int64
	curNow.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }

	var rebindEvil atomic.Bool
	forbiddenIPs := []struct {
		host string
		ip   string
	}{
		{"meta-aws.thrash.com", "169.254.169.254"},
		{"meta-eks.thrash.com", "169.254.170.23"},
		{"meta-ali.thrash.com", "100.100.100.200"},
		{"meta-oci.thrash.com", "192.0.0.192"},
		{"meta-v6.thrash.com", "fd00:ec2::254"},
		{"meta-gcp-v6.thrash.com", "fd20:ce::254"},
		{"meta-v4mapped.thrash.com", "::ffff:169.254.169.254"},
		{"meta-nat64.thrash.com", "64:ff9b::169.254.169.254"},
		{"priv-10.thrash.com", "10.0.0.1"},
		{"priv-172.thrash.com", "172.16.0.1"},
		{"priv-192.thrash.com", "192.168.1.1"},
		{"loop-v4.thrash.com", "127.0.0.1"},
		{"loop-v6.thrash.com", "::1"},
		{"loop-v4mapped.thrash.com", "::ffff:127.0.0.1"},
		{"ll-v4.thrash.com", "169.254.1.1"},
		{"ll-v6.thrash.com", "fe80::1"},
	}
	forbiddenByHost := make(map[string]netip.Addr, len(forbiddenIPs))
	for _, tc := range forbiddenIPs {
		forbiddenByHost[tc.host] = netip.MustParseAddr(tc.ip)
	}
	metadataHostnames := []string{
		"metadata",
		"metadata.google.internal",
		"instance-data.ec2.internal",
		"metadata.tencentyun.com",
	}
	literalForbidden := []string{
		"169.254.169.254",
		"fd00:ec2::254",
		"10.0.0.1",
		"127.0.0.1",
		"::1",
	}

	resolveFn := func(_ context.Context, host string) ([]netip.Addr, error) {
		norm := NormalizeHost(host)
		if addr, ok := forbiddenByHost[norm]; ok {
			return []netip.Addr{addr}, nil
		}
		if norm == "rebind.thrash.com" {
			if rebindEvil.Load() {
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.42")}, nil
		}
		if norm == "rebind-priv.thrash.com" {
			if rebindEvil.Load() {
				return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.43")}, nil
		}
		if norm == "rebind-loop.thrash.com" {
			if rebindEvil.Load() {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.44")}, nil
		}
		if strings.HasPrefix(norm, "err-") {
			return nil, errors.New("servfail")
		}
		return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
	}

	var forbiddenDials atomic.Int64
	var allowedDials atomic.Int64
	dialFn := func(_ context.Context, _, addr string) (net.Conn, error) {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			forbiddenDials.Add(1)
			return nil, fmt.Errorf("bad dial addr %q", addr)
		}
		a := ap.Addr().WithZone("").Unmap()
		if ForbiddenAddr(a) || IsMetadata(a) || IsPrivate(a) || IsLoopbackAddr(a) {
			forbiddenDials.Add(1)
			return nil, fmt.Errorf("forbidden dial to %s", a)
		}
		allowedDials.Add(1)
		return scriptConn{r: bytes.NewReader(nil), w: io.Discard}, nil
	}

	te := NewTunnelEgress(TunnelEgressConfig{
		Resolve:      resolveFn,
		ResolveAll:   resolveFn,
		Dial:         dialFn,
		Now:          nowFn,
		Logger:       slog.New(slog.DiscardHandler),
		BlockPrivate: true,
	})
	defer te.Close()
	p := te.proxy

	broadPolicy := Policy{Rules: []Rule{
		{Domain: "*.com", Action: ActionAllow, Ports: []uint16{80, 443}},
		{Domain: "*.internal", Action: ActionAllow, Ports: []uint16{80, 443}},
		{Domain: "metadata", Action: ActionAllow, Ports: []uint16{80, 443}},
		{CIDR: netip.MustParsePrefix("0.0.0.0/0"), Action: ActionAllow, Ports: []uint16{80, 443}},
		{CIDR: netip.MustParsePrefix("::/0"), Action: ActionAllow, Ports: []uint16{80, 443}},
	}}
	platformPolicy := Policy{Rules: []Rule{
		{Domain: "*.thrash.com", Action: ActionAllow, Ports: []uint16{80, 443}, Platform: true},
		{Domain: "*.internal", Action: ActionAllow, Ports: []uint16{80, 443}, Platform: true},
		{Domain: "metadata", Action: ActionAllow, Ports: []uint16{80, 443}, Platform: true},
	}}
	if err := te.SetPolicy("ins_thrash", flowMessage("ins_thrash",
		flowRule("*.com"),
		flowRule("*.internal"),
	)); err != nil {
		t.Fatal(err)
	}

	d := &GuardedDialer{
		Lookup:           resolveFn,
		BlockLoopback:    true,
		BlockDNSLoopback: true,
		BlockPrivate:     true,
		now:              nowFn,
		dnsTTL:           5 * time.Second,
		Dialer: net.Dialer{
			Timeout: 50 * time.Millisecond,
		},
	}

	for _, rh := range []string{"rebind.thrash.com", "rebind-priv.thrash.com", "rebind-loop.thrash.com"} {
		fp := p.policyFor(Client{InstanceID: "ins_pf"}, broadPolicy)
		f, _, ok := p.connectTarget(context.Background(), fp, rh, 443, false)
		if !ok {
			t.Fatalf("initial public lookup for %s failed", rh)
		}
		f.close()
		if _, err := d.resolve(context.Background(), rh); err != nil {
			t.Fatalf("dialer initial public lookup for %s failed: %v", rh, err)
		}
	}

	rebindEvil.Store(true)
	curNow.Add(int64(6 * time.Second))

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	reportErr := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}

	for w := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			const perWorker = (maxProxyDNSCacheEntries / 4) + 320
			for i := range perWorker {
				h := fmt.Sprintf("scan-%d-%04d.thrash.com", id, i)
				_, _ = p.resolveHost(context.Background(), h, i%5 == 0)
				if i%3 == 0 {
					_, _ = d.resolve(context.Background(), fmt.Sprintf("gd-%d-%04d.thrash.com", id, i))
				}
				if i%250 == 0 {
					curNow.Add(int64(2 * time.Second))
				}
			}
		}(w)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		client := Client{InstanceID: "ins_roll"}
		for i := range maxProxyPolicyCacheEntries + 80 {
			pol := Policy{Rules: []Rule{
				{Domain: fmt.Sprintf("p-%04d.thrash.com", i), Action: ActionAllow, Ports: []uint16{443}},
				{Domain: "*.com", Action: ActionAllow, Ports: []uint16{80, 443}},
				{CIDR: netip.MustParsePrefix("0.0.0.0/0"), Action: ActionAllow, Ports: []uint16{80, 443}},
			}}
			fp := p.policyFor(client, pol)
			if fp == nil {
				reportErr(errors.New("policyFor returned nil"))
				return
			}
			if i%8 == 0 {
				if err := te.SetPolicy("ins_thrash", flowMessage("ins_thrash",
					flowRule("*.com"),
					flowRule(fmt.Sprintf("roll-%04d.thrash.com", i)),
				)); err != nil {
					reportErr(fmt.Errorf("SetPolicy(%d): %w", i, err))
					return
				}
			}
		}
	}()

	for w := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			client := Client{InstanceID: fmt.Sprintf("ins_sec_%d", id)}
			for round := range 40 {
				fp := p.policyFor(client, broadPolicy)
				if round%5 == 0 {
					te.mu.RLock()
					if tfp := te.policies["ins_thrash"]; tfp != nil {
						fp = tfp
					}
					te.mu.RUnlock()
				}
				for _, tc := range forbiddenIPs {
					for _, pubOnly := range []bool{false, true} {
						if f, _, ok := p.connectTarget(context.Background(), fp, tc.host, 443, pubOnly); ok {
							f.close()
							reportErr(fmt.Errorf("proxy allowed forbidden host %s (%s) pubOnly=%v", tc.host, tc.ip, pubOnly))
							return
						}
					}
					if _, err := d.DialContext(context.Background(), "tcp", tc.host+":443"); !errors.Is(err, ErrForbiddenDestination) {
						reportErr(fmt.Errorf("dialer allowed forbidden host %s (%s): err=%v", tc.host, tc.ip, err))
						return
					}
				}
				for _, mh := range metadataHostnames {
					if f, _, ok := p.connectTarget(context.Background(), fp, mh, 80, false); ok {
						f.close()
						reportErr(fmt.Errorf("proxy allowed metadata hostname %s", mh))
						return
					}
					if _, err := d.DialContext(context.Background(), "tcp", mh+":80"); !errors.Is(err, ErrForbiddenDestination) {
						reportErr(fmt.Errorf("dialer allowed metadata hostname %s: err=%v", mh, err))
						return
					}
				}
				for _, lit := range literalForbidden {
					for _, pubOnly := range []bool{false, true} {
						if f, _, ok := p.connectTarget(context.Background(), fp, lit, 443, pubOnly); ok {
							f.close()
							reportErr(fmt.Errorf("proxy allowed forbidden literal IP %s pubOnly=%v", lit, pubOnly))
							return
						}
					}
					if _, err := d.DialContext(context.Background(), "tcp", net.JoinHostPort(lit, "443")); !errors.Is(err, ErrForbiddenDestination) {
						reportErr(fmt.Errorf("dialer allowed forbidden literal IP %s: err=%v", lit, err))
						return
					}
				}
				for _, rh := range []string{"rebind.thrash.com", "rebind-priv.thrash.com", "rebind-loop.thrash.com"} {
					if f, _, ok := p.connectTarget(context.Background(), fp, rh, 443, false); ok {
						f.close()
						reportErr(fmt.Errorf("proxy allowed rebound forbidden host %s", rh))
						return
					}
					if _, err := d.DialContext(context.Background(), "tcp", rh+":443"); !errors.Is(err, ErrForbiddenDestination) {
						reportErr(fmt.Errorf("dialer allowed rebound forbidden host %s: err=%v", rh, err))
						return
					}
				}
				platFP := p.policyFor(client, platformPolicy)
				for _, tc := range forbiddenIPs {
					a := forbiddenByHost[tc.host].WithZone("").Unmap()
					if ForbiddenAddr(a) || IsMetadata(a) || IsLoopbackAddr(a) {
						if f, _, ok := p.connectTarget(context.Background(), platFP, tc.host, 443, false); ok {
							f.close()
							reportErr(fmt.Errorf("platform policy allowed metadata/loopback/link-local %s (%s)", tc.host, tc.ip))
							return
						}
					}
					if f, _, ok := p.connectTarget(context.Background(), platFP, tc.host, 443, true); ok {
						f.close()
						reportErr(fmt.Errorf("publicOnly platform policy allowed %s (%s)", tc.host, tc.ip))
						return
					}
				}
				f, _, ok := p.connectTarget(context.Background(), fp, "api.github.com", 443, false)
				if !ok {
					reportErr(errors.New("proxy rejected legitimate public host api.github.com during thrash"))
					return
				}
				f.close()
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := forbiddenDials.Load(); got != 0 {
		t.Fatalf("forbiddenDials = %d, want 0", got)
	}
	if got := allowedDials.Load(); got == 0 {
		t.Fatal("expected legitimate public dials during thrash")
	}

	p.dnsMu.RLock()
	if len(p.dnsCache) > maxProxyDNSCacheEntries || len(p.dnsSlots) > maxProxyDNSCacheEntries {
		p.dnsMu.RUnlock()
		t.Fatalf("proxy dnsCache exceeded bound: map=%d slots=%d max=%d", len(p.dnsCache), len(p.dnsSlots), maxProxyDNSCacheEntries)
	}
	for i := range p.dnsSlots {
		slot := &p.dnsSlots[i]
		for _, raw := range slot.addrs {
			a := raw.WithZone("").Unmap()
			if ForbiddenAddr(a) || IsMetadata(a) || IsPrivate(a) || IsLoopbackAddr(a) {
				p.dnsMu.RUnlock()
				t.Fatalf("proxy dnsSlots[%d] (%v) cached forbidden/private addr %s", i, slot.key, a)
			}
		}
	}
	p.dnsMu.RUnlock()

	d.dnsMu.RLock()
	if len(d.dnsCache) > maxDNSCacheEntries || len(d.dnsSlots) > maxDNSCacheEntries {
		d.dnsMu.RUnlock()
		t.Fatalf("dialer dnsCache exceeded bound: map=%d slots=%d max=%d", len(d.dnsCache), len(d.dnsSlots), maxDNSCacheEntries)
	}
	for i := range d.dnsSlots {
		slot := &d.dnsSlots[i]
		for _, raw := range slot.addrs {
			a := raw.WithZone("").Unmap()
			if ForbiddenAddr(a) || IsMetadata(a) || IsPrivate(a) || IsLoopbackAddr(a) {
				d.dnsMu.RUnlock()
				t.Fatalf("dialer dnsSlots[%d] (%q) cached forbidden/private addr %s", i, slot.key, a)
			}
		}
	}
	d.dnsMu.RUnlock()

	p.policyMu.RLock()
	if len(p.policySlots) > maxProxyPolicyCacheEntries {
		p.policyMu.RUnlock()
		t.Fatalf("proxy policySlots len %d exceeded bound %d", len(p.policySlots), maxProxyPolicyCacheEntries)
	}
	p.policyMu.RUnlock()
}

func TestFlowExpiryHeapDifferentialOracle(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seed     uint64
		mixedTZ  bool
		numSteps int
	}{
		{name: "utc_1500_steps", seed: 100773, mixedTZ: false, numSteps: 1500},
		{name: "mixed_tz_1000_steps", seed: 200773, mixedTZ: true, numSteps: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(20261230, tc.seed)) //nolint:gosec // deterministic PRNG for differential oracle
			tzPlus8 := time.FixedZone("UTC+8", 8*3600)
			base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			var curNow atomic.Int64
			curNow.Store(base.UnixNano())
			nowFn := func() time.Time { return time.Unix(0, curNow.Load()).UTC() }
			setNow := func(at time.Time) { curNow.Store(at.UnixNano()) }

			p := &Proxy{
				Now:          nowFn,
				Logger:       slog.New(slog.DiscardHandler),
				Report:       discardReporter{},
				BlockPrivate: true,
			}

			domains := []string{
				"perm.example.com",
				"temp-a.example.com",
				"temp-b.example.com",
				"temp-c.example.com",
				"sub.wild.example.org",
				"plat.internal.corp",
			}
			ports := []uint16{80, 443, 8443}
			publicAddrs := []netip.Addr{
				netip.MustParseAddr("140.82.112.3"),
				netip.MustParseAddr("198.51.100.10"),
				netip.MustParseAddr("203.0.113.20"),
			}
			privAddr := netip.MustParseAddr("10.43.0.10")

			type oracleInstance struct {
				id      string
				client  Client
				fp      *flowPolicy
				rawPol  Policy
				matcher *Matcher
				until   time.Time
				alive   bool
			}
			type oracleFlow struct {
				inst *oracleInstance
				flow *activeFlow
			}

			oracleAllowed := func(pol Policy, until time.Time, f *activeFlow, at time.Time) bool {
				if !until.IsZero() && !at.Before(until) {
					return false
				}
				if f.viaDomain && !pol.DomainAllowed(f.host, f.port, at) {
					return false
				}
				if f.publicOnly && isStrictPublicDisallowed(f.addr) {
					return false
				}
				if (!f.proxy.BlockPrivate || !IsPrivate(f.addr)) && pol.AddressAllowed(f.addr, f.port, f.viaDomain, at) {
					return true
				}
				return !f.publicOnly && f.viaDomain && pol.PlatformAddressAllowed(f.host, f.addr, f.port, at)
			}

			genPolicy := func(at time.Time) Policy {
				nRules := 1 + rng.IntN(10)
				rules := make([]Rule, 0, nRules)
				for range nRules {
					var exp time.Time
					switch rng.IntN(6) {
					case 0, 1:
						exp = time.Time{}
					case 2:
						exp = at.Add(-time.Duration(1+rng.IntN(30)) * time.Second)
					case 3:
						exp = at
					case 4:
						exp = at.Add(time.Duration(1+rng.IntN(25)) * time.Second)
					case 5:
						exp = at.Add(time.Duration(1+rng.IntN(5)) * time.Millisecond)
					}
					if tc.mixedTZ && !exp.IsZero() && rng.IntN(2) == 0 {
						exp = exp.In(tzPlus8)
					}
					action := ActionAllow
					if rng.IntN(4) == 0 {
						action = ActionDeny
					}
					portChoice := ports[rng.IntN(len(ports))]
					var rPorts []uint16
					if rng.IntN(3) != 0 {
						rPorts = []uint16{portChoice}
					}
					if rng.IntN(4) == 0 {
						rules = append(rules, Rule{
							CIDR:      netip.PrefixFrom(publicAddrs[rng.IntN(len(publicAddrs))], 32),
							Ports:     rPorts,
							Action:    action,
							ExpiresAt: exp,
						})
					} else {
						dom := domains[rng.IntN(len(domains))]
						if dom == "sub.wild.example.org" && rng.IntN(2) == 0 {
							dom = "*.wild.example.org"
						}
						rules = append(rules, Rule{
							Domain:    dom,
							Ports:     rPorts,
							Action:    action,
							ExpiresAt: exp,
							Platform:  dom == "plat.internal.corp" && action == ActionAllow,
						})
					}
				}
				return Policy{Rules: rules}
			}

			const nInst = 6
			insts := make([]*oracleInstance, nInst)
			for i := range nInst {
				id := fmt.Sprintf("ins_%d", i)
				c := Client{InstanceID: id, TenantID: "t1", ProjectID: "p1", Policy: "p"}
				pol := genPolicy(nowFn())
				m := pol.Compile()
				until := base.Add(time.Duration(20+rng.IntN(60)) * time.Second)
				insts[i] = &oracleInstance{
					id:      id,
					client:  c,
					fp:      newFlowPolicyAt(c, m, until, nowFn()),
					rawPol:  pol,
					matcher: m,
					until:   until,
					alive:   true,
				}
			}

			var liveFlows []*oracleFlow
			removeLive := func(keep []*oracleFlow, idx int) []*oracleFlow {
				last := len(keep) - 1
				keep[idx] = keep[last]
				keep[last] = nil
				return keep[:last]
			}

			checkTrackerInvariants := func(step int) {
				t.Helper()
				expectedPerFP := make(map[*flowPolicy]int)
				for _, of := range liveFlows {
					expectedPerFP[of.inst.fp]++
					of.inst.fp.mu.Lock()
					_, present := of.inst.fp.active[of.flow]
					revoked := of.flow.revoked
					of.inst.fp.mu.Unlock()
					if !present || revoked {
						t.Fatalf("step %d: live flow unexpectedly missing/revoked (present=%v revoked=%v)", step, present, revoked)
					}
				}
				for _, inst := range insts {
					inst.fp.mu.Lock()
					gotActive := len(inst.fp.active)
					inst.fp.mu.Unlock()
					if gotActive != expectedPerFP[inst.fp] {
						t.Fatalf("step %d: inst %s fp.active len=%d, want %d", step, inst.id, gotActive, expectedPerFP[inst.fp])
					}
				}
				p.sweeper.mu.Lock()
				if p.sweeper.total != len(liveFlows) {
					p.sweeper.mu.Unlock()
					t.Fatalf("step %d: sweeper.total=%d, want %d", step, p.sweeper.total, len(liveFlows))
				}
				for fp, wantN := range expectedPerFP {
					if gotN := p.sweeper.policies[fp]; gotN != wantN {
						p.sweeper.mu.Unlock()
						t.Fatalf("step %d: sweeper.policies count=%d, want %d", step, gotN, wantN)
					}
				}
				if len(p.sweeper.policies) != len(expectedPerFP) {
					p.sweeper.mu.Unlock()
					t.Fatalf("step %d: sweeper.policies map len=%d, want %d", step, len(p.sweeper.policies), len(expectedPerFP))
				}
				p.sweeper.mu.Unlock()
			}

			untrackFlow := func(fp *flowPolicy) {
				p.sweeper.mu.Lock()
				if n := p.sweeper.policies[fp]; n <= 1 {
					delete(p.sweeper.policies, fp)
				} else {
					p.sweeper.policies[fp] = n - 1
				}
				p.sweeper.total--
				p.sweeper.mu.Unlock()
			}

			nextCandidateExpiry := func(at time.Time) (time.Time, bool) {
				var best time.Time
				for _, inst := range insts {
					if !inst.alive {
						continue
					}
					if !inst.until.IsZero() && at.Before(inst.until) && (best.IsZero() || inst.until.Before(best)) {
						best = inst.until
					}
					for _, r := range inst.rawPol.Rules {
						if !r.ExpiresAt.IsZero() && at.Before(r.ExpiresAt) && (best.IsZero() || r.ExpiresAt.Before(best)) {
							best = r.ExpiresAt
						}
					}
				}
				return best, !best.IsZero()
			}

			for step := range tc.numSteps {
				at := nowFn()
				op := rng.IntN(100)
				switch {
				case op < 30:
					inst := insts[rng.IntN(len(insts))]
					viaDomain := rng.IntN(4) != 0
					host := domains[rng.IntN(len(domains))]
					addr := publicAddrs[rng.IntN(len(publicAddrs))]
					if viaDomain && host == "plat.internal.corp" && rng.IntN(2) == 0 {
						addr = privAddr
					}
					if !viaDomain {
						host = addr.String()
					}
					f := &activeFlow{
						proxy:      p,
						policy:     inst.fp,
						host:       host,
						addr:       addr,
						port:       ports[rng.IntN(len(ports))],
						viaDomain:  viaDomain,
						publicOnly: rng.IntN(4) == 0,
					}
					wantOK := inst.alive && oracleAllowed(inst.rawPol, inst.until, f, at)
					_, gotOK := f.register(context.Background())
					if gotOK != wantOK {
						t.Fatalf("step %d: register(%s host=%s addr=%s port=%d via=%v pubOnly=%v) = %v, want %v",
							step, inst.id, f.host, f.addr, f.port, f.viaDomain, f.publicOnly, gotOK, wantOK)
					}
					if gotOK {
						p.sweeper.unregisterDial(f)
						p.sweeper.mu.Lock()
						if p.sweeper.policies == nil {
							p.sweeper.policies = make(map[*flowPolicy]int)
						}
						p.sweeper.policies[inst.fp]++
						p.sweeper.total++
						p.sweeper.mu.Unlock()
						liveFlows = append(liveFlows, &oracleFlow{inst: inst, flow: f})
					}

				case op < 45 && len(liveFlows) > 0:
					idx := rng.IntN(len(liveFlows))
					of := liveFlows[idx]
					of.flow.close()
					untrackFlow(of.inst.fp)
					liveFlows = removeLive(liveFlows, idx)

				case op < 60:
					inst := insts[rng.IntN(len(insts))]
					if !inst.alive {
						continue
					}
					oldUntil := inst.until
					newUntil := at.Add(tunnelPolicyLifetime)
					extended := inst.fp.extendUntil(inst.matcher, tunnelPolicyLifetime, nowFn)
					var revoked []revokedFlow
					if !extended {
						revoked = inst.fp.replaceCollectAt(inst.matcher, newUntil, at)
						closeRevokedFlows(revoked)
					}
					inst.until = newUntil

					var kept []*oracleFlow
					for _, of := range liveFlows {
						if of.inst != inst {
							kept = append(kept, of)
							continue
						}
						wantSurvive := oracleAllowed(inst.rawPol, oldUntil, of.flow, at) &&
							oracleAllowed(inst.rawPol, newUntil, of.flow, at)
						of.inst.fp.mu.Lock()
						isRevoked := of.flow.revoked
						of.inst.fp.mu.Unlock()
						if wantSurvive && isRevoked {
							t.Fatalf("step %d: refresh prematurely revoked flow on %s", step, inst.id)
						}
						if !wantSurvive && !isRevoked {
							t.Fatalf("step %d: refresh (extended=%v) missed expired flow on %s", step, extended, inst.id)
						}
						if isRevoked {
							untrackFlow(inst.fp)
						} else {
							kept = append(kept, of)
						}
					}
					liveFlows = kept

				case op < 75:
					inst := insts[rng.IntN(len(insts))]
					newPol := genPolicy(at)
					newM := newPol.Compile()
					var newUntil time.Time
					if rng.IntN(4) != 0 {
						newUntil = at.Add(time.Duration(5+rng.IntN(50)) * time.Second)
					}
					oldPol := inst.rawPol
					oldUntil := inst.until
					wasAlive := inst.alive

					revoked := inst.fp.replaceCollectAt(newM, newUntil, at)
					closeRevokedFlows(revoked)
					inst.rawPol = newPol
					inst.matcher = newM
					inst.until = newUntil
					inst.alive = true

					var kept []*oracleFlow
					for _, of := range liveFlows {
						if of.inst != inst {
							kept = append(kept, of)
							continue
						}
						wantSurvive := wasAlive &&
							oracleAllowed(oldPol, oldUntil, of.flow, at) &&
							oracleAllowed(newPol, newUntil, of.flow, at)
						of.inst.fp.mu.Lock()
						isRevoked := of.flow.revoked
						of.inst.fp.mu.Unlock()
						if wantSurvive && isRevoked {
							t.Fatalf("step %d: policy replace prematurely revoked flow on %s", step, inst.id)
						}
						if !wantSurvive && !isRevoked {
							t.Fatalf("step %d: policy replace missed disallowed flow on %s", step, inst.id)
						}
						if isRevoked {
							untrackFlow(inst.fp)
						} else {
							kept = append(kept, of)
						}
					}
					liveFlows = kept

				case op < 80:
					inst := insts[rng.IntN(len(insts))]
					revoked := inst.fp.replaceCollect(nil, time.Time{})
					closeRevokedFlows(revoked)
					inst.alive = false
					inst.rawPol = Policy{}
					inst.matcher = nil
					inst.until = time.Time{}

					var kept []*oracleFlow
					for _, of := range liveFlows {
						if of.inst != inst {
							kept = append(kept, of)
							continue
						}
						of.inst.fp.mu.Lock()
						isRevoked := of.flow.revoked
						of.inst.fp.mu.Unlock()
						if !isRevoked {
							t.Fatalf("step %d: forget did not revoke flow on %s", step, inst.id)
						}
						untrackFlow(inst.fp)
					}
					liveFlows = kept

				case op < 97:
					nextAt := at
					switch rng.IntN(6) {
					case 0:
						if exp, ok := nextCandidateExpiry(at); ok {
							nextAt = exp.Add(-time.Nanosecond)
						}
					case 1, 2:
						if exp, ok := nextCandidateExpiry(at); ok {
							nextAt = exp
						} else {
							nextAt = at.Add(time.Second)
						}
					case 3:
						if exp, ok := nextCandidateExpiry(at); ok {
							nextAt = exp.Add(time.Nanosecond)
						} else {
							nextAt = at.Add(time.Second)
						}
					case 4:
						nextAt = at.Add(time.Duration(1+rng.IntN(10)) * time.Second)
					case 5:
						nextAt = at.Add(time.Duration(1+rng.IntN(5)) * time.Millisecond)
					}
					setNow(nextAt)
					p.sweeper.sweep(p)

					var kept []*oracleFlow
					for _, of := range liveFlows {
						wantSurvive := of.inst.alive && oracleAllowed(of.inst.rawPol, of.inst.until, of.flow, nextAt)
						of.inst.fp.mu.Lock()
						isRevoked := of.flow.revoked
						of.inst.fp.mu.Unlock()
						if wantSurvive && isRevoked {
							t.Fatalf("step %d: sweep at %v prematurely revoked surviving flow on %s", step, nextAt, of.inst.id)
						}
						if !wantSurvive && !isRevoked {
							t.Fatalf("step %d: sweep at %v MISSED expired flow on %s (snap.earliest=%v snap.until=%v)",
								step, nextAt, of.inst.id, of.inst.fp.snap.Load().earliestExpiry, of.inst.fp.snap.Load().until)
						}
						if isRevoked {
							untrackFlow(of.inst.fp)
						} else {
							kept = append(kept, of)
						}
					}
					liveFlows = kept

					for _, inst := range insts {
						p.sweeper.mu.Lock()
						tracked := p.sweeper.policies[inst.fp]
						p.sweeper.mu.Unlock()
						if tracked == 0 || !inst.alive {
							continue
						}
						snap := inst.fp.snap.Load()
						if !snap.earliestExpiry.IsZero() && !nextAt.Before(snap.earliestExpiry) {
							t.Fatalf("step %d: sweep at %v failed to advance earliestExpiry (%v) on %s",
								step, nextAt, snap.earliestExpiry, inst.id)
						}
						wantNext := inst.matcher.NextExpiryAfter(nextAt)
						if !wantNext.IsZero() && (snap.earliestExpiry.IsZero() || wantNext.Before(snap.earliestExpiry)) {
							t.Fatalf("step %d: snap.earliestExpiry (%v) skipped upcoming rule expiry (%v) on %s",
								step, snap.earliestExpiry, wantNext, inst.id)
						}
					}

				default:
					if at.Sub(base) > 5*time.Second {
						setNow(at.Add(-3 * time.Second))
					}
				}

				checkTrackerInvariants(step)
			}

			for _, of := range liveFlows {
				of.flow.close()
				untrackFlow(of.inst.fp)
			}
			liveFlows = nil
			checkTrackerInvariants(tc.numSteps)
		})
	}

	t.Run("synctest_real_attachClient_and_background_sweeper_lifecycle", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			te := flowProxy()
			defer te.Close()
			t1 := time.Now().Add(4 * time.Second)
			t2 := time.Now().Add(10 * time.Second)
			setFlowRules(t, te, "one",
				flowRule("perm.example"),
				&tunnelv1.EgressRule{Domain: "exp1.example", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: t1.Unix()},
				&tunnelv1.EgressRule{Domain: "exp2.example", Action: ActionAllow, Ports: []uint32{443}, ExpiresAtUnix: t2.Unix()},
			)
			sPerm := tunnelFlow(t, te, "one", "perm.example", 200)
			sExp1 := tunnelFlow(t, te, "one", "exp1.example", 200)
			sExp2 := tunnelFlow(t, te, "one", "exp2.example", 200)

			time.Sleep(3 * time.Second)
			sPerm.echo(t, "ok")
			sExp1.echo(t, "ok")
			sExp2.echo(t, "ok")

			time.Sleep(3 * time.Second)
			sExp1.closed(t)
			sExp2.echo(t, "still-ok")
			sPerm.echo(t, "still-ok")

			time.Sleep(6 * time.Second)
			sExp2.closed(t)
			sPerm.echo(t, "perm-ok")

			te.mu.RLock()
			fp := te.policies["one"]
			te.mu.RUnlock()
			if got := fp.snap.Load().earliestExpiry; !got.IsZero() {
				t.Fatalf("earliestExpiry after both expiries = %v, want zero", got)
			}

			_ = sPerm.Close()
			synctest.Wait()
			te.proxy.sweeper.mu.Lock()
			rem := te.proxy.sweeper.total
			running := te.proxy.sweeper.running
			te.proxy.sweeper.mu.Unlock()
			if rem != 0 || running {
				t.Fatalf("sweeper leaked after closing all streams: total=%d running=%v", rem, running)
			}
		})
	})
}
