package operator

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type Identity struct {
	NodeID     string
	TargetID   string
	HubAddr    string
	ServerName string
	CA         *x509.Certificate
}

const (
	keyNodeID     = "node_id"
	keyTargetID   = "target_id"
	keyHubAddr    = "hub_addr"
	keyServerName = "server_name"
	keyCA         = "ca.pem"
	keyCert       = "tls.crt"
	keyKey        = "tls.key"
)

var ErrNoIdentity = errors.New("operator identity secret does not exist")

const secretTimeout = 30 * time.Second

type SecretStore struct {
	c         client.Client
	namespace string
	name      string

	mu   sync.Mutex
	cert *tls.Certificate
}

// c 必须为非缓存直连 client（GetAPIReader 不可写，缓存 client 读 Secret 可能滞后）。
func NewSecretStore(c client.Client, namespace, name string) *SecretStore {
	return &SecretStore{c: c, namespace: namespace, name: name}
}

func (s *SecretStore) Load(ctx context.Context) (*Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, secretTimeout)
	defer cancel()
	sec := &corev1.Secret{}
	if err := s.c.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, ErrNoIdentity
		}
		return nil, fmt.Errorf("read identity secret: %w", err)
	}
	d := sec.Data
	blk, _ := pem.Decode(d[keyCA])
	if blk == nil {
		return nil, errors.New("identity secret: ca.pem has no certificate")
	}
	ca, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("identity secret: %w", err)
	}
	cert, err := tls.X509KeyPair(d[keyCert], d[keyKey])
	if err != nil {
		return nil, fmt.Errorf("identity secret: %w", err)
	}
	s.mu.Lock()
	s.cert = &cert
	s.mu.Unlock()
	return &Identity{
		NodeID: string(d[keyNodeID]), TargetID: string(d[keyTargetID]),
		HubAddr: string(d[keyHubAddr]), ServerName: string(d[keyServerName]), CA: ca,
	}, nil
}

// Secret 已存在时报错，禁止覆盖已有身份。
func (s *SecretStore) Save(ctx context.Context, id Identity, cert tls.Certificate) error {
	data, err := certData(cert)
	if err != nil {
		return err
	}
	data[keyNodeID], data[keyTargetID] = []byte(id.NodeID), []byte(id.TargetID)
	data[keyHubAddr], data[keyServerName] = []byte(id.HubAddr), []byte(id.ServerName)
	data[keyCA] = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: id.CA.Raw})
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: s.namespace, Name: s.name,
			Labels: map[string]string{k8s.LabelManagedBy: k8s.ManagedBy, k8s.LabelComponent: "operator-identity"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	ctx, cancel := context.WithTimeout(ctx, secretTimeout)
	defer cancel()
	if err := s.c.Create(ctx, sec); err != nil {
		return fmt.Errorf("create identity secret: %w", err)
	}
	s.mu.Lock()
	s.cert = &cert
	s.mu.Unlock()
	return nil
}

func (s *SecretStore) Certificate() (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cert == nil {
		return nil, ErrNoIdentity
	}
	c := *s.cert
	return &c, nil
}

func (s *SecretStore) Replace(cert tls.Certificate) error {
	data, err := certData(cert)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), secretTimeout)
	defer cancel()
	sec := &corev1.Secret{}
	if err := s.c.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, sec); err != nil {
		return fmt.Errorf("read identity secret: %w", err)
	}
	patch := client.MergeFrom(sec.DeepCopy())
	if sec.Data == nil {
		sec.Data = make(map[string][]byte)
	}
	sec.Data[keyCert], sec.Data[keyKey] = data[keyCert], data[keyKey]
	if err := s.c.Patch(ctx, sec, patch); err != nil {
		return fmt.Errorf("update identity secret: %w", err)
	}
	s.mu.Lock()
	s.cert = &cert
	s.mu.Unlock()
	return nil
}

func certData(cert tls.Certificate) (map[string][]byte, error) {
	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("operator key must be ECDSA")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	var certPEM []byte
	for _, c := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c})...)
	}
	return map[string][]byte{
		keyCert: certPEM,
		keyKey:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
	}, nil
}

var _ tunnel.CertStore = (*SecretStore)(nil)
