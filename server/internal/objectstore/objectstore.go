// Package objectstore 是 S3 协议的对象存储（需求文档 §5.3.7；M2 S1，D-047）。只使用通用 S3 操作（单对象读写、流式分片
// 上传、删除、列举、预签名 URL），兼容 AWS S3、MinIO、阿里云 OSS、腾讯云 COS、Cloudflare R2 等服务。
//
// 每次访问都带作用域：租户作用域只能访问 tenants/<租户 ID>/ 下的对象，平台作用域只能访问 platform/ 下的对象（桌面安装包
// 等），跨作用域的键一律拒绝。快照在实例侧加密后才上传（D-017），这里只搬运密文。
package objectstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const (
	// AddressingAuto 让 S3 客户端按端点选择寻址方式。
	AddressingAuto = "auto"
	// AddressingPath 把桶名放在 URL 路径中，适用于 MinIO 等兼容服务。
	AddressingPath = "path"
	// AddressingVirtual 把桶名放在主机名中，要求端点支持桶子域名。
	AddressingVirtual = "virtual"
)

// Config 是连接配置（由 app 从 config.ObjectStore 转换）。
type Config struct {
	Endpoint        string
	Secure          bool
	Region          string
	Bucket          string
	AccessKey       string
	SecretKey       string
	AddressingStyle string
	CAFile          string
	PresignTTL      time.Duration
}

var (
	// ErrNotFound 表示对象不存在。
	ErrNotFound = errors.New("object not found")
	// ErrOutOfScope 表示键不在访问作用域内（例如跨租户）。
	ErrOutOfScope = errors.New("object key is outside the access scope")
	// ErrInvalidKey 表示键的格式不合法。
	ErrInvalidKey = errors.New("invalid object key")
)

// Scope 是一次访问的作用域。
type Scope struct {
	prefix string
}

var tenantIDPattern = regexp.MustCompile(`^tnt_[0-9a-z]{26}$`)

// TenantScope 返回租户作用域；租户 ID 必须是合法的 tnt_ ID。
func TenantScope(tenantID string) (Scope, error) {
	if !tenantIDPattern.MatchString(tenantID) {
		return Scope{}, fmt.Errorf("%w: tenant id %q", ErrInvalidKey, tenantID)
	}
	return Scope{prefix: "tenants/" + tenantID + "/"}, nil
}

// PlatformScope 返回平台作用域（platform/ 前缀）。
func PlatformScope() Scope { return Scope{prefix: "platform/"} }

var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Key 在作用域下拼出对象键；每一段只允许字母、数字与 . _ -（不以符号开头），因此不会出现 ..、空段或绝对路径。
func (s Scope) Key(segments ...string) (string, error) {
	if s.prefix == "" {
		return "", fmt.Errorf("%w: empty scope", ErrInvalidKey)
	}
	if len(segments) == 0 {
		return "", fmt.Errorf("%w: no path segments", ErrInvalidKey)
	}
	for _, seg := range segments {
		if !segmentPattern.MatchString(seg) {
			return "", fmt.Errorf("%w: segment %q", ErrInvalidKey, seg)
		}
	}
	return s.prefix + strings.Join(segments, "/"), nil
}

// check 确认键属于作用域，且没有可绕过前缀的写法。
func (s Scope) check(key string) error {
	if s.prefix == "" || !strings.HasPrefix(key, s.prefix) || len(key) == len(s.prefix) {
		return fmt.Errorf("%w: %s", ErrOutOfScope, key)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(key, s.prefix), "/") {
		if !segmentPattern.MatchString(seg) {
			return fmt.Errorf("%w: %s", ErrInvalidKey, key)
		}
	}
	return nil
}

// ObjectInfo 是对象的元数据。
type ObjectInfo struct {
	Key          string
	Size         int64
	ETag         string
	ContentType  string
	LastModified time.Time
}

// Store 访问一个桶。
type Store struct {
	cli    *minio.Client
	bucket string
	ttl    time.Duration
}

// New 创建 Store（不访问网络）。
func New(cfg Config) (*Store, error) {
	if cfg.Endpoint == "" || cfg.Bucket == "" {
		return nil, errors.New("objectstore: endpoint and bucket are required")
	}
	lookup := minio.BucketLookupAuto
	switch cfg.AddressingStyle {
	case "", AddressingAuto:
	case AddressingPath:
		lookup = minio.BucketLookupPath
	case AddressingVirtual:
		lookup = minio.BucketLookupDNS
	default:
		return nil, fmt.Errorf("objectstore: unknown addressing style %q", cfg.AddressingStyle)
	}
	opts := &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       cfg.Secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
	}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("objectstore: read ca file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("objectstore: ca file has no PEM certificates")
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
		opts.Transport = tr
	}
	cli, err := minio.New(cfg.Endpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("objectstore: %w", err)
	}
	ttl := cfg.PresignTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &Store{cli: cli, bucket: cfg.Bucket, ttl: ttl}, nil
}

// EnsureBucket 在桶不存在时创建它（本地开发与测试用；生产环境的桶由运维预先创建）。
func (s *Store) EnsureBucket(ctx context.Context) error {
	ok, err := s.cli.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("check bucket %s: %w", s.bucket, err)
	}
	if ok {
		return nil
	}
	if err := s.cli.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("create bucket %s: %w", s.bucket, err)
	}
	return nil
}

// Put 写入对象。size 未知时传 -1，SDK 以分片上传流式写入。
func (s *Store) Put(ctx context.Context, scope Scope, key string, r io.Reader, size int64, contentType string) (ObjectInfo, error) {
	if err := scope.check(key); err != nil {
		return ObjectInfo{}, err
	}
	info, err := s.cli.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("put %s: %w", key, err)
	}
	return ObjectInfo{Key: key, Size: info.Size, ETag: info.ETag, ContentType: contentType, LastModified: info.LastModified}, nil
}

// Get 读取对象；调用方关闭返回的 Reader。
func (s *Store) Get(ctx context.Context, scope Scope, key string) (io.ReadCloser, ObjectInfo, error) {
	info, err := s.Stat(ctx, scope, key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	obj, err := s.cli.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, ObjectInfo{}, mapErr(key, err)
	}
	return obj, info, nil
}

// Stat 读取对象元数据。
func (s *Store) Stat(ctx context.Context, scope Scope, key string) (ObjectInfo, error) {
	if err := scope.check(key); err != nil {
		return ObjectInfo{}, err
	}
	st, err := s.cli.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return ObjectInfo{}, mapErr(key, err)
	}
	return ObjectInfo{Key: key, Size: st.Size, ETag: st.ETag, ContentType: st.ContentType, LastModified: st.LastModified}, nil
}

// Delete 删除对象；对象不存在时不报错（删除是幂等的）。
func (s *Store) Delete(ctx context.Context, scope Scope, key string) error {
	if err := scope.check(key); err != nil {
		return err
	}
	if err := s.cli.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return mapErr(key, err)
	}
	return nil
}

// List 列出 prefix 下的对象（prefix 必须在作用域内，例如某个实例的快照目录）。
func (s *Store) List(ctx context.Context, scope Scope, prefix string) ([]ObjectInfo, error) {
	if err := scope.check(strings.TrimSuffix(prefix, "/")); err != nil {
		return nil, err
	}
	var out []ObjectInfo
	for obj := range s.cli.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: strings.TrimSuffix(prefix, "/") + "/", Recursive: true}) {
		if obj.Err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, obj.Err)
		}
		out = append(out, ObjectInfo{Key: obj.Key, Size: obj.Size, ETag: obj.ETag, ContentType: obj.ContentType, LastModified: obj.LastModified})
	}
	return out, nil
}

// PresignPut 返回单个对象的预签名上传 URL（PUT），有效期为配置的 PresignTTL。Runtime Agent 用它直接上传快照密文，
// 数据不经控制面中转（D-047）。URL 带签名，不能写入日志。
func (s *Store) PresignPut(ctx context.Context, scope Scope, key string) (*url.URL, error) {
	return s.PresignPutFor(ctx, scope, key, s.ttl)
}

// PresignPutFor 与 PresignPut 相同，有效期为 ttl（例如快照上传覆盖整个任务时长）。
func (s *Store) PresignPutFor(ctx context.Context, scope Scope, key string, ttl time.Duration) (*url.URL, error) {
	if err := scope.check(key); err != nil {
		return nil, err
	}
	u, err := s.cli.PresignedPutObject(ctx, s.bucket, key, ttl)
	if err != nil {
		return nil, fmt.Errorf("presign put %s: %w", key, err)
	}
	return u, nil
}

// PresignGet 返回单个对象的预签名下载 URL（GET）。
func (s *Store) PresignGet(ctx context.Context, scope Scope, key string) (*url.URL, error) {
	return s.PresignGetFor(ctx, scope, key, s.ttl)
}

// PresignGetFor 与 PresignGet 相同，有效期为 ttl。
func (s *Store) PresignGetFor(ctx context.Context, scope Scope, key string, ttl time.Duration) (*url.URL, error) {
	if err := scope.check(key); err != nil {
		return nil, err
	}
	u, err := s.cli.PresignedGetObject(ctx, s.bucket, key, ttl, nil)
	if err != nil {
		return nil, fmt.Errorf("presign get %s: %w", key, err)
	}
	return u, nil
}

func mapErr(key string, err error) error {
	if resp := minio.ToErrorResponse(err); resp.Code == "NoSuchKey" || resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return fmt.Errorf("object %s: %w", key, err)
}
