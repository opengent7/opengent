package pki

import (
	"crypto/tls"
	"errors"
	"slices"
	"sync"
	"time"
)

const defaultRenewBefore = 30 * 24 * time.Hour

// DynamicCertificate 在进程持有平台 CA 时按需自动重签内部 mTLS 证书，
// 消除 90 天静态叶证书在长运行集群中同时过期导致的硬中断。
type DynamicCertificate struct {
	ca          *CA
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
	return newDynamicCertificate(ca, ttl, func() (tls.Certificate, error) {
		return ca.IssueServer(names, ttl)
	})
}

func NewDynamicPlatformClientCert(ca *CA, component string, ttl time.Duration) (*DynamicCertificate, error) {
	if ca == nil {
		return nil, errors.New("platform CA is required")
	}
	return newDynamicCertificate(ca, ttl, func() (tls.Certificate, error) {
		return ca.IssuePlatformClient(component, ttl)
	})
}

func newDynamicCertificate(ca *CA, ttl time.Duration, issue func() (tls.Certificate, error)) (*DynamicCertificate, error) {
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
		notAfter = ca.clock.Now().Add(ttl)
	}
	return &DynamicCertificate{
		ca:          ca,
		ttl:         ttl,
		renewBefore: renewBefore,
		issue:       issue,
		cert:        initial,
		notAfter:    notAfter,
	}, nil
}

// Certificate 返回当前有效叶证书；若剩余有效期不足 renewBefore 则自动重签并缓存。
func (d *DynamicCertificate) Certificate() (*tls.Certificate, error) {
	now := d.ca.clock.Now()
	d.mu.RLock()
	if now.Add(d.renewBefore).Before(d.notAfter) {
		c := d.cert
		d.mu.RUnlock()
		return &c, nil
	}
	d.mu.RUnlock()

	d.mu.Lock()
	defer d.mu.Unlock()
	now = d.ca.clock.Now()
	if now.Add(d.renewBefore).Before(d.notAfter) {
		c := d.cert
		return &c, nil
	}
	fresh, err := d.issue()
	if err != nil {
		// 若旧证书尚未彻底过期，降级继续返回旧证书而非立即中断握手。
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
