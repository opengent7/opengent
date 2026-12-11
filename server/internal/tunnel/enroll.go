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

type TokenRedeemer interface {
	// 须原子消费令牌，防同一凭据注册多节点。
	Redeem(ctx context.Context, token string, node *tunnelv1.NodeInfo) (nodeID, targetID string, err error)
}

const InstanceTokenPrefix = "ogi_"

type InstanceRedeemer interface {
	// 令牌消费、签发与序列号登记须在同一事务。
	RedeemInstance(ctx context.Context, token string, sign func(instanceID string) (*x509.Certificate, error)) (instanceID, targetID string, cert *x509.Certificate, err error)
}

type EnrollmentServer struct {
	tunnelv1.UnimplementedEnrollmentServiceServer
	CA        *pki.CA
	Redeemer  TokenRedeemer
	Instances InstanceRedeemer
	CertTTL   time.Duration
	Logger    *slog.Logger
}

// 令牌无效一律返回 PermissionDenied，不区分原因。
func (s *EnrollmentServer) Register(ctx context.Context, req *tunnelv1.RegisterRequest) (*tunnelv1.RegisterResponse, error) {
	// 先校验 CSR，避免无效请求消耗一次性令牌。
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

// RegisterResponse.node_id 复用为实例 ID。
func (s *EnrollmentServer) registerInstance(ctx context.Context, req *tunnelv1.RegisterRequest) (*tunnelv1.RegisterResponse, error) {
	if s.Instances == nil {
		return nil, status.Error(codes.PermissionDenied, "invalid registration token")
	}
	instanceID, targetID, cert, err := s.Instances.RedeemInstance(ctx, req.GetToken(), func(instanceID string) (*x509.Certificate, error) {
		return s.CA.SignInstance(req.GetCsrDer(), instanceID, s.CertTTL)
	})
	if errors.Is(err, ErrInvalidToken) {
		return nil, status.Error(codes.PermissionDenied, "invalid registration token")
	}
	if err != nil {
		s.Logger.ErrorContext(ctx, "redeem instance bootstrap token", "error", err)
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

// 要求服务端证书链含指纹为 caFingerprint 的证书且链由其签发（用于无公共 CA 且未下发平台 CA 时）。
func PinnedTLSConfig(serverName, caFingerprint string) *tls.Config {
	want := strings.ToLower(strings.ReplaceAll(caFingerprint, ":", ""))
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         serverName,
		InsecureSkipVerify: true, //nolint:gosec // 链与主机名在 VerifyConnection 中校验
		VerifyConnection: func(cs tls.ConnectionState) error {
			var root *x509.Certificate
			for _, c := range cs.PeerCertificates {
				if CertificateFingerprint(c) == want {
					root = c
				}
			}
			if root == nil {
				return errors.New("server certificate chain does not contain the pinned CA")
			}
			pool := x509.NewCertPool()
			pool.AddCert(root)
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{
				Roots: pool, Intermediates: inter, DNSName: serverName,
			})
			if err != nil {
				return fmt.Errorf("verify server certificate: %w", err)
			}
			return nil
		},
	}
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
	// 显式 passthrough 保留原始主机名交给自定义拨号器（出站代理）：否则 gRPC 预解析后在集群 DNS 引流下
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
