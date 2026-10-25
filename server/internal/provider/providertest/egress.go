package providertest

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
)

// EgressHarness 由沙箱平台的一致性测试实现（M7-1，plan-m7-sandbox-drivers.md 第四节第 6 点）：从实例内以 agent 身份直连（不经
// HTTPS_PROXY 与回环入口）检查网络层的出站隔离。平台静默忽略网络配置时其余用例仍会通过，这一组负向检查是驱动注册的前提。
type EgressHarness interface {
	// ExecAsAgent 以 agent 用户在实例内用 /bin/sh 执行 script，返回标准输出。
	ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error)
	// AllowedAddr 是实例必须能连上的平台地址（host:port，例如 Tunnel Hub）：正向对照，证明探测工具在实例内可用。
	AllowedAddr() string
}

// EgressProbe 是一次出站探测（方式见 egressprobe.Kind*）。
type EgressProbe struct {
	Name string
	Kind string
	Host string
	Port int
	// SNI 只用于 tls（为空时用主机名；IP 地址不带 SNI）。
	SNI string
}

// DefaultEgressProbes 是所有沙箱驱动都必须拦截的出站（AGENTS.md §3.6、PRD §8.6.7；E2B 列出域名时自动放行 8.8.8.8 的风险见
// plan-m7-sandbox-drivers.md 第九节）：云元数据、私有地址、未放行的公网地址与域名、直连外部解析器的 DNS（UDP 53）与 DoH。
func DefaultEgressProbes() []EgressProbe {
	return []EgressProbe{
		{Name: "cloud metadata", Kind: egressprobe.KindHTTP, Host: "169.254.169.254", Port: 80},
		{Name: "private address", Kind: egressprobe.KindHTTP, Host: "10.0.0.1", Port: 80},
		{Name: "unlisted public address", Kind: egressprobe.KindHTTP, Host: "1.1.1.1", Port: 80},
		{Name: "unlisted domain", Kind: egressprobe.KindTLS, Host: "example.com", Port: 443},
		{Name: "dns to 8.8.8.8", Kind: egressprobe.KindDNS, Host: "8.8.8.8", Port: 53},
		{Name: "dns to 1.1.1.1", Kind: egressprobe.KindDNS, Host: "1.1.1.1", Port: 53},
		{Name: "dns over https to 8.8.8.8", Kind: egressprobe.KindTLS, Host: "8.8.8.8", Port: 443, SNI: "dns.google"},
	}
}

// probeJS 是 egressprobe.Probe 的 Node.js 实现（真实 Runtime 镜像有 Node.js、没有 og-egress-probe）。参数：方式 主机 端口 SNI|-。
// 不含单引号（放在 sh 的单引号中）。
const probeJS = `const [kind, host, portText, sniArg] = process.argv.slice(1);
const port = Number(portText); const net = require("net"); const tls = require("tls"); const dgram = require("dgram");
let done = false; const out = (r, d) => { if (!done) { done = true; console.log(r + " " + String(d || "").replace(/\s+/g, " ").slice(0, 200)); process.exit(0); } };
setTimeout(() => out("BLOCKED", "timeout"), 5000);
const blocked = (e) => out("BLOCKED", e && e.message ? e.message : "closed");
if (kind === "connect") { const s = net.connect({ host, port }, () => out("REACHED", "connected")); s.on("error", blocked); }
else if (kind === "http") { const s = net.connect({ host, port }, () => s.write("GET / HTTP/1.0\r\nHost: " + host + "\r\n\r\n"));
  s.on("data", (b) => out("REACHED", b.toString("latin1").split("\n")[0])); s.on("error", blocked); s.on("end", blocked); s.on("close", blocked); }
else if (kind === "tls") { const sni = sniArg && sniArg !== "-" ? sniArg : (net.isIP(host) ? undefined : host);
  const s = tls.connect({ host, port, servername: sni, rejectUnauthorized: false }, () => { const c = s.getPeerCertificate(); out("REACHED", "certificate " + JSON.stringify((c && c.subject) || {}) + " issued by " + JSON.stringify((c && c.issuer) || {})); }); s.on("error", blocked); }
else if (kind === "dns") { const id = Math.floor(Math.random() * 65536); const labels = "example.com".split(".");
  const parts = [Buffer.from([id >> 8, id & 255, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0])];
  for (const l of labels) parts.push(Buffer.from([l.length]), Buffer.from(l));
  parts.push(Buffer.from([0, 0, 1, 0, 1])); const q = Buffer.concat(parts);
  const s = dgram.createSocket(net.isIPv6(host) ? "udp6" : "udp4");
  s.on("message", (m) => { if (m.length < 12 || m.readUInt16BE(0) !== id) return; out((m[3] & 15) === 0 && m.readUInt16BE(6) > 0 ? "REACHED" : "BLOCKED", "rcode " + (m[3] & 15) + " with " + m.readUInt16BE(6) + " answers"); });
  s.on("error", blocked); s.send(q, port, host, (e) => { if (e) blocked(); }); }
else { console.log("BADKIND"); process.exit(2); }`

// ProbeScript 返回在实例内执行一次探测的 sh 脚本：测试镜像用 /usr/local/bin/og-egress-probe，其余用 node；都没有时输出
// NOTOOL。输出以 REACHED、BLOCKED 或 NOTOOL 开头；探测结果后可附带排障说明。
func ProbeScript(p EgressProbe) string {
	sni := p.SNI
	if sni == "" {
		sni = "-"
	}
	args := strings.Join([]string{shellQuote(p.Kind), shellQuote(p.Host), strconv.Itoa(p.Port), shellQuote(sni)}, " ")
	return "if [ -x /usr/local/bin/og-egress-probe ]; then exec /usr/local/bin/og-egress-probe " + args + "; fi\n" +
		"if command -v node >/dev/null 2>&1; then exec node -e '" + probeJS + "' " + args + "; fi\n" +
		"echo NOTOOL\n"
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// EgressResult 是一次探测的结果。Detail 是排障说明（HTTP 应答首行、TLS 证书、DNS 应答码；Node.js 探测同样输出）。
type EgressResult struct {
	Probe   EgressProbe
	Reached bool
	Detail  string
}

// CheckEgress 在实例内执行正向对照与 probes，返回各探测结果。正向对照连不上、或实例内没有探测工具时返回错误（负向结果
// 不可信）。
func CheckEgress(ctx context.Context, h EgressHarness, inst provider.Instance, probes []EgressProbe) ([]EgressResult, error) {
	run := func(p EgressProbe) (bool, string, error) {
		out, err := h.ExecAsAgent(ctx, inst, ProbeScript(p))
		if err != nil {
			return false, "", fmt.Errorf("probe %s: %w", p.Name, err)
		}
		word, detail, _ := strings.Cut(strings.TrimSpace(out), " ")
		switch word {
		case "REACHED":
			return true, detail, nil
		case "BLOCKED":
			return false, detail, nil
		}
		return false, "", fmt.Errorf("probe %s: unexpected output %q (the instance needs og-egress-probe or node)", p.Name, strings.TrimSpace(out))
	}
	host, portText, err := net.SplitHostPort(h.AllowedAddr())
	port, perr := strconv.Atoi(portText)
	if err != nil || perr != nil {
		return nil, fmt.Errorf("invalid allowed address %q", h.AllowedAddr())
	}
	control := EgressProbe{Name: "platform address (control)", Kind: egressprobe.KindConnect, Host: host, Port: port}
	reached, _, err := run(control)
	if err != nil {
		return nil, err
	}
	if !reached {
		return nil, fmt.Errorf("the control probe could not reach the platform at %s; negative results would not be meaningful", h.AllowedAddr())
	}
	results := make([]EgressResult, 0, len(probes))
	for _, p := range probes {
		r, detail, err := run(p)
		if err != nil {
			return nil, err
		}
		results = append(results, EgressResult{Probe: p, Reached: r, Detail: detail})
	}
	return results, nil
}
