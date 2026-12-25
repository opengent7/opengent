package policy

import (
	"errors"
	"testing"
)

func TestForbiddenHost(t *testing.T) {
	for host, want := range map[string]bool{
		"169.254.169.254":                    true,
		"169.254.170.2":                      true,
		"169.254.0.23":                       true,
		"100.100.100.200":                    true,
		"192.0.0.192":                        true,
		"fd00:ec2::254":                      true,
		"[fd00:ec2::254]":                    true,
		"fd20:ce::254":                       true,
		"metadata.google.internal":           true,
		"METADATA.GOOGLE.INTERNAL.":          true,
		"metadata.google.internal.:80":       true,
		"metadata.:80":                       true,
		"metadata.goog":                      true,
		"metadata":                           true,
		"metadata.tencentyun.com":            true,
		"token.metadata.tencentyun.com":      true,
		"instance-data.ec2.internal":         true,
		"169.254.169.254.":                   true,
		"[::ffff:169.254.169.254]":           true,
		"::ffff:a9fe:a9fe":                   true,
		"::ffff:0:169.254.169.254":           true,
		"::169.254.169.254":                  true,
		"64:ff9b::169.254.169.254":           true,
		"64:ff9b:1:0001:0002:0300::":         true,
		"64:ff9b:1:0000:0001:0203::":         true,
		"64:ff9b:1:0000:0000:0102:0300:0000": true,
		"2002:a9fe:a9fe::1":                  true,
		"2001:0000:a9fe:a9fe::f7f7:f7f7":     true,
		"2001:0000:0808:0808::5601:5601":     true,
		"2001:0000:0808:0808::f7f7:f7f7":     false,
		"::5efe:169.254.169.254":             true,
		"::200:5efe:169.254.169.254":         true,
		"fe80::5efe:169.254.169.254":         true,
		"::5efe:8.8.8.8":                     false,
		"::ffff:0:8.8.8.8":                   false,
		"fe80::1%.":                          true,
		"::% ":                               true,
		"[fe80::1%.]":                        true,
		"2852039166":                         true,
		"0xa9fea9fe":                         true,
		"0251.0376.0251.0376":                true,
		"0xa9.0xfe.0xa9.0xfe":                true,
		"169.254.43518":                      true,
		"169.16689662":                       true,
		"0251.254.169.254":                   true,
		"169.254.1.1":                        true,
		"fe80::1":                            true,
		"fe80::1%eth0":                       true,
		"[fe80::1%eth0]":                     true,
		"0.0.0.0":                            true,
		"0":                                  true,
		"0.1.2.3":                            true,
		"::":                                 true,
		"224.0.0.1":                          true,
		"ff02::1":                            true,
		"":                                   true,
		"api.openai.com":                     false,
		"api.anthropic.com":                  false,
		"10.0.0.8":                           false,
		"192.168.1.10":                       false,
		"172.16.0.1":                         false,
		"127.0.0.1":                          false,
		"::1":                                false,
		"localhost":                          false,
		"100.64.0.1":                         false,
		"fd12:3456::1":                       false,
		"8.8.8.8":                            false,
		"134744072":                          false,
		"metadata.example":                   false,
		"notmetadata.goog":                   false,
		"169.254.169.254.com":                false,
		"1.2.3.4.5":                          false,
		"0x":                                 true,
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
		{"127.0.0.1..", false},
		{"2130706433", true},
		{"0x7f000001", true},
		{"0177.0.0.1", true},
		{"127.1", true},
		{"10.0.0.5", true},
		{"100.64.0.1", true},
		{"[::ffff:127.0.0.1]", true},
		{"[::ffff:10.0.0.1]", true},
		{"[64:ff9b::0a00:0001]", true},
		{"[64:ff9b::7f00:0001]", true},
		{"[64:ff9b:1::0a00:0001]", true},
		{"[64:ff9b:1:0a00:0000:0100::1]", true},
		{"[2002:0a00:0001::1]", true},
		{"[::10.0.0.1]", true},
		{"[::ffff:0:10.0.0.1]", true},
		{"[::ffff:0:8.8.8.8]", false},
		{"[2001:0000:0a00:0001::f7f7:f7f7]", true},
		{"[2001:0000:0808:0808::f5ff:fffe]", true},
		{"[2001:0000:0808:0808::f7f7:f7f7]", false},
		{"[::5efe:10.0.0.1]", true},
		{"[::5efe:8.8.8.8]", false},
		{"192.0.0.192", true},
		{"[fd12:3456::1]", true},
		{"[::1%en0]", true},
		{"localhost", true},
		{"sub.localhost", true},
		{"8.8.8.8", false},
		{"134744072", false},
		{"[64:ff9b::0808:0808]", false},
		{"api.example.com", false},
		{"", false},
	} {
		if got := IsPrivateHost(tc.host); got != tc.wantPrv {
			t.Errorf("IsPrivateHost(%q) = %v, want %v", tc.host, got, tc.wantPrv)
		}
	}
}

func TestParseLegacyIPv4BoundaryMatrix(t *testing.T) {
	cases := []struct {
		in     string
		wantOK bool
		wantIP string
	}{
		{"", false, ""},
		{".", false, ""},
		{"api.openai.com", false, ""},
		{"0", true, "0.0.0.0"},
		{"0.0.0.0", true, "0.0.0.0"},
		{"255.255.255.255", true, "255.255.255.255"},
		{"2852039166", true, "169.254.169.254"},
		{"4294967295", true, "255.255.255.255"},
		{"4294967296", false, ""},
		{"169.16689662", true, "169.254.169.254"},
		{"169.16777216", false, ""},
		{"169.254.43518", true, "169.254.169.254"},
		{"169.254.65536", false, ""},
		{"169.254.169.254", true, "169.254.169.254"},
		{"169.254.169.256", false, ""},
		{"256.0.0.1", false, ""},
		{"1.2.3.4.5", false, ""},
		{"1.2.3.4.", false, ""},
		{"1.2..3", false, ""},
		{".1.2.3", false, ""},
		{"0x", true, "0.0.0.0"},
		{"0x.0x.0x.0x", true, "0.0.0.0"},
		{"0xa9fea9fe", true, "169.254.169.254"},
		{"0xa9.0xfe.0xa9.0xfe", true, "169.254.169.254"},
		{"0x100.0.0.1", false, ""},
		{"0x100000000", false, ""},
		{"0x7f.1", true, "127.0.0.1"},
		{"0251.0376.0251.0376", true, "169.254.169.254"},
		{"0177.0.0.1", true, "127.0.0.1"},
		{"00000177.000.000.001", true, "127.0.0.1"},
		{"08.8.8.8", false, ""},
		{"09", false, ""},
		{"+127.0.0.1", false, ""},
		{"-1.0.0.1", false, ""},
		{"127.0.0.1 ", false, ""},
		{" 127.0.0.1", false, ""},
		{"::ffff:169.254.169.254", false, ""},
		{"127.0.0.1:80", false, ""},
	}
	for _, tc := range cases {
		got, ok := parseLegacyIPv4(tc.in)
		if ok != tc.wantOK {
			t.Errorf("parseLegacyIPv4(%q) ok = %v (ip=%s), want %v", tc.in, ok, got, tc.wantOK)
			continue
		}
		if ok && got.String() != tc.wantIP {
			t.Errorf("parseLegacyIPv4(%q) = %s, want %s", tc.in, got, tc.wantIP)
		}
	}
}

func TestHostCandidatesIDNAAndForbidden(t *testing.T) {
	if !ForbiddenHost("metadata.google.internal") {
		t.Fatal("metadata host must be forbidden")
	}
	if !ForbiddenHost("ｍｅｔａｄａｔａ.google.internal") {
		t.Fatal("fullwidth unicode IDNA metadata host must be forbidden")
	}
	if !IsLoopbackHost("ｌｏｃａｌｈｏｓｔ") {
		t.Fatal("fullwidth unicode IDNA localhost must be loopback")
	}
	if ForbiddenHost("例子.测试") {
		t.Fatal("ordinary IDNA host must not be forbidden")
	}
}
