package magpieplugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

var defaultCatalogURLs = []string{
	"https://usemagpie.ai/api/plugins/tagged",
	"https://raw.githubusercontent.com/magpie-community/plugins/dist/tagged.json",
}

const (
	catalogCacheTTL = 15 * time.Minute
	maxCatalogBytes = 8 << 20
)

type CatalogClient struct {
	customURL string
	client    *http.Client

	mu      sync.Mutex
	cached  []domain.MagpiePluginCatalogEntry
	fetched time.Time
}

func NewCatalogClient(customURL string, client *http.Client) *CatalogClient {
	if client == nil {
		client = egress.NewDirectNoLoopbackClient(nil)
	}
	return &CatalogClient{
		customURL: strings.TrimSpace(customURL),
		client:    client,
	}
}

type rawTaggedCatalog struct {
	Version   int              `json:"version"`
	Generated string           `json:"generated"`
	Plugins   []rawTaggedEntry `json:"plugins"`
}

type rawTaggedEntry struct {
	Spec        string `json:"spec"`
	Package     string `json:"package"`
	Repo        string `json:"repo"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Provider    string `json:"provider"`
	Kind        string `json:"kind"`
	Stars       int    `json:"stars"`
	Version     string `json:"version"`
	Website     string `json:"website"`
}

// List 返回 Magpie 社区供应商插件目录（仅筛选供应商插件 kind == ""），远端不可达时回退内置精选清单。
func (c *CatalogClient) List(ctx context.Context, query string) ([]domain.MagpiePluginCatalogEntry, bool) {
	items, remote := c.load(ctx)
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		out := make([]domain.MagpiePluginCatalogEntry, len(items))
		copy(out, items)
		return out, remote
	}
	out := make([]domain.MagpiePluginCatalogEntry, 0, len(items))
	for _, it := range items {
		hay := strings.ToLower(it.Spec + " " + it.Package + " " + it.Name + " " + it.Description + " " + it.Repo + " " + it.ProviderID)
		if strings.Contains(hay, needle) {
			out = append(out, it)
		}
	}
	return out, remote
}

func (c *CatalogClient) load(ctx context.Context) ([]domain.MagpiePluginCatalogEntry, bool) {
	if strings.EqualFold(c.customURL, "off") {
		return curatedFallbackCatalog(), false
	}
	c.mu.Lock()
	if len(c.cached) > 0 && time.Since(c.fetched) < catalogCacheTTL {
		out := c.cached
		c.mu.Unlock()
		return out, true
	}
	c.mu.Unlock()

	urls := defaultCatalogURLs
	if c.customURL != "" {
		urls = append([]string{c.customURL}, urls...)
	}
	for _, u := range urls {
		reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		items, ok := c.fetchURL(reqCtx, u)
		cancel()
		if ok && len(items) > 0 {
			c.mu.Lock()
			c.cached = items
			c.fetched = time.Now()
			c.mu.Unlock()
			return items, true
		}
	}
	return curatedFallbackCatalog(), false
}

func (c *CatalogClient) fetchURL(ctx context.Context, rawURL string) ([]domain.MagpiePluginCatalogEntry, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "opengent-model-gateway/1.0")
	//nolint:gosec // G704: client 为 egress.NewDirectNoLoopbackClient，URL 为默认社区目录或运维配置
	res, err := c.client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxCatalogBytes))
	if err != nil {
		return nil, false
	}
	var parsed rawTaggedCatalog
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Version != 1 || len(parsed.Plugins) == 0 {
		return nil, false
	}
	out := make([]domain.MagpiePluginCatalogEntry, 0, len(parsed.Plugins))
	seen := make(map[string]bool, len(parsed.Plugins))
	for _, p := range parsed.Plugins {
		// Only provider plugins (empty kind in Magpie tagged.json; middleware/agent/page are non-provider plugins).
		if p.Kind != "" {
			continue
		}
		spec, err := domain.ValidateMagpiePluginSpec(p.Spec)
		if err != nil || seen[spec] {
			continue
		}
		seen[spec] = true
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = strings.TrimSpace(p.Package)
		}
		out = append(out, domain.MagpiePluginCatalogEntry{
			Spec:        spec,
			Package:     strings.TrimSpace(p.Package),
			Repo:        strings.TrimSpace(p.Repo),
			Name:        name,
			Description: strings.TrimSpace(p.Description),
			ProviderID:  strings.TrimSpace(p.Provider),
			Stars:       p.Stars,
			Version:     strings.TrimSpace(p.Version),
			Website:     sanitizeHTTPSURL(p.Website),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Stars > out[j].Stars })
	return out, len(out) > 0
}

// sanitizeHTTPSURL rejects non-HTTPS or credential-bearing URLs from third-party catalogs/plugins.
func sanitizeHTTPSURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 1000 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// curatedFallbackCatalog 默认返回空列表（D-095 / D-099 / D-142）：源码不硬编码推荐未经逐供应商授权的社区订阅认证插件；
// 离线或远端目录不可达时，由管理员手动输入经平台白名单审批的插件 spec。
func curatedFallbackCatalog() []domain.MagpiePluginCatalogEntry {
	return []domain.MagpiePluginCatalogEntry{}
}
