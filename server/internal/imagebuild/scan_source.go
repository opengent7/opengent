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

// 漏洞库来源按顺序尝试，前一个来源失败后改用下一个。失败原因写进构建日志（管理员可见），便于排查离线部署的来源配置与
// 构建机的网络（例如 mirror.gcr.io 直连超时后改用 ghcr.io）。原因分类是稳定的短词，同时用作 Node Agent 结构化日志的字段。

// 漏洞库来源失败的原因分类。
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

// maxScanDBErrDetail 是构建日志中失败详情的长度上限（字节）。
const maxScanDBErrDetail = 300

// ScanDBFailureReason 把漏洞库下载错误归为一个短的原因分类。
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

// ScanDBSourceFailure 是某个漏洞库来源下载失败时写进构建日志的一行（含换行）：原因分类、脱敏并截断后的详情，以及接着尝试的
// 来源（next 为空表示这是最后一个来源）。secrets 中的令牌替换为 [redacted]。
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
