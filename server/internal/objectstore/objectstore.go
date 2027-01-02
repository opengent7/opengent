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
	AddressingAuto    = "auto"
	AddressingPath    = "path"
	AddressingVirtual = "virtual"
)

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
	ErrNotFound   = errors.New("object not found")
	ErrOutOfScope = errors.New("object key is outside the access scope")
	ErrInvalidKey = errors.New("invalid object key")
)

type Scope struct {
	prefix string
}

var tenantIDPattern = regexp.MustCompile(`^tnt_[0-9a-z]{26}$`)

func TenantScope(tenantID string) (Scope, error) {
	if !tenantIDPattern.MatchString(tenantID) {
		return Scope{}, fmt.Errorf("%w: tenant id %q", ErrInvalidKey, tenantID)
	}
	return Scope{prefix: "tenants/" + tenantID + "/"}, nil
}

func PlatformScope() Scope { return Scope{prefix: "platform/"} }

var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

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

type ObjectInfo struct {
	Key          string
	Size         int64
	ETag         string
	ContentType  string
	LastModified time.Time
}

type Store struct {
	cli    *minio.Client
	bucket string
	ttl    time.Duration
}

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
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 256
	tr.MaxIdleConnsPerHost = 64
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("objectstore: read ca file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("objectstore: ca file has no PEM certificates")
		}
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	}
	opts.Transport = tr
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

func (s *Store) Delete(ctx context.Context, scope Scope, key string) error {
	if err := scope.check(key); err != nil {
		return err
	}
	if err := s.cli.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return mapErr(key, err)
	}
	return nil
}

func (s Scope) listPrefix(prefix string) (string, error) {
	if s.prefix == "" {
		return "", fmt.Errorf("%w: %s", ErrOutOfScope, prefix)
	}
	if prefix == "" || prefix == s.prefix || prefix+"/" == s.prefix {
		return s.prefix, nil
	}
	trimmed := strings.TrimSuffix(prefix, "/")
	if err := s.check(trimmed); err != nil {
		return "", err
	}
	return trimmed + "/", nil
}

func (s *Store) List(ctx context.Context, scope Scope, prefix string) ([]ObjectInfo, error) {
	listPrefix, err := scope.listPrefix(prefix)
	if err != nil {
		return nil, err
	}
	return s.listByPrefix(ctx, listPrefix, prefix)
}

func (s *Store) ListKeyPrefix(ctx context.Context, scope Scope, keyPrefix string) ([]ObjectInfo, error) {
	if err := scope.check(keyPrefix); err != nil {
		return nil, err
	}
	return s.listByPrefix(ctx, keyPrefix, keyPrefix)
}

func (s *Store) listByPrefix(ctx context.Context, listPrefix, rawPrefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	for obj := range s.cli.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: listPrefix, Recursive: true}) {
		if obj.Err != nil {
			return nil, fmt.Errorf("list %s: %w", rawPrefix, obj.Err)
		}
		out = append(out, ObjectInfo{Key: obj.Key, Size: obj.Size, ETag: obj.ETag, ContentType: obj.ContentType, LastModified: obj.LastModified})
	}
	return out, nil
}

func (s *Store) PresignPut(ctx context.Context, scope Scope, key string) (*url.URL, error) {
	return s.PresignPutFor(ctx, scope, key, s.ttl)
}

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

func (s *Store) PresignGet(ctx context.Context, scope Scope, key string) (*url.URL, error) {
	return s.PresignGetFor(ctx, scope, key, s.ttl)
}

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
