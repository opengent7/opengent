package tunnel

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var ErrInvalidToken = errors.New("invalid registration token")

var ErrHandlePersistPending = errors.New("HANDLE_PERSIST_PENDING")

type TokenRedeemer interface {
	Redeem(ctx context.Context, token string, node *tunnelv1.NodeInfo) (nodeID, targetID string, err error)
}

const InstanceTokenPrefix = "ogi_"

type InstanceRedeemer interface {
	RedeemInstance(ctx context.Context, token string, sign func(instanceID string) (*x509.Certificate, error)) (instanceID, targetID string, cert *x509.Certificate, err error)
}

type PlacementRedeemer interface {
	RedeemPlacement(ctx context.Context, token string, signWithBinding func(instanceID, bindingClaim string, isCandidate bool) (*x509.Certificate, error)) (instanceID, targetID string, cert *x509.Certificate, err error)
}

type EnrollmentServer struct {
	tunnelv1.UnimplementedEnrollmentServiceServer
	CA        *pki.CA
	Redeemer  TokenRedeemer
	Instances InstanceRedeemer
	CertTTL   time.Duration
	Logger    *slog.Logger
}

func (s *EnrollmentServer) Register(ctx context.Context, req *tunnelv1.RegisterRequest) (*tunnelv1.RegisterResponse, error) {
	csr, err := x509.ParseCertificateRequest(req.GetCsrDer())
	if err != nil || csr.CheckSignature() != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid CSR")
	}
	if strings.HasPrefix(req.GetToken(), InstanceTokenPrefix) {
		return s.registerInstance(ctx, req)
	}
	nodeID, targetID, err := s.Redeemer.Redeem(ctx, req.GetToken(), req.GetNode())
	if errors.Is(err, ErrInvalidToken) {
		return nil, status.Error(codes.PermissionDenied, "invalid registration token")
	}
	if err != nil {
		s.Logger.ErrorContext(ctx, "redeem registration token", "error", err)
		return nil, status.Error(codes.Internal, "registration failed")
	}
	cert, err := s.CA.SignNode(req.GetCsrDer(), nodeID, s.CertTTL)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid CSR")
	}
	s.Logger.InfoContext(ctx, "node enrolled", "node_id", nodeID, "target_id", targetID, "hostname", req.GetNode().GetHostname())
	return &tunnelv1.RegisterResponse{
		NodeId: nodeID, TargetId: targetID, CertificateDer: cert.Raw,
		CaCertificateDer: s.CA.Certificate().Raw, ExpiresAt: timestamppb.New(cert.NotAfter),
	}, nil
}

func (s *EnrollmentServer) registerInstance(ctx context.Context, req *tunnelv1.RegisterRequest) (*tunnelv1.RegisterResponse, error) {
	if s.Instances == nil {
		return nil, status.Error(codes.PermissionDenied, "invalid registration token")
	}
	var (
		instanceID, targetID string
		cert                 *x509.Certificate
		err                  error
	)
	if pr, ok := s.Instances.(PlacementRedeemer); ok {
		instanceID, targetID, cert, err = pr.RedeemPlacement(ctx, req.GetToken(), func(instanceID, bindingClaim string, isCandidate bool) (*x509.Certificate, error) {
			if isCandidate {
				return s.CA.SignPlacement(req.GetCsrDer(), instanceID, bindingClaim, s.CertTTL)
			}
			if bindingClaim == "" {
				return s.CA.SignInstance(req.GetCsrDer(), instanceID, s.CertTTL)
			}
			return s.CA.SignInstanceWithPlacement(req.GetCsrDer(), instanceID, bindingClaim, s.CertTTL)
		})
	} else {
		instanceID, targetID, cert, err = s.Instances.RedeemInstance(ctx, req.GetToken(), func(instanceID string) (*x509.Certificate, error) {
			return s.CA.SignInstance(req.GetCsrDer(), instanceID, s.CertTTL)
		})
	}
	if errors.Is(err, ErrHandlePersistPending) {
		return nil, status.Error(codes.FailedPrecondition, "HANDLE_PERSIST_PENDING")
	}
	if errors.Is(err, ErrInvalidToken) {
		return nil, status.Error(codes.PermissionDenied, "invalid registration token")
	}
	if err != nil {
		s.Logger.ErrorContext(ctx, "instance enrollment failed")
		return nil, status.Error(codes.Internal, "registration failed")
	}
	s.Logger.InfoContext(ctx, "instance tunnel enrolled", "instance_id", instanceID, "target_id", targetID)
	return &tunnelv1.RegisterResponse{
		NodeId: instanceID, TargetId: targetID, CertificateDer: cert.Raw,
		CaCertificateDer: s.CA.Certificate().Raw, ExpiresAt: timestamppb.New(cert.NotAfter),
	}, nil
}

func ServerTLSConfig(serverCert tls.Certificate, ca *pki.CA) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
}

func DynamicServerTLSConfig(serverCert *pki.DynamicCertificate, ca *pki.CA) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: serverCert.GetCertificate,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      ca.Pool(),
	}
}

func CertificateFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func PinnedTLSConfig(serverName, caFingerprint string) *tls.Config {
	want := strings.ToLower(strings.ReplaceAll(caFingerprint, ":", ""))
	return pki.PinnedClientTLSConfig(serverName, func(chain []*x509.Certificate) (*x509.Certificate, error) {
		if serverName == "" || len(chain) < 2 {
			return nil, errors.New("enrollment requires a server name and a pinned CA chain")
		}
		for _, c := range chain[1:] {
			if c.IsCA && CertificateFingerprint(c) == want {
				return c, nil
			}
		}
		return nil, errors.New("server certificate chain does not contain the pinned CA")
	})
}

type Enrollment struct {
	NodeID   string
	TargetID string
	Cert     tls.Certificate
	CA       *x509.Certificate
}

func Enroll(ctx context.Context, address, serverName, caFingerprint, token string, node *tunnelv1.NodeInfo, opts ...grpc.DialOption) (*Enrollment, error) {
	key, csr, err := pki.NewKeyAndCSR(node.GetHostname())
	if err != nil {
		return nil, err
	}
	opts = append([]grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(PinnedTLSConfig(serverName, caFingerprint)))}, opts...)
	// external: Explicit passthrough keeps the raw hostname for the custom proxy dialer instead of letting gRPC pre-resolve DNS.
	// 代理会收到自身 ClusterIP 而非平台主机名并拒绝连接。
	target := address
	if !strings.Contains(address, ":///") {
		target = "passthrough:///" + address
	}
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	resp, err := tunnelv1.NewEnrollmentServiceClient(conn).Register(ctx, &tunnelv1.RegisterRequest{
		Token: token, CsrDer: csr, Node: node,
	})
	if err != nil {
		return nil, fmt.Errorf("register node: %w", err)
	}
	leaf, err := x509.ParseCertificate(resp.GetCertificateDer())
	if err != nil {
		return nil, fmt.Errorf("parse node certificate: %w", err)
	}
	ca, err := x509.ParseCertificate(resp.GetCaCertificateDer())
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate: %w", err)
	}
	if CertificateFingerprint(ca) != strings.ToLower(strings.ReplaceAll(caFingerprint, ":", "")) {
		return nil, errors.New("CA returned by registration does not match the pinned fingerprint")
	}
	return &Enrollment{
		NodeID: resp.GetNodeId(), TargetID: resp.GetTargetId(), CA: ca,
		Cert: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}, nil
}
