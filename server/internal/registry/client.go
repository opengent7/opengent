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

type Client struct {
	BaseURL *url.URL
	HTTP    *http.Client
}

func NewClient(base *url.URL, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{BaseURL: base, HTTP: hc}
}

// 幂等（不存在视为成功）；blob 由仓库 GC 回收。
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

var manifestAccept = strings.Join([]string{
	"application/vnd.oci.image.manifest.v1+json", "application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json", "application/vnd.docker.distribution.manifest.list.v2+json",
}, ", ")

const maxManifest = 4 << 20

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
