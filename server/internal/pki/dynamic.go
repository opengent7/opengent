package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const defaultRenewBefore = 30 * 24 * time.Hour

type DynamicCertificate struct {
	clock       clock.Clock
	ttl         time.Duration
	renewBefore time.Duration
	issue       func() (tls.Certificate, error)

	mu       sync.RWMutex
	cert     tls.Certificate
	notAfter time.Time
}

func NewDynamicServerCert(ca *CA, dnsNames []string, ttl time.Duration) (*DynamicCertificate, error) {
	if ca == nil {
		return nil, errors.New("platform CA is required")
	}
	names := slices.Clone(dnsNames)
	return newDynamicCertificate(ca.clock, ttl, func() (tls.Certificate, error) {
		return ca.IssueServer(names, ttl)
	})
}

func NewDynamicPlatformClientCert(ca *CA, component string, ttl time.Duration) (*DynamicCertificate, error) {
	if ca == nil {
		return nil, errors.New("platform CA is required")
	}
	return newDynamicCertificate(ca.clock, ttl, func() (tls.Certificate, error) {
		return ca.IssuePlatformClient(component, ttl)
	})
}

func NewRuntimeServerCert(clk clock.Clock) (*DynamicCertificate, error) {
	const ttl = 30 * 24 * time.Hour
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return newDynamicCertificate(clk, ttl, func() (tls.Certificate, error) {
		now := clk.Now()
		tmpl := &x509.Certificate{
			SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "opengent-runtime-agent"},
			NotBefore: now.Add(-clockSkew), NotAfter: now.Add(ttl),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
		if err != nil {
			return tls.Certificate{}, err
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			return tls.Certificate{}, err
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
	})
}

func newDynamicCertificate(clk clock.Clock, ttl time.Duration, issue func() (tls.Certificate, error)) (*DynamicCertificate, error) {
	if ttl <= 0 {
		return nil, errors.New("certificate TTL must be positive")
	}
	renewBefore := defaultRenewBefore
	if third := ttl / 3; third < renewBefore {
		renewBefore = third
	}
	initial, err := issue()
	if err != nil {
		return nil, err
	}
	var notAfter time.Time
	if initial.Leaf != nil {
		notAfter = initial.Leaf.NotAfter
	} else {
		notAfter = clk.Now().Add(ttl)
	}
	return &DynamicCertificate{
		clock:       clk,
		ttl:         ttl,
		renewBefore: renewBefore,
		issue:       issue,
		cert:        initial,
		notAfter:    notAfter,
	}, nil
}

func (d *DynamicCertificate) Certificate() (*tls.Certificate, error) {
	now := d.clock.Now()
	d.mu.RLock()
	if now.Add(d.renewBefore).Before(d.notAfter) {
		c := d.cert
		d.mu.RUnlock()
		return &c, nil
	}
	d.mu.RUnlock()

	d.mu.Lock()
	defer d.mu.Unlock()
	now = d.clock.Now()
	if now.Add(d.renewBefore).Before(d.notAfter) {
		c := d.cert
		return &c, nil
	}
	fresh, err := d.issue()
	if err != nil {
		if now.Before(d.notAfter) {
			c := d.cert
			return &c, nil
		}
		return nil, err
	}
	d.cert = fresh
	if fresh.Leaf != nil {
		d.notAfter = fresh.Leaf.NotAfter
	} else {
		d.notAfter = now.Add(d.ttl)
	}
	c := d.cert
	return &c, nil
}

func (d *DynamicCertificate) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return d.Certificate()
}

func (d *DynamicCertificate) GetClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return d.Certificate()
}
