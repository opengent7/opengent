package magpiemarket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultSkillsShBaseURL    = "https://skills.sh"
	defaultMCPRegistryBaseURL = "https://registry.modelcontextprotocol.io"
	maxOnlineResponseBytes    = 4 << 20
	onlineCacheTTL            = 10 * time.Minute
	onlineCacheMaxEntries     = 256
	onlineSearchTimeout       = 8 * time.Second
)

var (
	onlineSkillIDRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	onlineMCPNameRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	onlineMCPVersionRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	ErrInvalidOnlineItem = errors.New("invalid online marketplace item id")
)

type cacheEntry struct {
	items     []Item
	expiresAt time.Time
}

// OnlineClient queries hardcoded upstream registries (skills.sh and registry.modelcontextprotocol.io)
// with an SSRF-safe HTTP client, strict response size cap, and tenant-agnostic in-memory cache.
type OnlineClient struct {
	httpClient     *http.Client
	skillsShURL    string
	mcpRegistryURL string
	mu             sync.Mutex
	cache          map[string]cacheEntry
	cacheOrder     []string
	now            func() time.Time
}

// NewOnlineClient builds an online marketplace client using the supplied SSRF-safe HTTP client.
func NewOnlineClient(httpClient *http.Client) *OnlineClient {
	return &OnlineClient{
		httpClient:     httpClient,
		skillsShURL:    defaultSkillsShBaseURL,
		mcpRegistryURL: defaultMCPRegistryBaseURL,
		cache:          map[string]cacheEntry{},
		now:            time.Now,
	}
}

// newOnlineClientForTest allows unit tests to point at local httptest servers without exposing configurable URLs in production.
func newOnlineClientForTest(httpClient *http.Client, skillsShURL, mcpRegistryURL string) *OnlineClient {
	c := NewOnlineClient(httpClient)
	if skillsShURL != "" {
		c.skillsShURL = strings.TrimRight(skillsShURL, "/")
	}
	if mcpRegistryURL != "" {
		c.mcpRegistryURL = strings.TrimRight(mcpRegistryURL, "/")
	}
	return c
}

func (c *OnlineClient) removeOrderKeyLocked(key string) {
	for i, k := range c.cacheOrder {
		if k == key {
			c.cacheOrder = append(c.cacheOrder[:i], c.cacheOrder[i+1:]...)
			return
		}
	}
}

func (c *OnlineClient) sweepExpiredLocked(now time.Time) {
	n := 0
	for _, k := range c.cacheOrder {
		if ent, ok := c.cache[k]; ok && !now.After(ent.expiresAt) {
			c.cacheOrder[n] = k
			n++
			continue
		}
		delete(c.cache, k)
	}
	clear(c.cacheOrder[n:])
	c.cacheOrder = c.cacheOrder[:n]
}

func (c *OnlineClient) cacheGet(key string) ([]Item, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.cache[key]
	if !ok {
		return nil, false
	}
	if c.now().After(ent.expiresAt) {
		delete(c.cache, key)
		c.removeOrderKeyLocked(key)
		return nil, false
	}
	return ent.items, true
}

func (c *OnlineClient) cacheSet(key string, items []Item) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, exists := c.cache[key]; exists {
		c.removeOrderKeyLocked(key)
	} else if len(c.cache) >= onlineCacheMaxEntries {
		c.sweepExpiredLocked(now)
		for len(c.cache) >= onlineCacheMaxEntries && len(c.cacheOrder) > 0 {
			oldest := c.cacheOrder[0]
			c.cacheOrder = c.cacheOrder[1:]
			delete(c.cache, oldest)
		}
	}
	c.cacheOrder = append(c.cacheOrder, key)
	c.cache[key] = cacheEntry{items: items, expiresAt: now.Add(onlineCacheTTL)}
}

func (c *OnlineClient) getJSON(ctx context.Context, rawURL string, out any) error {
	if c == nil || c.httpClient == nil {
		return errors.New("online marketplace http client is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OpenGent-Marketplace/1.0")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOnlineResponseBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxOnlineResponseBytes {
		return errors.New("upstream response exceeded 4 MiB limit")
	}
	return json.Unmarshal(data, out)
}

// SearchSkills queries skills.sh for query q (minimum 2 characters).
func (c *OnlineClient) SearchSkills(ctx context.Context, q string) ([]Item, error) {
	q = strings.TrimSpace(q)
	if len([]rune(q)) < 2 {
		return nil, nil
	}
	key := "skills:" + strings.ToLower(q)
	if cached, ok := c.cacheGet(key); ok {
		return cached, nil
	}
	searchCtx, cancel := context.WithTimeout(ctx, onlineSearchTimeout)
	defer cancel()
	u := c.skillsShURL + "/api/search?" + url.Values{"q": {q}, "limit": {"100"}}.Encode()
	var body struct {
		Skills []rawSkill `json:"skills"`
	}
	if err := c.getJSON(searchCtx, u, &body); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]Item, 0, len(body.Skills))
	for _, s := range body.Skills {
		it, ok := normalizeRawSkill(s, "sk:", OriginOnline)
		if !ok || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		out = append(out, it)
	}
	c.cacheSet(key, out)
	return out, nil
}

type registryServerEnvelope struct {
	Server rawServer `json:"server"`
	Meta   struct {
		Official struct {
			IsLatest bool `json:"isLatest"`
		} `json:"io.modelcontextprotocol.registry/official"`
	} `json:"_meta"`
}

type registryServerList struct {
	Servers []json.RawMessage `json:"servers"`
}

func decodeRegistryServer(raw json.RawMessage) (rawServer, bool, bool) {
	var env registryServerEnvelope
	if err := json.Unmarshal(raw, &env); err == nil && strings.TrimSpace(env.Server.Name) != "" {
		return env.Server, env.Meta.Official.IsLatest, true
	}
	var direct rawServer
	if err := json.Unmarshal(raw, &direct); err == nil && strings.TrimSpace(direct.Name) != "" {
		return direct, false, true
	}
	return rawServer{}, false, false
}

// SearchMCP queries registry.modelcontextprotocol.io for keyword or address terms.
func (c *OnlineClient) SearchMCP(ctx context.Context, q string) ([]Item, error) {
	q = strings.TrimSpace(q)
	if len([]rune(q)) < 2 {
		return nil, nil
	}
	key := "mcp:" + strings.ToLower(q)
	if cached, ok := c.cacheGet(key); ok {
		return cached, nil
	}
	// Cap total fan-out across derived address terms so multi-term queries never stall linearly.
	searchCtx, cancel := context.WithTimeout(ctx, onlineSearchTimeout)
	defer cancel()

	terms := []string{q}
	if addr := Address(q); addr != "" {
		if derived := AddrTerms(addr); len(derived) > 0 {
			terms = derived
		}
	}
	seenIdx := map[string]int{}
	seenLatest := map[string]bool{}
	var out []Item
	var lastErr error
	succeeded := false
	for _, term := range terms {
		u := c.mcpRegistryURL + "/v0.1/servers?" + url.Values{"search": {term}, "limit": {"50"}}.Encode()
		var body registryServerList
		if err := c.getJSON(searchCtx, u, &body); err != nil {
			lastErr = err
			continue
		}
		succeeded = true
		for _, raw := range body.Servers {
			rs, isLatest, ok := decodeRegistryServer(raw)
			if !ok {
				continue
			}
			it, ok := normalizeRawServer(rs, "reg:", OriginOnline)
			if !ok {
				continue
			}
			if idx, exists := seenIdx[it.ID]; exists {
				if isLatest && !seenLatest[it.ID] {
					out[idx] = it
					seenLatest[it.ID] = true
				}
				continue
			}
			seenIdx[it.ID] = len(out)
			seenLatest[it.ID] = isLatest
			out = append(out, it)
		}
	}
	if !succeeded && lastErr != nil {
		return nil, lastErr
	}
	// Do not cache partial results when some derived address terms failed/timed out.
	if lastErr == nil {
		c.cacheSet(key, out)
	}
	return out, nil
}

// IsOnlineID reports whether an ID refers to a dynamically searched online marketplace entry.
func IsOnlineID(id string) bool {
	id = strings.TrimSpace(id)
	return strings.HasPrefix(id, "sk:") || strings.HasPrefix(id, "reg:")
}

// Resolve resolves an online marketplace ID (`sk:<owner>/<repo>/<skillId>` or `reg:<name>[@<version>]`)
// strictly on the server side without trusting any client-supplied URLs or commands.
func (c *OnlineClient) Resolve(ctx context.Context, id string) (Item, error) {
	id = strings.TrimSpace(id)
	if rest, ok := strings.CutPrefix(id, "sk:"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) != 3 {
			return Item{}, fmt.Errorf("%w: skill id must be sk:<owner>/<repo>/<skillId>", ErrInvalidOnlineItem)
		}
		repo := parts[0] + "/" + parts[1]
		skillID := parts[2]
		if !githubRepoRefRE.MatchString(repo) || !onlineSkillIDRE.MatchString(skillID) ||
			strings.Contains(repo, "..") || strings.Contains(skillID, "..") {
			return Item{}, fmt.Errorf("%w: invalid github repository or skill identifier", ErrInvalidOnlineItem)
		}
		it, ok := normalizeRawSkill(rawSkill{
			Source:  repo,
			SkillID: skillID,
			Name:    skillID,
		}, "sk:", OriginOnline)
		if !ok {
			return Item{}, ErrInvalidOnlineItem
		}
		return it, nil
	}

	if rest, ok := strings.CutPrefix(id, "reg:"); ok {
		serverName := rest
		version := ""
		if idx := strings.LastIndex(rest, "@"); idx > 0 {
			serverName = rest[:idx]
			version = rest[idx+1:]
		}
		if !onlineMCPNameRE.MatchString(serverName) || strings.Contains(serverName, "..") {
			return Item{}, fmt.Errorf("%w: invalid registry server name", ErrInvalidOnlineItem)
		}
		if version != "" && (!onlineMCPVersionRE.MatchString(version) || strings.Contains(version, "..")) {
			return Item{}, fmt.Errorf("%w: invalid registry server version", ErrInvalidOnlineItem)
		}
		resolveCtx, cancel := context.WithTimeout(ctx, onlineSearchTimeout)
		defer cancel()
		u := c.mcpRegistryURL + "/v0.1/servers?" + url.Values{"search": {serverName}, "limit": {"50"}}.Encode()
		var body registryServerList
		if err := c.getJSON(resolveCtx, u, &body); err != nil {
			return Item{}, err
		}
		var fallback *Item
		for _, raw := range body.Servers {
			rs, isLatest, ok := decodeRegistryServer(raw)
			if !ok {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(rs.Name), serverName) {
				continue
			}
			if version != "" && strings.TrimSpace(rs.Version) != version {
				continue
			}
			it, ok := normalizeRawServer(rs, "reg:", OriginOnline)
			if !ok {
				continue
			}
			if version != "" || isLatest {
				return it, nil
			}
			if fallback == nil {
				cp := it
				fallback = &cp
			}
		}
		if fallback != nil {
			return *fallback, nil
		}
		return Item{}, fmt.Errorf("%w: server %q not found in official MCP registry", ErrInvalidOnlineItem, serverName)
	}

	return Item{}, ErrInvalidOnlineItem
}
