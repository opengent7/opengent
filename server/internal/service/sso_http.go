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

func (t oidcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
