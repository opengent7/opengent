package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var inlineScript = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)

// 提取首屏内联脚本的 SHA-256 CSP 哈希，避免给 script-src 加 'unsafe-inline'。
func inlineScriptHashes(html []byte) []string {
	var out []string
	for _, m := range inlineScript.FindAllSubmatch(html, -1) {
		if regexp.MustCompile(`(?i)\bsrc\s*=`).Match(m[1]) {
			continue
		}
		sum := sha256.Sum256(m[2])
		out = append(out, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	return out
}

func instanceSources(scheme, envDomain string, port int) []string {
	if envDomain == "" {
		return nil
	}
	if scheme == "" {
		scheme = "https"
	}
	host := "*" + envDomain
	if port > 0 && (scheme != "https" || port != 443) && (scheme != "http" || port != 80) {
		host += ":" + strconv.Itoa(port)
	}
	ws := "wss"
	if scheme == "http" {
		ws = "ws"
	}
	return []string{scheme + "://" + host, ws + "://" + host}
}

// 终端 Wasm 需 'wasm-unsafe-eval'（不放行 JS eval），连接与内嵌仅限实例域名。
func userWebCSP(scriptHashes, instances []string) string {
	join := func(parts ...string) string { return strings.Join(strings.Fields(strings.Join(parts, " ")), " ") }
	inst := strings.Join(instances, " ")
	var instHTTP []string
	for _, s := range instances {
		if strings.HasPrefix(s, "http") {
			instHTTP = append(instHTTP, s)
		}
	}
	return strings.Join([]string{
		"default-src 'self'",
		join("script-src 'self'", strings.Join(scriptHashes, " "), "'wasm-unsafe-eval'"),
		"style-src 'self' 'unsafe-inline'",
		join("img-src 'self' data: blob:", strings.Join(instHTTP, " ")),
		"font-src 'self' data:",
		join("connect-src 'self'", inst),
		join("frame-src", fallback(strings.Join(instHTTP, " "), "'none'")),
		"worker-src 'self' blob:",
		"media-src 'self' data: blob:",
		"manifest-src 'self'",
		"frame-ancestors 'none'",
		"base-uri 'self'",
		"object-src 'none'",
	}, "; ")
}

func fallback(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (o Options) userWeb() (http.Handler, error) {
	html, err := os.ReadFile(filepath.Join(o.WebRoot, "index.html"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read user web index: %w", err)
	}
	csp := userWebCSP(inlineScriptHashes(html), instanceSources(o.EnvScheme, o.EnvDomain, o.EnvPort))
	next := spa(http.Dir(o.WebRoot))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		next.ServeHTTP(w, r)
	}), nil
}
