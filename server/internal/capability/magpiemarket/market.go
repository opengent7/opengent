package magpiemarket

import (
	"context"
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

//go:embed bundled/market_servers.json
var bundledServersJSON []byte

//go:embed bundled/market_skills.json
var bundledSkillsJSON []byte

//go:embed bundled/market_claude.json
var bundledPluginsJSON []byte

const (
	KindMCP    = "mcp"
	KindSkill  = "skill"
	KindPlugin = "plugin"

	OriginBundled = "bundled"
	OriginOnline  = "online"

	SourceOffline = "offline"
	SourceOnline  = "online"
	SourceHybrid  = "hybrid"
)

// ParamSpec describes a required or optional env var / header for an MCP server.
type ParamSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required"`
	Secret      bool   `json:"secret"`
	Prefix      string `json:"prefix,omitempty"`
	Default     string `json:"default,omitempty"`
}

// MCPRemoteSpec holds normalized remote MCP metadata from Magpie's market_servers.json.
type MCPRemoteSpec struct {
	URL       string      `json:"url"`
	Transport string      `json:"transport"` // streamable_http | sse
	Headers   []ParamSpec `json:"headers,omitempty"`
}

// MCPStdioSpec holds normalized stdio MCP launch metadata from Magpie's market_servers.json.
type MCPStdioSpec struct {
	RegistryType string      `json:"registry_type"` // npm | pypi
	Package      string      `json:"package"`
	Command      string      `json:"command"`
	Args         []string    `json:"args,omitempty"`
	Env          []ParamSpec `json:"env,omitempty"`
}

// GitSpec points to a GitHub repository / subdir for a Skill or Plugin.
type GitSpec struct {
	URL    string `json:"url"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	Path   string `json:"path,omitempty"`
	Plugin string `json:"plugin,omitempty"`
	Repo   string `json:"repo,omitempty"`
}

// Item is a unified marketplace catalog entry normalized from Magpie's bundled JSONs.
type Item struct {
	ID            string         `json:"id"`
	Kind          string         `json:"kind"` // mcp | skill | plugin
	SuggestedName string         `json:"suggested_name"`
	Title         string         `json:"title"`
	Description   string         `json:"description"`
	Author        string         `json:"author,omitempty"`
	Category      string         `json:"category,omitempty"`
	HomepageURL   string         `json:"homepage_url,omitempty"`
	RepositoryURL string         `json:"repository_url,omitempty"`
	Stars         int            `json:"stars,omitempty"`
	Installs      int            `json:"installs,omitempty"`
	MCPRemote     *MCPRemoteSpec `json:"mcp_remote,omitempty"`
	MCPStdio      *MCPStdioSpec  `json:"mcp_stdio,omitempty"`
	Git           *GitSpec       `json:"git,omitempty"`
	SkillID       string         `json:"skill_id,omitempty"`
	Match         bool           `json:"match,omitempty"`
	Origin        string         `json:"origin,omitempty"` // bundled | online
	addrs         []string
	searchBlob    string
}

type rawServer struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WebsiteURL  string `json:"websiteUrl"`
	Repository  struct {
		URL string `json:"url"`
	} `json:"repository"`
	Stars   int `json:"stars"`
	Remotes []struct {
		Type    string `json:"type"`
		URL     string `json:"url"`
		Headers []struct {
			Name        string `json:"name"`
			Value       string `json:"value"`
			Default     string `json:"default"`
			Description string `json:"description"`
			IsRequired  bool   `json:"isRequired"`
			IsSecret    bool   `json:"isSecret"`
		} `json:"headers"`
	} `json:"remotes"`
	Packages []struct {
		RegistryType string `json:"registryType"`
		Identifier   string `json:"identifier"`
		RuntimeHint  string `json:"runtimeHint"`
		Transport    struct {
			Type string `json:"type"`
		} `json:"transport"`
		EnvironmentVariables []struct {
			Name        string `json:"name"`
			Value       string `json:"value"`
			Default     string `json:"default"`
			Description string `json:"description"`
			IsRequired  bool   `json:"isRequired"`
			IsSecret    bool   `json:"isSecret"`
		} `json:"environmentVariables"`
		RuntimeArguments []rawPkgArg `json:"runtimeArguments"`
		PackageArguments []rawPkgArg `json:"packageArguments"`
	} `json:"packages"`
}

type rawPkgArg struct {
	Type       string `json:"type"`
	Name       string `json:"name"`
	Value      string `json:"value"`
	Default    string `json:"default"`
	IsRequired bool   `json:"isRequired"`
}

type rawSkill struct {
	Source   string `json:"source"`
	SkillID  string `json:"skillId"`
	Name     string `json:"name"`
	Installs int    `json:"installs"`
}

type rawClaudeMarket struct {
	Plugins []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Category    string `json:"category"`
		Homepage    string `json:"homepage"`
		Strict      *bool  `json:"strict"`
		Author      struct {
			Name string `json:"name"`
		} `json:"author"`
		Source json.RawMessage `json:"source"`
	} `json:"plugins"`
}

type rawPluginSource struct {
	Source string `json:"source"`
	URL    string `json:"url"`
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Ref    string `json:"ref"`
	SHA    string `json:"sha"`
}

type catalog struct {
	byKind map[string][]Item
	byID   map[string]Item
}

var (
	catOnce sync.Once
	catInst *catalog

	nonSlugRE       = regexp.MustCompile(`[^a-z0-9-]+`)
	multiDashRE     = regexp.MustCompile(`-{2,}`)
	placeholderRE   = regexp.MustCompile(`\{[^{}]+\}|<[^<>]+>`)
	headerPrefixRE  = regexp.MustCompile(`^([A-Za-z0-9._-]+\s+)\{[^{}]+\}$`)
	validEnvNameRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	validHeaderRE   = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)
	githubRepoRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9_.-]+$`)
)

// SlugifyName converts any upstream Magpie name into a valid OpenGent capability name (^[a-z0-9][a-z0-9-]{0,63}$).
func SlugifyName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.LastIndex(s, "/"); i >= 0 && i+1 < len(s) {
		s = s[i+1:]
	}
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, ".", "-")
	s = nonSlugRE.ReplaceAllString(s, "-")
	s = multiDashRE.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
	}
	if s == "" {
		return "item"
	}
	return s
}

func loadCatalog() *catalog {
	catOnce.Do(func() {
		catInst = buildCatalog()
	})
	return catInst
}

func buildCatalog() *catalog {
	c := &catalog{
		byKind: map[string][]Item{
			KindMCP:    {},
			KindSkill:  {},
			KindPlugin: {},
		},
		byID: map[string]Item{},
	}
	loadServers(c)
	loadSkills(c)
	loadPlugins(c)
	return c
}

func normalizeRawServer(s rawServer, idPrefix, origin string) (Item, bool) {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		return Item{}, false
	}
	var remoteSpec *MCPRemoteSpec
	for _, r := range s.Remotes {
		u := strings.TrimSpace(r.URL)
		if !strings.HasPrefix(u, "https://") || strings.Contains(u, "{") || strings.Contains(u, "#") || len(u) > 512 {
			continue
		}
		transport := "streamable_http"
		if strings.EqualFold(r.Type, "sse") {
			transport = "sse"
		}
		var headers []ParamSpec
		seenH := map[string]bool{}
		for _, h := range r.Headers {
			hn := strings.TrimSpace(h.Name)
			if !validHeaderRE.MatchString(hn) || seenH[strings.ToLower(hn)] {
				continue
			}
			seenH[strings.ToLower(hn)] = true
			prefix := ""
			defVal := strings.TrimSpace(h.Default)
			if m := headerPrefixRE.FindStringSubmatch(strings.TrimSpace(h.Value)); len(m) == 2 {
				prefix = m[1]
			} else if v := strings.TrimSpace(h.Value); v != "" && !placeholderRE.MatchString(v) && defVal == "" {
				defVal = v
			}
			isSecret := h.IsSecret || strings.EqualFold(hn, "authorization") || strings.Contains(strings.ToLower(hn), "key") || strings.Contains(strings.ToLower(hn), "token")
			if isSecret {
				defVal = ""
			}
			headers = append(headers, ParamSpec{
				Name:        hn,
				Description: truncateText(h.Description, 240),
				Required:    h.IsRequired,
				Secret:      isSecret,
				Prefix:      prefix,
				Default:     defVal,
			})
		}
		remoteSpec = &MCPRemoteSpec{URL: u, Transport: transport, Headers: headers}
		break
	}

	var stdioSpec *MCPStdioSpec
	for _, p := range s.Packages {
		rt := strings.ToLower(strings.TrimSpace(p.RegistryType))
		pkg := strings.TrimSpace(p.Identifier)
		if pkg == "" || (rt != "npm" && rt != "pypi") {
			continue
		}
		if p.Transport.Type != "" && !strings.EqualFold(p.Transport.Type, "stdio") {
			continue
		}
		var cmd string
		var args []string
		if rt == "npm" {
			cmd = "npx"
			args = append(args, "-y", pkg)
		} else {
			cmd = "uvx"
			args = append(args, pkg)
		}
		argsValid := true
		for _, a := range p.PackageArguments {
			v := strings.TrimSpace(a.Value)
			if v == "" {
				v = strings.TrimSpace(a.Default)
			}
			if placeholderRE.MatchString(v) {
				v = ""
			}
			if v == "" {
				if a.IsRequired {
					argsValid = false
					break
				}
				continue
			}
			if a.Type == "named" && strings.TrimSpace(a.Name) != "" {
				args = append(args, strings.TrimSpace(a.Name), v)
			} else {
				args = append(args, v)
			}
		}
		if !argsValid {
			continue
		}
		var envs []ParamSpec
		seenE := map[string]bool{}
		for _, e := range p.EnvironmentVariables {
			en := strings.TrimSpace(e.Name)
			if !validEnvNameRE.MatchString(en) || seenE[strings.ToUpper(en)] {
				continue
			}
			seenE[strings.ToUpper(en)] = true
			defVal := strings.TrimSpace(e.Default)
			if v := strings.TrimSpace(e.Value); v != "" && !placeholderRE.MatchString(v) && defVal == "" {
				defVal = v
			}
			isSecret := e.IsSecret || strings.Contains(strings.ToUpper(en), "KEY") || strings.Contains(strings.ToUpper(en), "TOKEN") || strings.Contains(strings.ToUpper(en), "SECRET")
			if isSecret {
				defVal = ""
			}
			envs = append(envs, ParamSpec{
				Name:        en,
				Description: truncateText(e.Description, 240),
				Required:    e.IsRequired,
				Secret:      isSecret,
				Default:     defVal,
			})
		}
		stdioSpec = &MCPStdioSpec{
			RegistryType: rt,
			Package:      pkg,
			Command:      cmd,
			Args:         args,
			Env:          envs,
		}
		break
	}

	if remoteSpec == nil && stdioSpec == nil {
		return Item{}, false
	}
	title := strings.TrimSpace(s.Title)
	if title == "" {
		title = SlugifyName(name)
	}
	id := idPrefix + name
	if idPrefix == "reg:" && strings.TrimSpace(s.Version) != "" {
		id += "@" + strings.TrimSpace(s.Version)
	}
	category := "stdio"
	if remoteSpec != nil && stdioSpec != nil {
		category = "remote+stdio"
	} else if remoteSpec != nil {
		category = "remote"
	}
	var addrInputs []string
	if remoteSpec != nil {
		addrInputs = append(addrInputs, remoteSpec.URL)
	}
	if stdioSpec != nil {
		addrInputs = append(addrInputs, stdioSpec.Package)
	}
	addrInputs = append(addrInputs, s.Repository.URL, s.WebsiteURL)
	item := Item{
		ID:            id,
		Kind:          KindMCP,
		SuggestedName: SlugifyName(name),
		Title:         title,
		Description:   truncateText(s.Description, 480),
		Category:      category,
		HomepageURL:   strings.TrimSpace(s.WebsiteURL),
		RepositoryURL: strings.TrimSpace(s.Repository.URL),
		Stars:         s.Stars,
		MCPRemote:     remoteSpec,
		MCPStdio:      stdioSpec,
		Origin:        origin,
		addrs:         addrsOf(addrInputs...),
	}
	item.searchBlob = strings.ToLower(item.ID + " " + item.SuggestedName + " " + item.Title + " " + item.Description + " " + item.RepositoryURL)
	return item, true
}

func loadServers(c *catalog) {
	var raw []rawServer
	if err := json.Unmarshal(bundledServersJSON, &raw); err != nil {
		return
	}
	for _, s := range raw {
		item, ok := normalizeRawServer(s, KindMCP+":", OriginBundled)
		if !ok {
			continue
		}
		if _, dup := c.byID[item.ID]; dup {
			continue
		}
		c.byKind[KindMCP] = append(c.byKind[KindMCP], item)
		c.byID[item.ID] = item
	}
}

func normalizeRawSkill(s rawSkill, idPrefix, origin string) (Item, bool) {
	repo := strings.TrimSpace(s.Source)
	skillID := strings.TrimSpace(s.SkillID)
	if !githubRepoRefRE.MatchString(repo) || skillID == "" {
		return Item{}, false
	}
	title := strings.TrimSpace(s.Name)
	if title == "" {
		title = skillID
	}
	id := idPrefix + repo + "/" + skillID
	author, _, _ := strings.Cut(repo, "/")
	repoURL := "https://github.com/" + repo + ".git"
	item := Item{
		ID:            id,
		Kind:          KindSkill,
		SuggestedName: SlugifyName(skillID),
		Title:         title,
		Description:   "Skill from github.com/" + repo + " (" + skillID + ")",
		Author:        author,
		Category:      "community",
		HomepageURL:   "https://github.com/" + repo,
		RepositoryURL: "https://github.com/" + repo,
		Installs:      s.Installs,
		SkillID:       skillID,
		Origin:        origin,
		Git: &GitSpec{
			URL:  repoURL,
			Repo: repo,
		},
	}
	item.searchBlob = strings.ToLower(item.ID + " " + item.SuggestedName + " " + item.Title + " " + repo)
	return item, true
}

func loadSkills(c *catalog) {
	var raw []rawSkill
	if err := json.Unmarshal(bundledSkillsJSON, &raw); err != nil {
		return
	}
	for _, s := range raw {
		item, ok := normalizeRawSkill(s, KindSkill+":", OriginBundled)
		if !ok {
			continue
		}
		if _, dup := c.byID[item.ID]; dup {
			continue
		}
		c.byKind[KindSkill] = append(c.byKind[KindSkill], item)
		c.byID[item.ID] = item
	}
}

func loadPlugins(c *catalog) {
	var raw rawClaudeMarket
	if err := json.Unmarshal(bundledPluginsJSON, &raw); err != nil {
		return
	}
	for _, p := range raw.Plugins {
		if p.Strict != nil && !*p.Strict {
			// Skip non-strict entries (e.g. LSP-only stubs) that lack .claude-plugin/plugin.json.
			continue
		}
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		gitSpec := parseClaudePluginSource(p.Source)
		if gitSpec == nil {
			continue
		}
		id := KindPlugin + ":" + name
		if _, dup := c.byID[id]; dup {
			continue
		}
		item := Item{
			ID:            id,
			Kind:          KindPlugin,
			SuggestedName: SlugifyName(name),
			Title:         name,
			Description:   truncateText(p.Description, 480),
			Author:        strings.TrimSpace(p.Author.Name),
			Category:      strings.TrimSpace(p.Category),
			HomepageURL:   strings.TrimSpace(p.Homepage),
			RepositoryURL: strings.TrimSuffix(gitSpec.URL, ".git"),
			Git:           gitSpec,
			Origin:        OriginBundled,
		}
		item.searchBlob = strings.ToLower(item.ID + " " + item.SuggestedName + " " + item.Title + " " + item.Description + " " + item.Author + " " + item.Category)
		c.byKind[KindPlugin] = append(c.byKind[KindPlugin], item)
		c.byID[id] = item
	}
}

func parseClaudePluginSource(raw json.RawMessage) *GitSpec {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	// Relative path inside anthropics/claude-plugins-official
	if strings.HasPrefix(trimmed, "\"") {
		var rel string
		if err := json.Unmarshal(raw, &rel); err != nil {
			return nil
		}
		rel = strings.TrimPrefix(strings.TrimSpace(rel), "./")
		if rel == "" || strings.Contains(rel, "..") {
			return nil
		}
		return &GitSpec{
			URL:  "https://github.com/anthropics/claude-plugins-official.git",
			Path: rel,
			Repo: "anthropics/claude-plugins-official",
		}
	}
	var src rawPluginSource
	if err := json.Unmarshal(raw, &src); err != nil {
		return nil
	}
	u := strings.TrimSpace(src.URL)
	if u == "" && githubRepoRefRE.MatchString(strings.TrimSpace(src.Repo)) {
		u = "https://github.com/" + strings.TrimSpace(src.Repo) + ".git"
	}
	if !strings.HasPrefix(u, "https://") {
		return nil
	}
	subPath := strings.Trim(strings.TrimPrefix(strings.TrimSpace(src.Path), "./"), "/")
	if strings.Contains(subPath, "..") {
		return nil
	}
	// External url/github/git-subdir entries point directly at a standalone plugin repo or subdir;
	// never set Plugin here, because git.go treats Plugin as a .claude-plugin/marketplace.json lookup.
	return &GitSpec{
		URL:    u,
		Ref:    strings.TrimSpace(src.Ref),
		Commit: strings.TrimSpace(src.SHA),
		Path:   subPath,
	}
}

func truncateText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// Get looks up a single marketplace item by its stable ID (e.g. "mcp:...", "skill:...", "plugin:...").
func Get(id string) (Item, bool) {
	item, ok := loadCatalog().byID[strings.TrimSpace(id)]
	return item, ok
}

// SearchResult carries filtered marketplace items together with address-detection prefill
// and online/offline source telemetry.
type SearchResult struct {
	Items    []Item
	Custom   *CustomMCP
	Degraded bool
	Source   string // offline | online | hybrid
}

// Query filters bundled marketplace items by kind, optional category, and query (keyword or address).
func Query(kind, category, q string) []Item {
	return Search(context.Background(), kind, category, q, nil).Items
}

// Search filters bundled items and (when online != nil and q has >=2 runes) merges live upstream
// results from skills.sh / registry.modelcontextprotocol.io, degrading gracefully to offline on error.
func Search(ctx context.Context, kind, category, q string, online *OnlineClient) SearchResult {
	cat := loadCatalog()
	var pool []Item
	if kind != "" {
		pool = cat.byKind[kind]
	} else {
		pool = make([]Item, 0, len(cat.byID))
		for _, k := range []string{KindMCP, KindSkill, KindPlugin} {
			pool = append(pool, cat.byKind[k]...)
		}
	}

	source := SourceOffline
	degraded := false
	rawQ := strings.TrimSpace(q)
	addr := ""
	if kind == KindMCP || kind == "" {
		addr = Address(rawQ)
	}

	var extraOnline []Item
	if online != nil && len([]rune(rawQ)) >= 2 {
		switch kind {
		case KindSkill:
			found, err := online.SearchSkills(ctx, rawQ)
			if err != nil {
				degraded = true
			} else if len(found) > 0 {
				extraOnline = found
				source = SourceHybrid
			}
		case KindMCP:
			found, err := online.SearchMCP(ctx, rawQ)
			if err != nil {
				degraded = true
			} else if len(found) > 0 {
				extraOnline = found
				source = SourceHybrid
			}
		}
	}

	catFilter := strings.ToLower(strings.TrimSpace(category))
	tokens := strings.Fields(strings.ToLower(rawQ))

	type scoredItem struct {
		item  Item
		score int
	}

	var matched []scoredItem
	seenKey := map[string]bool{}
	dedupKey := func(it Item) string {
		switch it.Kind {
		case KindSkill:
			if it.Git != nil && it.Git.Repo != "" && it.SkillID != "" {
				return KindSkill + ":" + strings.ToLower(it.Git.Repo+"/"+it.SkillID)
			}
		case KindMCP:
			if it.MCPRemote != nil && it.MCPRemote.URL != "" {
				return KindMCP + ":remote:" + strings.ToLower(strings.TrimRight(it.MCPRemote.URL, "/"))
			}
			if it.MCPStdio != nil && it.MCPStdio.Package != "" {
				return KindMCP + ":pkg:" + strings.ToLower(it.MCPStdio.RegistryType+":"+it.MCPStdio.Package)
			}
		}
		return it.ID
	}

	addFrom := func(items []Item, isOnline bool) {
		for _, it := range items {
			if catFilter != "" && strings.ToLower(it.Category) != catFilter {
				continue
			}
			dk := dedupKey(it)
			if seenKey[dk] {
				continue
			}
			if addr != "" && it.Kind == KindMCP {
				score := AddrScore(addr, it.addrs)
				if score > 0 {
					it.Match = true
					seenKey[dk] = true
					matched = append(matched, scoredItem{item: it, score: score*1000 + boolInt(!isOnline)})
					continue
				}
				// Fallback to derived address terms (like Magpie) without marking exact Match.
				terms := AddrTerms(addr)
				hit := false
				for _, term := range terms {
					if strings.Contains(it.searchBlob, strings.ToLower(term)) {
						hit = true
						break
					}
				}
				if hit {
					seenKey[dk] = true
					matched = append(matched, scoredItem{item: it, score: 10 + boolInt(!isOnline)})
				}
				continue
			}
			if len(tokens) > 0 && !isOnline {
				ok := true
				for _, tok := range tokens {
					if !strings.Contains(it.searchBlob, tok) {
						ok = false
						break
					}
				}
				if !ok {
					continue
				}
			}
			seenKey[dk] = true
			matched = append(matched, scoredItem{item: it, score: boolInt(!isOnline)})
		}
	}

	addFrom(pool, false)
	if len(extraOnline) > 0 {
		addFrom(extraOnline, true)
	}

	if addr != "" {
		sort.SliceStable(matched, func(i, j int) bool {
			return matched[i].score > matched[j].score
		})
	}

	out := make([]Item, len(matched))
	for i, m := range matched {
		out[i] = m.item
	}
	if source == SourceHybrid && len(extraOnline) > 0 {
		hasBundled := slices.ContainsFunc(out, func(it Item) bool { return it.Origin != OriginOnline })
		if !hasBundled && len(out) > 0 {
			source = SourceOnline
		}
	}

	var custom *CustomMCP
	if (kind == KindMCP || kind == "") && addr != "" {
		custom = CustomAt(rawQ, out)
	}
	return SearchResult{
		Items:    out,
		Custom:   custom,
		Degraded: degraded,
		Source:   source,
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Categories returns the sorted distinct categories for a given kind.
func Categories(kind string) []string {
	pool := loadCatalog().byKind[kind]
	seen := map[string]bool{}
	var out []string
	for _, it := range pool {
		if it.Category != "" && !seen[it.Category] {
			seen[it.Category] = true
			out = append(out, it.Category)
		}
	}
	slices.Sort(out)
	return out
}

// Counts returns total counts per marketplace kind.
func Counts() (mcpCount, skillCount, pluginCount int) {
	c := loadCatalog()
	return len(c.byKind[KindMCP]), len(c.byKind[KindSkill]), len(c.byKind[KindPlugin])
}
