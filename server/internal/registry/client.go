package registry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client 是平台仓库的最小 HTTP 客户端（回收任务删除 manifest）。BaseURL 是控制面访问仓库的内部地址
// （例如 http://image-registry:5000），令牌由调用方按单个仓库签发。
type Client struct {
	BaseURL *url.URL
	HTTP    *http.Client
}

// NewClient 创建 Client；HTTP 为 nil 时使用 30 秒超时的默认客户端。
func NewClient(base *url.URL, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{BaseURL: base, HTTP: hc}
}

// DeleteManifest 删除 repo 中按 digest 引用的 manifest；已不存在视为成功（幂等）。blob 由仓库的 garbage-collect 回收。
func (c *Client) DeleteManifest(ctx context.Context, repo, digest, token string) error {
	if !strings.HasPrefix(digest, "sha256:") {
		return fmt.Errorf("invalid digest %q", digest)
	}
	u := c.BaseURL.JoinPath("v2", repo, "manifests", digest)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("delete manifest %s@%s: %w", repo, digest, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusAccepted, http.StatusOK, http.StatusNotFound:
		return nil
	default:
		return fmt.Errorf("delete manifest %s@%s: registry returned %s", repo, digest, resp.Status)
	}
}
