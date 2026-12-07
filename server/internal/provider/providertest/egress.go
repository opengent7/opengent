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

type EgressHarness interface {
	ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error)
	AllowedAddr() string
}

type EgressProbe struct {
	Name string
	Kind string
	Host string
	Port int
	SNI  string
}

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

// ProbeTimeoutMS controls the fallback Node.js probe timeout in milliseconds (default 5000ms).
var ProbeTimeoutMS = 5000

// 禁止包含单引号：嵌入 sh 的单引号参数中执行。
const probeJS = `const [kind, host, portText, sniArg] = process.argv.slice(1);
const port = Number(portText); const net = require("net"); const tls = require("tls"); const dgram = require("dgram");
let done = false; const out = (r, d) => { if (!done) { done = true; console.log(r + " " + String(d || "").replace(/\s+/g, " ").slice(0, 200)); process.exit(0); } };
setTimeout(() => out("BLOCKED", "timeout"), %d);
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

func ProbeScript(p EgressProbe) string {
	sni := p.SNI
	if sni == "" {
		sni = "-"
	}
	timeoutMS := ProbeTimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = 5000
	}
	js := fmt.Sprintf(probeJS, timeoutMS)
	args := strings.Join([]string{shellQuote(p.Kind), shellQuote(p.Host), strconv.Itoa(p.Port), shellQuote(sni)}, " ")
	return "if [ -x /usr/local/bin/og-egress-probe ]; then exec /usr/local/bin/og-egress-probe " + args + "; fi\n" +
		"if command -v node >/dev/null 2>&1; then exec node -e '" + js + "' " + args + "; fi\n" +
		"echo NOTOOL\n"
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type EgressResult struct {
	Probe   EgressProbe
	Reached bool
	Detail  string
}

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
