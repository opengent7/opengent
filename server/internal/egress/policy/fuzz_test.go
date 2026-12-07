package policy

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func FuzzForbiddenHostSpellings(f *testing.F) {
	for _, a := range []string{"169.254.169.254", "169.254.0.23", "100.100.100.200", "0.0.0.0", "224.0.0.1", "127.0.0.1", "10.0.0.1", "8.8.8.8", "255.255.255.255"} {
		b := netip.MustParseAddr(a).As4()
		f.Add(b[0], b[1], b[2], b[3])
	}
	f.Fuzz(func(t *testing.T, a, b, c, d byte) {
		addr := netip.AddrFrom4([4]byte{a, b, c, d})
		n := uint32(a)<<24 | uint32(b)<<16 | uint32(c)<<8 | uint32(d)
		want := ForbiddenAddr(addr)
		for _, host := range []string{
			addr.String(),
			fmt.Sprintf("%d", n),
			fmt.Sprintf("0x%x", n),
			fmt.Sprintf("0X%X.", n),
			fmt.Sprintf("0%o", n),
			fmt.Sprintf("0x%x.0x%x.0x%x.0x%x", a, b, c, d),
			fmt.Sprintf("0%o.0%o.0%o.0%o", a, b, c, d),
			fmt.Sprintf("%d.0x%x.0%o.%d", a, b, c, d),
			fmt.Sprintf("%d.%d.%d", a, b, uint32(c)<<8|uint32(d)),
			fmt.Sprintf("%d.%d", a, uint32(b)<<16|uint32(c)<<8|uint32(d)),
			fmt.Sprintf(" %s. ", addr),
			fmt.Sprintf("[::ffff:%s]", addr),
			fmt.Sprintf("::FFFF:%x:%x", uint16(a)<<8|uint16(b), uint16(c)<<8|uint16(d)),
			fmt.Sprintf("::ffff:0:%s", addr),
			fmt.Sprintf("64:ff9b::%s", addr),
			fmt.Sprintf("64:ff9b:1::%s", addr),
			fmt.Sprintf("2002:%x:%x::1", uint16(a)<<8|uint16(b), uint16(c)<<8|uint16(d)),
			fmt.Sprintf("2001:0000:%x:%x::f7f7:f7f7", uint16(a)<<8|uint16(b), uint16(c)<<8|uint16(d)),
			fmt.Sprintf("2001:0000:0808:0808::%x:%x", uint16(^a)<<8|uint16(^b), uint16(^c)<<8|uint16(^d)),
			fmt.Sprintf("::5efe:%s", addr),
			fmt.Sprintf("::200:5efe:%s", addr),
		} {
			if got := ForbiddenHost(host); got != want {
				t.Fatalf("ForbiddenHost(%q) = %v, but ForbiddenAddr(%s) = %v", host, got, addr, want)
			}
		}
		if want {
			var localHosts []string
			if a|b|c|d != 0 {
				localHosts = append(localHosts,
					netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, a, b, 0, c, d, 0, 0, 0, 0, 0}).String(),
					netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, a, b, 0, c, d, 0, 0xde, 0xad, 0xbe, 0xef}).String(),
					netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, a, 0, b, c, d, 0, 0, 0, 0}).String(),
					netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, a, 0, b, c, d, 0xde, 0xad, 0xbe, 0xef}).String(),
				)
			}
			if a|b|c != 0 {
				localHosts = append(localHosts,
					netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, a, b, c, d, 0, 0, 0}).String(),
					netip.AddrFrom16([16]byte{0, 0x64, 0xff, 0x9b, 0, 1, 0, 0, 0, a, b, c, d, 0, 0xbe, 0xef}).String(),
				)
			}
			for _, host := range localHosts {
				if !ForbiddenHost(host) {
					t.Fatalf("ForbiddenHost(%q) = false for forbidden IPv4 %s in RFC 6052 local NAT64 layout", host, addr)
				}
			}
		}
	})
}

// 仅转换 ASCII a-z：strings.ToUpper 会把部分非 ASCII 字符折叠为 ASCII 字母。
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func FuzzForbiddenHost(f *testing.F) {
	for _, s := range []string{
		"", "169.254.169.254", "[fd00:ec2::254]", "metadata.google.internal", "Metadata.Google.Internal.", "instance-data",
		"x.metadata.tencentyun.com", "0xA9FEA9FE", "0251.0376.0251.0376", "2852039166", "fe80::1%eth0", "example.com", "1.2.3.4.5",
		"0x", "0x.0x.0x.0x", "08.8.8.8", "::ffff:a9fe:a9fe",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, host string) {
		got := ForbiddenHost(host)
		if a, err := netip.ParseAddr(host); err == nil && ForbiddenAddr(a) && !got {
			t.Fatalf("ForbiddenHost(%q) = false for a forbidden address literal", host)
		}
		if host != strings.TrimSpace(host) || strings.HasSuffix(host, ".") {
			return
		}
		if spelled := " \t" + asciiUpper(host) + ".\n"; ForbiddenHost(spelled) != got {
			t.Fatalf("ForbiddenHost(%q) = %v, but ForbiddenHost(%q) = %v", host, got, spelled, !got)
		}
	})
}

func FuzzNormalizeHost(f *testing.F) {
	for _, s := range []string{
		"GitHub.com", "github.com.", "github.com:443", " a.b ", "*.example.com", "[::1]:443", "a..b", "-a.com", "a_b.example",
		"metadata.google.internal:80", "metadata.google.internal.:80", "metadata.:80", "2001:db8::1", "fd00:ec2::254",
		"x.Instance-Data.", strings.Repeat("a", 64) + ".com", "例子.测试", "a.com:443:1", "example.com:80:evil",
	} {
		f.Add(s)
	}
	wide := Policy{Rules: []Rule{
		{Domain: "*.internal", Action: ActionAllow},
		{Domain: "*.com", Action: ActionAllow},
		{Domain: "*.aliyun.com", Action: ActionAllow},
		{Domain: "*.cn", Action: ActionAllow},
	}}
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, h string) {
		n := NormalizeHost(h)
		if IsMetadataHost(h) && (wide.DomainAllowed(h, 0, at) || wide.DomainAllowed(n, 443, at)) {
			t.Fatalf("metadata host %q is allowed by a wide wildcard rule", h)
		}
		if n == "" {
			return
		}
		if NormalizeHost(n) != n {
			t.Fatalf("NormalizeHost(%q) = %q is not stable: %q", h, n, NormalizeHost(n))
		}
		if n != strings.ToLower(n) || len(n) > 253 || strings.ContainsAny(n, ":*/ \t\r\n") || strings.HasSuffix(n, ".") {
			t.Fatalf("NormalizeHost(%q) = %q is not a plain lower-case host name", h, n)
		}
	})
}

func FuzzCheckRawURL(f *testing.F) {
	for _, s := range []string{
		"https://example.com/hook", "http://169.254.169.254/latest/meta-data/", "http://[fd00:ec2::254]/", "http://0xa9fea9fe/",
		"http://user:pw@metadata.google.internal:80/x", "https://[::ffff:169.254.169.254]:8443", "//169.254.169.254", "http://",
		" https://example.com ", "http://[fe80::1%25eth0]/", "http://2852039166", "mailto:a@b",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if CheckRawURL(raw) != nil {
			return
		}
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			t.Fatalf("CheckRawURL(%q) passed a URL that does not parse: %v", raw, err)
		}
		host := u.Hostname()
		if host == "" {
			t.Fatalf("CheckRawURL(%q) passed a URL without a host", raw)
		}
		if a, err := netip.ParseAddr(host); err == nil && ForbiddenAddr(a) {
			t.Fatalf("CheckRawURL(%q) passed the forbidden address %s", raw, a)
		}
	})
}
