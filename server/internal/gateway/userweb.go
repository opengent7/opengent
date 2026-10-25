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

// inlineScript 匹配没有 src 的 <script> 元素的内容。
var inlineScript = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)

// inlineScriptHashes 返回 index.html 中内联脚本的 CSP 哈希（'sha256-…'）。用户 Web 的首屏主题脚本是内联的，
// 用哈希放行它们，而不是给 script-src 加 'unsafe-inline'。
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

// instanceSources 返回实例地址的 CSP 来源（http(s) 与对应的 ws(s)），例如 https://*.env.example.com。
func instanceSources(scheme, envDomain string, port int) []string {
	if envDomain == "" {
		return nil
	}
	if scheme == "" {
		scheme = "https"
	}
	host := "*" + envDomain // envDomain 以 "." 开头
	if port > 0 && (scheme != "https" || port != 443) && (scheme != "http" || port != 80) {
		host += ":" + strconv.Itoa(port)
	}
	ws := "wss"
	if scheme == "http" {
		ws = "ws"
	}
	return []string{scheme + "://" + host, ws + "://" + host}
}

// userWebCSP 是用户 Web（T3 改造版客户端，M3 P2）的 CSP。与平台其他响应的 `default-src 'self'` 相比只放宽必须的部分：
// 首屏内联脚本按哈希放行；终端以 WebAssembly 运行，需要 'wasm-unsafe-eval'（只允许编译 Wasm，不允许 eval 脚本）；
// 样式允许内联（运行时注入的样式）；图片、字体与 Worker 允许 data: / blob:；
// 连接与内嵌页面只允许实例地址（经 Gateway 访问实例，PRD §7.3）。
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

// userWeb 返回用户 Web 的处理器与它的 CSP；web root 中没有 index.html 时返回 nil（按未配置处理）。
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
