package registry

import (
	"bytes"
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

// manifestAccept 是读取 manifest 时接受的媒体类型（OCI 与 Docker v2）。
var manifestAccept = strings.Join([]string{
	"application/vnd.oci.image.manifest.v1+json", "application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json", "application/vnd.docker.distribution.manifest.list.v2+json",
}, ", ")

// maxManifest 是 manifest 的大小上限。
const maxManifest = 4 << 20

// TagManifest 把 repo 中按 digest 引用的 manifest 再打一个标签（读取原文后按相同媒体类型写到标签上；幂等）。令牌需要
// 该仓库的 pull 与 push。
func (c *Client) TagManifest(ctx context.Context, repo, digest, tag, token string) error {
	if !strings.HasPrefix(digest, "sha256:") {
		return fmt.Errorf("invalid digest %q", digest)
	}
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL.JoinPath("v2", repo, "manifests", digest).String(), nil)
	if err != nil {
		return err
	}
	get.Header.Set("Authorization", "Bearer "+token)
	get.Header.Set("Accept", manifestAccept)
	resp, err := c.HTTP.Do(get)
	if err != nil {
		return fmt.Errorf("get manifest %s@%s: %w", repo, digest, err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("read registry manifest: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("get manifest %s@%s: registry returned %s", repo, digest, resp.Status)
	}
	if len(body) > maxManifest {
		return fmt.Errorf("registry manifest exceeds %d bytes", maxManifest)
	}
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL.JoinPath("v2", repo, "manifests", tag).String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	put.Header.Set("Authorization", "Bearer "+token)
	put.Header.Set("Content-Type", resp.Header.Get("Content-Type"))
	presp, err := c.HTTP.Do(put)
	if err != nil {
		return fmt.Errorf("tag manifest %s:%s: %w", repo, tag, err)
	}
	defer func() { _ = presp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(presp.Body, 64<<10))
	if presp.StatusCode != http.StatusCreated && presp.StatusCode != http.StatusOK {
		return fmt.Errorf("tag manifest %s:%s: registry returned %s", repo, tag, presp.Status)
	}
	return nil
}
