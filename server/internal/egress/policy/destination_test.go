package policy

import (
	"errors"
	"testing"
)

func TestForbiddenHost(t *testing.T) {
	for host, want := range map[string]bool{
		// 云元数据地址与主机名
		"169.254.169.254":               true,
		"169.254.170.2":                 true,
		"169.254.0.23":                  true,
		"100.100.100.200":               true, // 阿里云
		"192.0.0.192":                   true, // Oracle
		"fd00:ec2::254":                 true,
		"[fd00:ec2::254]":               true,
		"fd20:ce::254":                  true,
		"metadata.google.internal":      true,
		"METADATA.GOOGLE.INTERNAL.":     true,
		"metadata.goog":                 true,
		"metadata":                      true,
		"metadata.tencentyun.com":       true,
		"token.metadata.tencentyun.com": true,
		"instance-data.ec2.internal":    true,
		"169.254.169.254.":              true,
		"[::ffff:169.254.169.254]":      true, // IPv4 映射
		"::ffff:a9fe:a9fe":              true,
		"::169.254.169.254":             true, // IPv4 兼容（已废弃）
		"64:ff9b::169.254.169.254":      true, // NAT64
		"2002:a9fe:a9fe::1":             true, // 6to4
		"fe80::1%.":                     true, // zone 以点结尾
		"::% ":                          true, // zone 是空白
		"[fe80::1%.]":                   true,
		"2852039166":                    true, // 十进制
		"0xa9fea9fe":                    true, // 十六进制
		"0251.0376.0251.0376":           true, // 八进制
		"0xa9.0xfe.0xa9.0xfe":           true,
		"169.254.43518":                 true, // 省略的段
		"169.16689662":                  true,
		"0251.254.169.254":              true,
		// 链路本地、未指定、组播
		"169.254.1.1":    true,
		"fe80::1":        true,
		"fe80::1%eth0":   true,
		"[fe80::1%eth0]": true,
		"0.0.0.0":        true,
		"0":              true,
		"0.1.2.3":        true,
		"::":             true,
		"224.0.0.1":      true,
		"ff02::1":        true,
		"":               true,
		// 允许：公网、私有、回环、CGNAT（私有化部署的后端）
		"api.openai.com":      false,
		"api.anthropic.com":   false,
		"10.0.0.8":            false,
		"192.168.1.10":        false,
		"172.16.0.1":          false,
		"127.0.0.1":           false,
		"::1":                 false,
		"localhost":           false,
		"100.64.0.1":          false,
		"fd12:3456::1":        false,
		"8.8.8.8":             false,
		"134744072":           false, // 8.8.8.8 的十进制写法
		"metadata.example":    false,
		"notmetadata.goog":    false,
		"169.254.169.254.com": false, // 普通域名：连接时按解析结果检查
		"1.2.3.4.5":           false,
		"0x":                  true, // inet_aton: 0.0.0.0
	} {
		if got := ForbiddenHost(host); got != want {
			t.Errorf("ForbiddenHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://169.254.169.254/latest/meta-data":         true,
		"https://[::ffff:a9fe:a9fe]:443/v1":               true,
		"http://2852039166:80/":                           true,
		"http://metadata.google.internal/computeMetadata": true,
		"http://[fe80::1%25en0]/":                         true,
		"http://[fe80::1%25.]/":                           true,
		"https://api.openai.com/v1":                       false,
		"http://10.1.2.3:8080/v1":                         false,
		"http://127.0.0.1:3000":                           false,
	} {
		err := CheckRawURL(raw)
		if (err != nil) != want {
			t.Errorf("CheckRawURL(%q) = %v, want forbidden=%v", raw, err, want)
		}
		if err != nil && !errors.Is(err, ErrForbiddenDestination) {
			t.Errorf("CheckRawURL(%q) = %v, want ErrForbiddenDestination", raw, err)
		}
	}
	if !errors.Is(CheckURL(nil), ErrForbiddenDestination) {
		t.Error("nil URL must be forbidden")
	}
}

func TestIsPrivateHostTransitionAndLegacyForms(t *testing.T) {
	for _, tc := range []struct {
		host    string
		wantPrv bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.1..", false},                  // double trailing dot is not a valid IP literal
		{"2130706433", true},                    // 127.0.0.1 decimal
		{"0x7f000001", true},                    // 127.0.0.1 hex
		{"0177.0.0.1", true},                    // 127.0.0.1 octal
		{"127.1", true},                         // 127.0.0.1 shorthand
		{"10.0.0.5", true},                      // RFC1918
		{"100.64.0.1", true},                    // CGNAT
		{"[::ffff:127.0.0.1]", true},            // IPv4-mapped loopback
		{"[::ffff:10.0.0.1]", true},             // IPv4-mapped RFC1918
		{"[64:ff9b::0a00:0001]", true},          // NAT64 RFC1918
		{"[64:ff9b::7f00:0001]", true},          // NAT64 loopback
		{"[64:ff9b:1::0a00:0001]", true},        // local NAT64 /96 RFC1918
		{"[64:ff9b:1:0a00:0000:0100::1]", true}, // local NAT64 /48 RFC1918
		{"[2002:0a00:0001::1]", true},           // 6to4 RFC1918
		{"[::10.0.0.1]", true},                  // IPv4-compatible RFC1918
		{"[fd12:3456::1]", true},                // ULA
		{"[::1%en0]", true},                     // zoned loopback
		{"localhost", true},                     // loopback hostname
		{"sub.localhost", true},                 // loopback subdomain
		{"8.8.8.8", false},                      // public IPv4
		{"134744072", false},                    // 8.8.8.8 decimal
		{"[64:ff9b::0808:0808]", false},         // NAT64 public IPv4
		{"api.example.com", false},              // domain name
		{"", false},
	} {
		if got := IsPrivateHost(tc.host); got != tc.wantPrv {
			t.Errorf("IsPrivateHost(%q) = %v, want %v", tc.host, got, tc.wantPrv)
		}
	}
}
