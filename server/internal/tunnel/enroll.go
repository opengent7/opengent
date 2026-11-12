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

// ErrInvalidToken 表示注册令牌不存在、已过期或已使用。
var ErrInvalidToken = errors.New("invalid registration token")

// TokenRedeemer 校验并消费一次性注册令牌，返回为节点分配的节点 ID 与所属执行目标。
type TokenRedeemer interface {
	// Redeem 必须原子消费令牌，避免同一凭据注册多个节点。
	Redeem(ctx context.Context, token string, node *tunnelv1.NodeInfo) (nodeID, targetID string, err error)
}

// InstanceTokenPrefix 是实例引导令牌的前缀（与节点注册令牌区分）。
const InstanceTokenPrefix = "ogi_"

// InstanceRedeemer 校验并消费实例引导令牌（需求文档 §8.8.3；M2 U3）。sign 在同一事务中为令牌所属实例签发证书，
// 实现方登记证书序列号，之后只有该证书能连接。
type InstanceRedeemer interface {
	// RedeemInstance 将令牌消费、证书签发和序列号登记置于同一事务。
	RedeemInstance(ctx context.Context, token string, sign func(instanceID string) (*x509.Certificate, error)) (instanceID, targetID string, cert *x509.Certificate, err error)
}

// EnrollmentServer 实现 EnrollmentService：用注册令牌换取节点证书，用实例引导令牌换取实例证书。
type EnrollmentServer struct {
	tunnelv1.UnimplementedEnrollmentServiceServer
	CA       *pki.CA
	Redeemer TokenRedeemer
	// Instances 为空时不接受实例引导令牌。
	Instances InstanceRedeemer
	CertTTL   time.Duration
	Logger    *slog.Logger
}

// Register 校验 CSR 与注册令牌并签发证书。令牌无效时返回 PermissionDenied，不区分具体原因。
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

// registerInstance 用实例引导令牌为实例签发只对本实例有效的证书（RegisterResponse.node_id 为实例 ID）。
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

// ServerTLSConfig 返回 Tunnel Hub 的 TLS 配置：要求并校验由平台 CA 签发的客户端证书。
func ServerTLSConfig(serverCert tls.Certificate, ca *pki.CA) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
}

// CertificateFingerprint 返回证书 DER 的 SHA-256 指纹（十六进制）。安装命令用它固定注册服务的 CA，
// 使节点在尚未拿到平台 CA 之前也能防止中间人。
func CertificateFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// PinnedTLSConfig 返回注册时使用的客户端 TLS 配置：服务端证书链中必须有指纹为 caFingerprint 的证书，
// 且链本身由该证书签发。用于平台 CA 尚未下发、也不依赖公共 CA 的场景。
func PinnedTLSConfig(serverName, caFingerprint string) *tls.Config {
	want := strings.ToLower(strings.ReplaceAll(caFingerprint, ":", ""))
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: serverName,
		// 标准校验需要预先知道根证书；这里改为在 VerifyConnection 中用固定指纹的 CA 校验链。
		InsecureSkipVerify: true, //nolint:gosec // 链与主机名在 VerifyConnection 中校验
		VerifyConnection: func(cs tls.ConnectionState) error {
			var root *x509.Certificate
			for _, c := range cs.PeerCertificates {
				if CertificateFingerprint(c) == want {
					root = c
				}
			}
			if root == nil {
				// 服务端可能不发送根证书：此时无法凭指纹校验，拒绝连接。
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

// Enrollment 是节点注册的结果。
type Enrollment struct {
	NodeID   string
	TargetID string
	Cert     tls.Certificate
	CA       *x509.Certificate
}

// Enroll 在节点侧执行注册：本地生成私钥与 CSR，用注册令牌换取证书。
// caFingerprint 来自安装命令，用于在拿到平台 CA 之前校验注册服务。
// opts 追加到 gRPC 连接（例如经出站代理拨号）。
func Enroll(ctx context.Context, address, serverName, caFingerprint, token string, node *tunnelv1.NodeInfo, opts ...grpc.DialOption) (*Enrollment, error) {
	key, csr, err := pki.NewKeyAndCSR(node.GetHostname())
	if err != nil {
		return nil, err
	}
	opts = append([]grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(PinnedTLSConfig(serverName, caFingerprint)))}, opts...)
	// Keep the enrollment hostname intact for custom dialers such as the egress
	// proxy. Without an explicit passthrough target, gRPC resolves the hostname
	// before invoking the dialer; in a cluster where DNS maps allowed platform
	// names to the egress service IP, the proxy then receives its own ClusterIP
	// instead of the configured platform hostname and rejects the connection.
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
