package imagebuild

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// 失败原因短词须保持稳定，供构建日志与 Node Agent 结构化日志消费。

const (
	ScanDBReasonTimeout      = "timeout"
	ScanDBReasonDNS          = "dns lookup failed"
	ScanDBReasonRefused      = "connection refused"
	ScanDBReasonTLS          = "tls error"
	ScanDBReasonUnauthorized = "unauthorized"
	ScanDBReasonNotFound     = "not found"
	ScanDBReasonCanceled     = "canceled"
	ScanDBReasonOther        = "error"
)

const maxScanDBErrDetail = 300

func ScanDBFailureReason(err error) string {
	var (
		dnsErr   *net.DNSError
		netErr   net.Error
		trErr    *transport.Error
		certErr  *tls.CertificateVerificationError
		hostErr  x509.HostnameError
		authErr  x509.UnknownAuthorityError
		invErr   x509.CertificateInvalidError
		recErr   tls.RecordHeaderError
		alertErr tls.AlertError
	)
	switch {
	case err == nil:
		return ""
	case errors.As(err, &trErr):
		switch trErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return ScanDBReasonUnauthorized
		case http.StatusNotFound:
			return ScanDBReasonNotFound
		}
		return fmt.Sprintf("http %d", trErr.StatusCode)
	case errors.As(err, &dnsErr):
		if dnsErr.IsTimeout {
			return ScanDBReasonTimeout
		}
		return ScanDBReasonDNS
	case errors.Is(err, syscall.ECONNREFUSED):
		return ScanDBReasonRefused
	case errors.As(err, &certErr), errors.As(err, &hostErr), errors.As(err, &authErr), errors.As(err, &invErr),
		errors.As(err, &recErr), errors.As(err, &alertErr):
		return ScanDBReasonTLS
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ScanDBReasonTimeout
	case errors.Is(err, context.Canceled):
		return ScanDBReasonCanceled
	}
	return ScanDBReasonOther
}

func ScanDBSourceFailure(step string, k ScanDBKind, repo, next string, err error, secrets ...string) string {
	detail := strings.Join(strings.Fields(Redact(err.Error(), secrets...)), " ")
	if len(detail) > maxScanDBErrDetail {
		cut := maxScanDBErrDetail
		for cut > 0 && (detail[cut]&0xC0) == 0x80 { // 不截断多字节字符
			cut--
		}
		detail = detail[:cut] + "…"
	}
	line := fmt.Sprintf("[%s] could not download the %s vulnerability database from %s (%s): %s", step, k.Kind, repo, ScanDBFailureReason(err), detail)
	if next != "" {
		line += "; trying " + next
	}
	return line + "\n"
}
