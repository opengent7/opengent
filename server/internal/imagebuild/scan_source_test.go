package imagebuild

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func urlErr(err error) error {
	return &url.Error{Op: "Get", URL: "https://mirror.gcr.io/v2/", Err: err}
}

func TestScanDBFailureReason(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"dial timeout", urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}}), ScanDBReasonTimeout},
		{"deadline", fmt.Errorf("download: %w", context.DeadlineExceeded), ScanDBReasonTimeout},
		{"dns", urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "mirror.gcr.io", IsNotFound: true}}), ScanDBReasonDNS},
		{"dns timeout", urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "timeout", Name: "mirror.gcr.io", IsTimeout: true}}), ScanDBReasonTimeout},
		{"refused", urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}), ScanDBReasonRefused},
		{"tls", urlErr(x509.UnknownAuthorityError{}), ScanDBReasonTLS},
		{"401", &transport.Error{StatusCode: 401}, ScanDBReasonUnauthorized},
		{"403", &transport.Error{StatusCode: 403}, ScanDBReasonUnauthorized},
		{"404", &transport.Error{StatusCode: 404}, ScanDBReasonNotFound},
		{"502", &transport.Error{StatusCode: 502}, "http 502"},
		{"canceled", context.Canceled, ScanDBReasonCanceled},
		{"other", errors.New("expected one layer, got 2"), ScanDBReasonOther},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ScanDBFailureReason(c.err); got != c.want {
				t.Fatalf("reason %q, want %q (%v)", got, c.want, c.err)
			}
		})
	}
}

func TestScanDBSourceFailure(t *testing.T) {
	err := urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}})
	got := ScanDBSourceFailure("scan", VulnDB, "mirror.gcr.io/aquasec/trivy-db:2", "ghcr.io/aquasecurity/trivy-db:2", err)
	want := "[scan] could not download the db vulnerability database from mirror.gcr.io/aquasec/trivy-db:2 (timeout): " +
		"Get \"https://mirror.gcr.io/v2/\": dial tcp: i/o timeout; trying ghcr.io/aquasecurity/trivy-db:2\n"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// 最后一个来源没有"trying"；令牌脱敏，多行详情合成一行并截断。
	token := "db-token-0123456789"
	long := errors.New("unexpected response:\n" + token + "\n" + strings.Repeat("é", 400))
	got = ScanDBSourceFailure("prepare", JavaDB, "registry.example.com/trivy-java-db:1", "", long, token)
	if strings.Contains(got, token) || !strings.Contains(got, "[redacted]") || strings.Contains(got, "trying") ||
		strings.Count(got, "\n") != 1 || len(got) > 500 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…\n") || !strings.Contains(got, "java-db") {
		t.Fatalf("line: %q", got)
	}
}
