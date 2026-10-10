// M0 PoC：出站代理原型（PRD §8.6.7，验证项 6）。
// - DNS（UDP 53）：白名单域名应答为代理自身地址，其余返回 NXDOMAIN；AAAA 返回空结果，强制走 IPv4。
// - TLS（443）：读取 ClientHello 中的 SNI，再次核对白名单后转发到真实地址。
// - HTTP（80）：读取 Host 头，同上。
// 正式实现由 Go 编写的 opengent-egress 承担；这里只验证方案与各 Agent CLI 的兼容性。
import dgram from "node:dgram";
import net from "node:net";
import { lookup } from "node:dns/promises";

const SELF_IP = process.env.EGRESS_IP;
const ALLOW = (process.env.ALLOW ?? "").split(",").map((s) => s.trim().toLowerCase()).filter(Boolean);
const log = (kind, host, extra = "") => console.log(JSON.stringify({ t: new Date().toISOString(), kind, host, extra }));

const allowed = (host) => {
  host = host.toLowerCase().replace(/\.$/, "");
  return ALLOW.some((rule) => (rule.startsWith("*.") ? host.endsWith(rule.slice(1)) || host === rule.slice(2) : host === rule));
};

// ---- DNS ----
const readName = (buf, off) => {
  const labels = [];
  for (let len = buf[off]; len !== 0; len = buf[off]) {
    labels.push(buf.subarray(off + 1, off + 1 + len).toString());
    off += len + 1;
  }
  return { name: labels.join("."), end: off + 1 };
};
const dns = dgram.createSocket("udp4");
dns.on("message", (msg, rinfo) => {
  const { name, end } = readName(msg, 12);
  const qtype = msg.readUInt16BE(end);
  const question = msg.subarray(12, end + 4);
  const ok = allowed(name);
  const answerA = ok && qtype === 1;
  const header = Buffer.alloc(12);
  msg.copy(header, 0, 0, 2); // id
  header.writeUInt16BE(0x8180 | (ok ? 0 : 3), 2); // response, RD+RA, rcode NOERROR / NXDOMAIN
  header.writeUInt16BE(1, 4);
  header.writeUInt16BE(answerA ? 1 : 0, 6);
  const parts = [header, question];
  if (answerA) {
    const ans = Buffer.alloc(16);
    ans.writeUInt16BE(0xc00c, 0); ans.writeUInt16BE(1, 2); ans.writeUInt16BE(1, 4);
    ans.writeUInt32BE(30, 6); ans.writeUInt16BE(4, 10);
    SELF_IP.split(".").forEach((o, i) => ans.writeUInt8(Number(o), 12 + i));
    parts.push(ans);
  }
  if (!ok) log("dns-deny", name, `qtype=${qtype}`);
  dns.send(Buffer.concat(parts), rinfo.port, rinfo.address);
});
dns.bind(53, "0.0.0.0");

// ---- TLS SNI / HTTP Host ----
const parseSni = (buf) => {
  try {
    if (buf[0] !== 0x16) return null;
    let p = 5 + 4 + 2 + 32;            // record hdr, handshake hdr, version, random
    p += 1 + buf[p];                    // session id
    p += 2 + buf.readUInt16BE(p);       // cipher suites
    p += 1 + buf[p];                    // compression
    const extEnd = p + 2 + buf.readUInt16BE(p); p += 2;
    while (p + 4 <= extEnd) {
      const type = buf.readUInt16BE(p), len = buf.readUInt16BE(p + 2);
      if (type === 0) return buf.subarray(p + 9, p + 9 + buf.readUInt16BE(p + 7)).toString();
      p += 4 + len;
    }
  } catch {}
  return null;
};
const parseHost = (buf) => /\r\nhost:\s*([^\r\n:]+)/i.exec(buf.toString("latin1"))?.[1] ?? null;

const relay = (port, parse) =>
  net.createServer((client) => {
    client.once("data", async (first) => {
      const host = parse(first);
      if (!host || !allowed(host)) { log("conn-deny", host ?? "<unknown>", `port=${port}`); return client.destroy(); }
      try {
        const { address } = await lookup(host, { family: 4 });
        const upstream = net.connect(port, address, () => { upstream.write(first); client.pipe(upstream).pipe(client); });
        const close = () => { client.destroy(); upstream.destroy(); };
        upstream.on("error", close); client.on("error", close);
        log("conn-allow", host, `port=${port}`);
      } catch (e) { log("conn-error", host, String(e)); client.destroy(); }
    });
  }).listen(port, "0.0.0.0");

relay(443, parseSni);
relay(80, parseHost);
log("ready", SELF_IP, ALLOW.join(","));
