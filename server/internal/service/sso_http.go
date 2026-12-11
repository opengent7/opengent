package service

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

func validateOIDCURL(raw string, development bool) error {
	if err := domain.ValidateIssuer(raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return domain.ErrInvalidIssuer
	}
	// 红线：保存时即拒绝云元数据、链路本地等地址字面量与元数据主机名（连接时另有只连公网地址的检查）。
	if err := egress.CheckURL(u); err != nil {
		return fmt.Errorf("issuer must not point to a cloud metadata or link-local address: %w", err)
	}
	if u.Scheme != "https" && !development {
		return domain.ErrInvalidIssuer
	}
	return nil
}

type oidcTransport struct {
	base        http.RoundTripper
	development bool
}

// 每跳（含重定向）均校验目标地址并限制响应大小。
func (t oidcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// OAuth token URLs may have a query; all destinations still undergo dial-time checks.
	u := *req.URL
	u.RawQuery, u.Fragment = "", ""
	if err := validateOIDCURL(u.String(), t.development); err != nil {
		return nil, err
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil {
		resp.Body = &oidcBody{Reader: io.LimitReader(resp.Body, 1<<20), Closer: resp.Body}
	}
	return resp, err
}

type oidcBody struct {
	io.Reader
	io.Closer
}

func newOIDCClient(development bool) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	d.Control = func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		a := ap.Addr().Unmap()
		if development && a.IsLoopback() {
			return nil
		}
		if egress.IsMetadata(a) || egress.IsPrivate(a) || !a.IsGlobalUnicast() {
			return errors.New("OIDC destination must be public")
		}
		return nil
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = d.DialContext
	return &http.Client{
		Transport: oidcTransport{base: tr, development: development},
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("OIDC redirects are not allowed")
		},
	}
}
