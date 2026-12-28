// OpenGent Magpie / OpenCode v1 provider plugin host (Bun & Node 20+ compatible).
// Communicates over stdin + dedicated IPC fd 3 NDJSON; redirects all plugin stdout/console output to stderr.
// Credentials exist only in per-call AsyncLocalStorage memory — never written to disk.

import { AsyncLocalStorage } from "node:async_hooks";
import crypto from "node:crypto";
import dns from "node:dns";
import fs from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import readline from "node:readline";
import { pathToFileURL } from "node:url";

const MAX_LOG_LINE_BYTES = 16 * 1024;
const LOG_TRUNC_SUFFIX = "…\n";
const LOG_TRUNC_BUDGET = MAX_LOG_LINE_BYTES - Buffer.byteLength(LOG_TRUNC_SUFFIX, "utf8");
const rawStdoutWrite = process.stdout.write.bind(process.stdout);
const truncateUTF8 = (text, maxBytes) => {
  const buf = Buffer.from(text, "utf8");
  if (buf.length <= maxBytes) return text;
  let end = maxBytes;
  while (end > 0 && (buf[end] & 0xc0) === 0x80) {
    end -= 1;
  }
  return buf.subarray(0, end).toString("utf8");
};
const writeErr = (...args) => {
  const line = args
    .map((x) => {
      if (typeof x === "string") return x;
      try {
        return JSON.stringify(x);
      } catch {
        return String(x);
      }
    })
    .join(" ");
  if (Buffer.byteLength(line, "utf8") + 1 > MAX_LOG_LINE_BYTES) {
    process.stderr.write(truncateUTF8(line, LOG_TRUNC_BUDGET) + LOG_TRUNC_SUFFIX);
    return;
  }
  process.stderr.write(line + "\n");
};
console.log = console.info = console.debug = console.warn = writeErr;
process.stdout.write = (chunk, enc, cb) => process.stderr.write(chunk, enc, cb);

// Isolate unhandled plugin promise rejections / exceptions so one stray callback
// does not tear down the host process and disrupt sibling requests (Magpie 0c95e8e04).
const KNOWN_ERROR_NAMES = new Set([
  "Error",
  "TypeError",
  "RangeError",
  "SyntaxError",
  "ReferenceError",
  "URIError",
  "EvalError",
  "AggregateError",
  "AbortError",
  "DOMException",
]);
const KNOWN_ERROR_CODES = new Set([
  "ECONNRESET",
  "ECONNREFUSED",
  "ETIMEDOUT",
  "EPIPE",
  "ENOTFOUND",
  "EAI_AGAIN",
  "EHOSTUNREACH",
  "ENETUNREACH",
  "EACCES",
  "EPERM",
  "ENOENT",
  "ABORT_ERR",
  "ERR_ABORTED",
  "ERR_INVALID_URL",
  "ERR_SOCKET_CLOSED",
  "UND_ERR_CONNECT_TIMEOUT",
  "UND_ERR_HEADERS_TIMEOUT",
  "UND_ERR_BODY_TIMEOUT",
  "UND_ERR_SOCKET",
]);
const formatErrorClass = (err) => {
  if (err && typeof err === "object") {
    const name = typeof err.name === "string" && KNOWN_ERROR_NAMES.has(err.name) ? err.name : "Error";
    const code = typeof err.code === "string" && KNOWN_ERROR_CODES.has(err.code) ? ` (${err.code})` : "";
    return `${name}${code}`;
  }
  return "Error";
};
process.on("unhandledRejection", (reason) => {
  writeErr("unhandled plugin rejection:", formatErrorClass(reason));
});
process.on("uncaughtException", (err) => {
  writeErr("uncaught plugin exception:", formatErrorClass(err));
});

// Use dedicated fd 3 for NDJSON RPC frames when launched by Go Manager so plugin stdout writes cannot forge frames.
const useIPCfd3 = process.env.OPENGENT_IPC_FD === "3";
const ipcStream = useIPCfd3 ? fs.createWriteStream(null, { fd: 3, autoClose: true }) : null;
if (ipcStream) {
  ipcStream.on("error", () => {});
}

const allowLoopback = process.env.OPENGENT_PLUGIN_ALLOW_LOOPBACK === "1";
const egressProxyUnix = process.env.OPENGENT_EGRESS_PROXY_UNIX || "";
const egressProxyURL = process.env.OPENGENT_EGRESS_PROXY_URL || "";
const egressProxyToken = process.env.OPENGENT_EGRESS_PROXY_TOKEN || "";
delete process.env.OPENGENT_IPC_FD;
delete process.env.OPENGENT_EGRESS_PROXY_UNIX;
delete process.env.OPENGENT_EGRESS_PROXY_URL;
delete process.env.OPENGENT_EGRESS_PROXY_TOKEN;

function sendFrame(msg) {
  const line = JSON.stringify(msg) + "\n";
  if (ipcStream) {
    ipcStream.write(line);
    return;
  }
  rawStdoutWrite(line);
}

function sendFrameAsync(msg) {
  const line = JSON.stringify(msg) + "\n";
  if (!ipcStream) {
    rawStdoutWrite(line);
    return Promise.resolve();
  }
  if (ipcStream.write(line)) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    const onDone = () => {
      ipcStream.off("drain", onDone);
      ipcStream.off("close", onDone);
      ipcStream.off("error", onDone);
      resolve();
    };
    ipcStream.once("drain", onDone);
    ipcStream.once("close", onDone);
    ipcStream.once("error", onDone);
  });
}

const originalFetch = globalThis.fetch.bind(globalThis);

const BLOCKED_METADATA_HOSTS = new Set([
  "169.254.0.23",
  "169.254.169.254",
  "169.254.170.2",
  "169.254.170.23",
  "192.0.0.192",
  "100.100.100.200",
  "metadata.google.internal",
  "metadata.goog",
  "metadata",
  "metadata.azure.internal",
  "metadata.tencentyun.com",
  "instance-data",
  "instance-data.ec2.internal",
  "fd00:ec2::254",
  "fd00:ec2::23",
  "fd20:ce::254",
]);

function ipv4Bytes(ip) {
  if (!net.isIPv4(ip)) return null;
  const parts = ip.split(".").map(Number);
  if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) return null;
  return parts;
}

function isBlockedIPv4Bytes(v4) {
  if (!v4 || v4.length !== 4) return true;
  const [a, b] = v4;
  // Always block cloud metadata & link-local 169.254.0.0/16 and Oracle/Alibaba metadata IPs.
  if (a === 169 && b === 254) return true;
  if (a === 192 && b === 0 && v4[2] === 0 && v4[3] === 192) return true;
  if (a === 100 && b === 100 && v4[2] === 100 && v4[3] === 200) return true;
  if (a === 0) return true;
  if (a === 127) return !allowLoopback;
  if (a === 10) return true;
  if (a === 172 && b >= 16 && b <= 31) return true;
  if (a === 192 && b === 168) return true;
  if (a === 100 && b >= 64 && b <= 127) return true;
  // Benchmark 198.18.0.0/15, multicast 224.0.0.0/4, reserved/broadcast 240.0.0.0/4.
  if (a === 198 && (b === 18 || b === 19)) return true;
  if (a >= 224) return true;
  return false;
}

function parseIPv6Bytes(ip) {
  if (!net.isIPv6(ip)) return null;
  const s = ip.toLowerCase();
  const halves = s.split("::");
  if (halves.length > 2) return null;
  const parsePart = (part) => {
    if (!part) return [];
    const tokens = part.split(":");
    const groups = [];
    for (let i = 0; i < tokens.length; i++) {
      const tok = tokens[i];
      if (tok.includes(".")) {
        if (i !== tokens.length - 1) return null;
        const v4 = ipv4Bytes(tok);
        if (!v4) return null;
        groups.push((v4[0] << 8) | v4[1], (v4[2] << 8) | v4[3]);
      } else {
        if (!/^[0-9a-f]{1,4}$/.test(tok)) return null;
        groups.push(parseInt(tok, 16));
      }
    }
    return groups;
  };
  const left = parsePart(halves[0]);
  if (!left) return null;
  let groups;
  if (halves.length === 1) {
    if (left.length !== 8) return null;
    groups = left;
  } else {
    const right = parsePart(halves[1]);
    if (!right) return null;
    const missing = 8 - left.length - right.length;
    if (missing < 1) return null;
    groups = [...left, ...new Array(missing).fill(0), ...right];
  }
  const out = new Uint8Array(16);
  for (let i = 0; i < 8; i++) {
    out[i * 2] = (groups[i] >> 8) & 0xff;
    out[i * 2 + 1] = groups[i] & 0xff;
  }
  return out;
}

function isBlockedIP(ip) {
  if (!ip) return true;
  const clean = ip.toLowerCase().replace(/^\[|\]$/g, "").replace(/%.*$/, "");
  if (clean === "fd00:ec2::254") return true;
  const v4 = ipv4Bytes(clean);
  if (v4) {
    return isBlockedIPv4Bytes(v4);
  }
  const v6 = parseIPv6Bytes(clean);
  if (v6) {
    const first10Zero = v6.slice(0, 10).every((x) => x === 0);
    // Unspecified ::
    if (first10Zero && v6[10] === 0 && v6[11] === 0 && v6[12] === 0 && v6[13] === 0 && v6[14] === 0 && v6[15] === 0) {
      return true;
    }
    // Loopback ::1
    if (first10Zero && v6[10] === 0 && v6[11] === 0 && v6[12] === 0 && v6[13] === 0 && v6[14] === 0 && v6[15] === 1) {
      return !allowLoopback;
    }
    // IPv4-mapped IPv6 ::ffff:0:0/96 (covers both ::ffff:169.254.169.254 and URL-normalized ::ffff:a9fe:a9fe).
    if (first10Zero && v6[10] === 0xff && v6[11] === 0xff) {
      return isBlockedIPv4Bytes([v6[12], v6[13], v6[14], v6[15]]);
    }
    // IPv4-compatible IPv6 ::/96
    if (first10Zero && v6[10] === 0 && v6[11] === 0) {
      return isBlockedIPv4Bytes([v6[12], v6[13], v6[14], v6[15]]);
    }
    // NAT64 well-known prefix 64:ff9b::/96 and RFC 8215 local-use NAT64 64:ff9b:1::/48
    if (v6[0] === 0x00 && v6[1] === 0x64 && v6[2] === 0xff && v6[3] === 0x9b) {
      if (v6.slice(4, 12).every((x) => x === 0)) {
        return isBlockedIPv4Bytes([v6[12], v6[13], v6[14], v6[15]]);
      }
      if (v6[4] === 0x00 && v6[5] === 0x01) {
        return true;
      }
    }
    // 6to4 2002::/16 (embeds IPv4 in bytes 2..5)
    if (v6[0] === 0x20 && v6[1] === 0x02) {
      return isBlockedIPv4Bytes([v6[2], v6[3], v6[4], v6[5]]);
    }
    // Link-local fe80::/10
    if (v6[0] === 0xfe && (v6[1] & 0xc0) === 0x80) return true;
    // Unique local fc00::/7
    if ((v6[0] & 0xfe) === 0xfc) return true;
    // Multicast ff00::/8
    if (v6[0] === 0xff) return true;
    return false;
  }
  // Fail closed for unparseable IP literals.
  return true;
}

async function assertAllowedURL(raw, { skipDNS = false } = {}) {
  let u;
  try {
    u = new URL(typeof raw === "string" ? raw : raw instanceof URL ? raw.href : raw.url);
  } catch {
    throw new Error("invalid upstream URL");
  }
  if (u.protocol !== "https:" && u.protocol !== "http:") {
    throw new Error(`blocked protocol: ${u.protocol}`);
  }
  if (u.username || u.password) {
    throw new Error("blocked credentials in URL");
  }
  const host = u.hostname.toLowerCase().replace(/^\[|\]$/g, "");
  if (!host || BLOCKED_METADATA_HOSTS.has(host)) {
    throw new Error(`blocked metadata host: ${host}`);
  }
  if (!allowLoopback && (host === "localhost" || host.endsWith(".localhost") || host.endsWith(".local"))) {
    throw new Error(`blocked loopback/local host: ${host}`);
  }
  if (net.isIP(host)) {
    if (isBlockedIP(host)) {
      throw new Error(`blocked private/link-local IP: ${host}`);
    }
    return u;
  }
  // Inside bwrap --unshare-all (empty netns) DNS is unreachable; host Go egress proxy performs authoritative DNS + IP vetting.
  if (skipDNS) {
    return u;
  }
  const addrs = await dns.promises.lookup(host, { all: true, verbatim: true });
  if (!addrs || addrs.length === 0) {
    throw new Error(`failed to resolve host: ${host}`);
  }
  for (const a of addrs) {
    if (isBlockedIP(a.address)) {
      throw new Error(`blocked resolved address for ${host}`);
    }
  }
  return u;
}

const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308]);

function sameOrigin(a, b) {
  const portOf = (u) => u.port || (u.protocol === "http:" ? "80" : u.protocol === "https:" ? "443" : "");
  return a.hostname.toLowerCase() === b.hostname.toLowerCase() &&
    ((a.protocol === b.protocol && portOf(a) === portOf(b)) ||
      (a.protocol === "http:" && b.protocol === "https:" && portOf(a) === "80" && portOf(b) === "443"));
}

function headersToMultiMap(h) {
  const out = {};
  if (typeof h.getSetCookie === "function") {
    const sc = h.getSetCookie();
    if (Array.isArray(sc) && sc.length > 0) {
      out["set-cookie"] = sc;
    }
  }
  h.forEach((v, k) => {
    const lk = k.toLowerCase();
    if (lk === "set-cookie" && out["set-cookie"]) return;
    if (!out[lk]) out[lk] = [v];
    else out[lk].push(v);
  });
  return out;
}

const NULL_BODY_STATUSES = new Set([204, 205, 304]);
const MAX_PROXY_REQ_BODY_BYTES = 32 * 1024 * 1024;

function decodeProxyRespHeaders(encRespHdr) {
  const respHeaders = new Headers();
  if (!encRespHdr) return respHeaders;
  try {
    const parsed = JSON.parse(Buffer.from(encRespHdr, "base64").toString("utf8"));
    for (const [k, vals] of Object.entries(parsed)) {
      if (Array.isArray(vals)) {
        for (const v of vals) respHeaders.append(k, String(v));
      } else if (typeof vals === "string") {
        respHeaders.set(k, vals);
      }
    }
  } catch {}
  return respHeaders;
}

async function bodyToBuffer(body) {
  if (body === undefined || body === null) return null;
  if (typeof body === "string") return Buffer.from(body, "utf8");
  if (Buffer.isBuffer(body)) return body;
  if (body instanceof Uint8Array) return Buffer.from(body.buffer, body.byteOffset, body.byteLength);
  if (body instanceof ArrayBuffer) return Buffer.from(body);
  if (ArrayBuffer.isView(body)) return Buffer.from(body.buffer, body.byteOffset, body.byteLength);
  if (typeof body.arrayBuffer === "function") {
    return Buffer.from(await body.arrayBuffer());
  }
  if (typeof body.getReader === "function") {
    const reader = body.getReader();
    const chunks = [];
    let total = 0;
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value) {
        total += value.byteLength;
        if (total > MAX_PROXY_REQ_BODY_BYTES) {
          throw new Error("request body too large");
        }
        chunks.push(Buffer.from(value));
      }
    }
    return Buffer.concat(chunks);
  }
  return Buffer.from(String(body), "utf8");
}

async function fetchViaGoEgressProxyUnix(urlStr, method, headers, body, signal, redirectMode) {
  if (signal?.aborted) {
    throw signal.reason instanceof Error ? signal.reason : new Error("request aborted");
  }
  const hdrObj = headersToMultiMap(headers);
  const reqBuf = await bodyToBuffer(body);
  const proxyHdrs = {
    "X-OpenGent-Proxy-Token": egressProxyToken,
    "X-OpenGent-Target-URL": urlStr,
    "X-OpenGent-Target-Method": method,
    "X-OpenGent-Redirect": redirectMode,
    "X-OpenGent-Req-Headers": Buffer.from(JSON.stringify(hdrObj)).toString("base64"),
  };
  if (reqBuf && reqBuf.length > 0) {
    proxyHdrs["Content-Length"] = String(reqBuf.length);
  }
  return new Promise((resolve, reject) => {
    let settled = false;
    const req = http.request(
      {
        socketPath: egressProxyUnix,
        path: "/proxy",
        method: "POST",
        headers: proxyHdrs,
      },
      (res) => {
        const statusStr = res.headers["x-opengent-resp-status"];
        const ok = (res.statusCode || 0) >= 200 && (res.statusCode || 0) < 300;
        if (!ok || !statusStr) {
          const errChunks = [];
          res.on("data", (c) => errChunks.push(Buffer.from(c)));
          res.on("end", () => {
            cleanup();
            let msg = `egress proxy rejected request (${res.statusCode || 0})`;
            try {
              const errObj = JSON.parse(Buffer.concat(errChunks).toString("utf8"));
              if (errObj?.error) msg = String(errObj.error);
            } catch {}
            if (!settled) {
              settled = true;
              reject(new Error(msg));
            }
          });
          res.on("error", (err) => {
            cleanup();
            if (!settled) {
              settled = true;
              reject(err);
            }
          });
          return;
        }
        const upstreamStatus = parseInt(String(statusStr), 10) || 200;
        const encHdr = res.headers["x-opengent-resp-headers"];
        const respHeaders = decodeProxyRespHeaders(Array.isArray(encHdr) ? encHdr[0] : encHdr);
        if (NULL_BODY_STATUSES.has(upstreamStatus)) {
          res.resume();
          cleanup();
          settled = true;
          resolve(new Response(null, { status: upstreamStatus, headers: respHeaders }));
          return;
        }
        const stream = new ReadableStream({
          start(controller) {
            res.on("data", (chunk) => {
              try {
                controller.enqueue(new Uint8Array(chunk));
              } catch {
                res.destroy();
              }
            });
            res.on("end", () => {
              cleanup();
              try {
                controller.close();
              } catch {}
            });
            res.on("error", (err) => {
              cleanup();
              try {
                controller.error(err);
              } catch {}
            });
          },
          cancel() {
            cleanup();
            res.destroy();
          },
        });
        settled = true;
        resolve(new Response(stream, { status: upstreamStatus, headers: respHeaders }));
      },
    );
    const onAbort = () => {
      const err = signal?.reason instanceof Error ? signal.reason : new Error("request aborted");
      req.destroy(err);
    };
    const cleanup = () => {
      if (signal) signal.removeEventListener("abort", onAbort);
    };
    if (signal) {
      signal.addEventListener("abort", onAbort, { once: true });
    }
    req.on("error", (err) => {
      cleanup();
      if (!settled) {
        settled = true;
        reject(err);
      }
    });
    if (reqBuf && reqBuf.length > 0) {
      req.end(reqBuf);
    } else {
      req.end();
    }
  });
}

async function fetchViaGoEgressProxy(urlStr, method, headers, body, signal, redirectMode) {
  const hdrObj = headersToMultiMap(headers);
  const proxyHdrs = new Headers({
    "X-OpenGent-Proxy-Token": egressProxyToken,
    "X-OpenGent-Target-URL": urlStr,
    "X-OpenGent-Target-Method": method,
    "X-OpenGent-Redirect": redirectMode,
    "X-OpenGent-Req-Headers": Buffer.from(JSON.stringify(hdrObj)).toString("base64"),
  });
  const res = await originalFetch(egressProxyURL, {
    method: "POST",
    headers: proxyHdrs,
    body,
    signal,
    redirect: "manual",
  });
  const statusStr = res.headers.get("x-opengent-resp-status");
  if (!res.ok || !statusStr) {
    let msg = `egress proxy rejected request (${res.status})`;
    try {
      const errObj = await res.json();
      if (errObj?.error) msg = String(errObj.error);
    } catch {}
    throw new Error(msg);
  }
  const upstreamStatus = parseInt(statusStr, 10) || 200;
  const respHeaders = decodeProxyRespHeaders(res.headers.get("x-opengent-resp-headers"));
  if (NULL_BODY_STATUSES.has(upstreamStatus)) {
    res.body?.cancel?.().catch(() => {});
    return new Response(null, { status: upstreamStatus, headers: respHeaders });
  }
  return new Response(res.body, { status: upstreamStatus, headers: respHeaders });
}

async function guardedFetch(input, init = {}) {
  const redirectMode = init?.redirect ?? (input instanceof Request ? input.redirect : undefined) ?? "follow";
  let urlStr = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
  let method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
  let headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
  let body = init && "body" in init ? init.body : (input instanceof Request && input.body ? await input.arrayBuffer() : undefined);
  const signal = init?.signal ?? (input instanceof Request ? input.signal : undefined);

  const useGoProxy = Boolean((egressProxyUnix || egressProxyURL) && egressProxyToken);
  const firstURL = await assertAllowedURL(urlStr, { skipDNS: useGoProxy });
  if (egressProxyUnix && egressProxyToken) {
    return fetchViaGoEgressProxyUnix(firstURL.href, method, headers, body, signal, redirectMode);
  }
  if (egressProxyURL && egressProxyToken) {
    return fetchViaGoEgressProxy(firstURL.href, method, headers, body, signal, redirectMode);
  }
  if (redirectMode !== "follow") {
    return originalFetch(urlStr, { ...init, method, headers, body, signal, redirect: redirectMode });
  }
  for (let hop = 0; hop < 8; hop++) {
    const res = await originalFetch(urlStr, { ...init, method, headers, body, signal, redirect: "manual" });
    const loc = res.headers.get("location");
    if (!REDIRECT_STATUSES.has(res.status) || !loc) {
      return res;
    }
    const nextURL = new URL(loc, urlStr);
    await assertAllowedURL(nextURL);
    if (!sameOrigin(firstURL, nextURL)) {
      // Never leak auth headers cross-origin.
      const stripped = new Headers(headers);
      stripped.delete("authorization");
      stripped.delete("proxy-authorization");
      stripped.delete("x-api-key");
      stripped.delete("api-key");
      stripped.delete("x-goog-api-key");
      stripped.delete("cookie");
      headers = stripped;
    }
    res.body?.cancel?.().catch(() => {});
    if (res.status === 303 || ((res.status === 301 || res.status === 302) && method === "POST")) {
      method = "GET";
      body = undefined;
      headers.delete("content-type");
      headers.delete("content-length");
    }
    urlStr = nextURL.href;
  }
  throw new Error("too many redirects");
}

globalThis.fetch = guardedFetch;

// ---- Plugin state ----

const callScope = new AsyncLocalStorage();
const SENTINEL_ORIGIN = "https://magpie-plugin.opengent.invalid";
const DEVICE_CODE_RE = /\bcode:?\s+([A-Z0-9]+(?:-[A-Z0-9]+)+|[A-Z0-9]{6,})\b/i;

let pluginHooks = []; // { hooks }
let pluginConfig = { provider: {} };
let chosenOptions = {};
let activeProviderId = "";
let primaryAuthHook = null;

const MAX_OAUTH_SESSIONS = 256;
const MAX_FETCH_RESPONSE_BYTES = 64 * 1024 * 1024;
const oauthSessions = new Map(); // sessionId -> { providerId, a, createdAt }
const inflightFetches = new Map(); // id -> AbortController
const refreshInflight = new Map(); // accountKey -> Promise<object|null>

function cleanupExpiredSessions() {
  const cutoff = Date.now() - 10 * 60 * 1000;
  for (const [k, v] of oauthSessions.entries()) {
    if (v.createdAt < cutoff) oauthSessions.delete(k);
  }
}

function readJSONFile(p) {
  try {
    return JSON.parse(fs.readFileSync(p, "utf8"));
  } catch {
    return null;
  }
}

function resolveEntries(target) {
  const st = fs.statSync(target);
  if (!st.isDirectory()) return [target];
  const pkg = readJSONFile(path.join(target, "package.json")) ?? {};
  const candidates = [];
  const pushRel = (rel) => {
    if (typeof rel !== "string" || !rel.trim()) return;
    const full = path.resolve(target, rel.trim());
    if (fs.existsSync(full) && !candidates.includes(full)) candidates.push(full);
  };
  if (typeof pkg.exports === "string") {
    pushRel(pkg.exports);
  } else if (pkg.exports && typeof pkg.exports === "object") {
    const root = pkg.exports["."] ?? pkg.exports;
    if (typeof root === "string") pushRel(root);
    else if (root && typeof root === "object") {
      for (const k of ["bun", "import", "default", "node", "require"]) {
        if (typeof root[k] === "string") pushRel(root[k]);
        else if (root[k] && typeof root[k] === "object" && typeof root[k].default === "string") pushRel(root[k].default);
      }
    }
  }
  if (typeof pkg.module === "string") pushRel(pkg.module);
  if (typeof pkg.main === "string") pushRel(pkg.main);
  for (const name of ["index.mjs", "index.js", "index.cjs", "index.ts", "dist/index.js", "dist/index.mjs"]) {
    pushRel(name);
  }
  return candidates;
}

function extractPluginFns(mod) {
  const seen = new Set();
  const out = [];
  for (const v of Object.values(mod)) {
    if (seen.has(v)) continue;
    seen.add(v);
    if (typeof v === "function") out.push(v);
    else if (v && typeof v === "object" && typeof v.server === "function") out.push(v.server);
  }
  return out;
}

function currentOption(providerId, key) {
  const store = callScope.getStore();
  const map = store?.options ?? chosenOptions;
  if (map && typeof map[key] === "boolean") return map[key];
  const defs = primaryAuthHook?.options;
  if (Array.isArray(defs)) {
    const found = defs.find((o) => o && o.key === key);
    if (found && found.default === true) return true;
  }
  return false;
}

function currentOptionsMap(providerId) {
  const store = callScope.getStore();
  return { ...(chosenOptions ?? {}), ...(store?.options ?? {}) };
}

function makeOpenCodeClient() {
  return {
    auth: {
      async set({ body } = {}) {
        const store = callScope.getStore();
        if (store && body && typeof body === "object") {
          store.auth = body;
          store.updatedAuth = body;
        }
        return { data: true };
      },
      async get() {
        const store = callScope.getStore();
        return { data: store?.auth ?? null };
      },
    },
    app: {
      async log() {},
    },
  };
}

function safeString(v, maxLen = 300) {
  if (typeof v !== "string") return "";
  return v.trim().slice(0, maxLen);
}

function safeLangMap(v, maxLen = 300) {
  if (!v || typeof v !== "object" || Array.isArray(v)) return undefined;
  const out = {};
  let count = 0;
  for (const [k, val] of Object.entries(v)) {
    if (count >= 16 || k.length > 16) break;
    if (typeof val === "string" && val.trim()) {
      out[k] = val.trim().slice(0, maxLen);
      count++;
    }
  }
  return Object.keys(out).length ? out : undefined;
}

function normalizeWebsite(raw) {
  if (typeof raw !== "string") return "";
  try {
    const u = new URL(raw.trim());
    if (u.protocol !== "https:") return "";
    return u.href;
  } catch {
    return "";
  }
}

function inferProtocolsFromModel(m, defaultNpm) {
  const protos = [];
  const add = (p) => {
    if (!protos.includes(p)) protos.push(p);
  };
  const list = [m?.api?.npm || m?.npm || defaultNpm || "", ...(Array.isArray(m?.also) ? m.also : [])];
  for (const item of list) {
    const s = String(item || "").toLowerCase();
    if (s.includes("anthropic")) add("anthropic");
    else if (s === "@ai-sdk/openai") {
      add("responses");
      add("chat");
    } else if (s) {
      add("chat");
    }
  }
  if (protos.length === 0) add("chat");
  return protos;
}

function normalizeMethods(auth) {
  if (!auth || !Array.isArray(auth.methods)) return [];
  return auth.methods
    .filter((m) => m && (m.type === "oauth" || m.type === "api"))
    .slice(0, 16)
    .map((m) => {
      const prompts = Array.isArray(m.prompts)
        ? m.prompts
            .filter((p) => p && typeof p.key === "string" && p.key.trim())
            .slice(0, 12)
            .map((p) => ({
              type: p.type === "select" ? "select" : "text",
              key: safeString(p.key, 64),
              message: safeString(p.message || p.label || p.key, 200),
              placeholder: safeString(p.placeholder, 120) || undefined,
              options: Array.isArray(p.options)
                ? p.options.map((o) => (typeof o === "string" ? o : String(o?.value ?? o?.label ?? ""))).filter(Boolean).slice(0, 20)
                : undefined,
            }))
        : undefined;
      return {
        type: m.type,
        label: safeString(m.label || (m.type === "oauth" ? "OAuth Sign In" : "API Key"), 80),
        labels: safeLangMap(m.labels, 80),
        placeholder: safeString(m.placeholder, 120) || undefined,
        keyless: m.keyless === true || undefined,
        key_asked: m.keyAsked === true || undefined,
        prompts,
      };
    });
}

function normalizeOptionsSchema(auth) {
  if (!auth || !Array.isArray(auth.options)) return [];
  const seen = new Set();
  const out = [];
  for (const o of auth.options) {
    if (!o || typeof o.key !== "string" || !/^[A-Za-z0-9_-]{1,40}$/.test(o.key) || seen.has(o.key)) continue;
    const label = safeString(o.label, 60);
    if (!label) continue;
    seen.add(o.key);
    out.push({
      key: o.key,
      label,
      description: safeString(o.description, 300) || undefined,
      default: o.default === true || undefined,
      confirm: safeString(o.confirm, 300) || undefined,
      labels: safeLangMap(o.labels, 60),
      descriptions: safeLangMap(o.descriptions, 300),
      confirms: safeLangMap(o.confirms, 300),
      filters_models: o.filtersModels === true || undefined,
      placement: o.placement === "top" ? "top" : undefined,
    });
    if (out.length >= 16) break;
  }
  return out;
}

async function runConfigHooks() {
  const cfg = { provider: {} };
  for (const h of pluginHooks) {
    if (typeof h.hooks?.config === "function") {
      try {
        await h.hooks.config(cfg);
      } catch (e) {
        writeErr("config hook error:", e?.message ?? String(e));
      }
    }
  }
  pluginConfig = cfg;
}

function pickProviderEntry() {
  const providers = pluginConfig?.provider ?? {};
  const id = primaryAuthHook?.provider || Object.keys(providers)[0] || "";
  activeProviderId = id;
  const entry = (id && providers[id]) || {};
  return { id, entry };
}

function buildProviderInfo(id, entry) {
  const apiUrl = safeString(entry?.api || entry?.options?.baseURL || "", 500);
  const npm = safeString(entry?.npm || "", 128);
  const modelsObj = {};
  const rawModels = entry?.models && typeof entry.models === "object" ? entry.models : {};
  for (const [k, m] of Object.entries(rawModels)) {
    if (!m || typeof m !== "object") continue;
    const mid = safeString(m.id || k, 256);
    if (!mid) continue;
    modelsObj[mid] = {
      id: mid,
      providerID: id,
      name: safeString(m.name || mid, 128),
      api: {
        id: safeString(m.api?.id || m.id || mid, 256),
        url: safeString(m.api?.url || apiUrl, 500),
        npm: safeString(m.api?.npm || m.npm || npm, 128),
      },
      limit: m.limit ?? {},
      maxContext: Number.isSafeInteger(m.maxContext) && m.maxContext > 0 ? m.maxContext : undefined,
      capabilities: m.capabilities ?? {},
      variants: m.variants ?? {},
      free: m.free === true,
      also: m.also,
      status: m.status,
    };
  }
  return {
    id,
    name: safeString(entry?.name || id, 128),
    npm,
    api: apiUrl,
    website: normalizeWebsite(entry?.website),
    options: entry?.options ?? {},
    models: modelsObj,
  };
}

function summarizeModels(info) {
  return Object.values(info.models ?? {})
    .filter((m) => m && m.status !== "deprecated")
    .slice(0, 500)
    .map((m) => ({
      id: m.id,
      name: m.name || undefined,
      npm: m.api?.npm || info.npm || undefined,
      url: m.api?.url || undefined,
      api_id: m.api?.id || m.id,
      context: Number(m.limit?.context) > 0 ? Number(m.limit.context) : undefined,
      max_context: Number.isSafeInteger(m.maxContext) && m.maxContext > 0 ? m.maxContext : undefined,
      input: Number(m.limit?.input) > 0 ? Number(m.limit.input) : undefined,
      output: Number(m.limit?.output) > 0 ? Number(m.limit.output) : undefined,
      reasoning: Boolean(m.capabilities?.reasoning) || undefined,
      image: Boolean(m.capabilities?.input?.image) || undefined,
      free: m.free === true || undefined,
      variants: m.variants && typeof m.variants === "object" ? Object.keys(m.variants).slice(0, 16) : undefined,
      protocols: inferProtocolsFromModel(m, info.npm),
    }));
}

async function inspectDescriptor(auth, callOptions) {
  const opts = callOptions ?? chosenOptions;
  await callScope.run({ providerId: activeProviderId, auth: auth ?? null, options: opts, updatedAuth: null }, () => runConfigHooks());
  const { id, entry } = pickProviderEntry();
  const info = buildProviderInfo(id, entry);
  // If the plugin defines an async models hook and we have auth, ask it for live models.
  if (typeof primaryAuthHook?.models === "function") {
    try {
      const store = { providerId: id, auth: auth ?? null, options: opts, updatedAuth: null };
      const extra = await callScope.run(store, () =>
        primaryAuthHook.models(
          async () => store.auth,
          info,
        ),
      );
      if (extra && typeof extra === "object") {
        const list = Array.isArray(extra) ? extra : Object.values(extra);
        for (const m of list) {
          if (!m || typeof m !== "object") continue;
          const mid = safeString(m.id || "", 256);
          if (!mid) continue;
          info.models[mid] = {
            id: mid,
            providerID: id,
            name: safeString(m.name || mid, 128),
            api: {
              id: safeString(m.api?.id || mid, 256),
              url: safeString(m.api?.url || info.api, 500),
              npm: safeString(m.api?.npm || m.npm || info.npm, 128),
            },
            limit: m.limit ?? {},
            capabilities: m.capabilities ?? {},
            variants: m.variants ?? {},
            free: m.free === true,
            also: m.also,
            status: m.status,
          };
        }
      }
    } catch (e) {
      writeErr("models hook warning:", e?.message ?? String(e));
    }
  }
  return {
    provider_id: info.id,
    display_name: info.name || info.id,
    website: info.website,
    default_npm: info.npm,
    default_api_url: info.api,
    auth_methods: normalizeMethods(primaryAuthHook),
    plugin_options_schema: normalizeOptionsSchema(primaryAuthHook),
    discovered_models: summarizeModels(info),
    capabilities: {
      usage: typeof primaryAuthHook?.usage === "function",
      checkin: typeof primaryAuthHook?.checkin === "function",
      renews: typeof primaryAuthHook?.refresh === "function",
      rotating: primaryAuthHook?.rotating === true,
      searches: entry?.searches === true,
      passthrough: entry?.passthrough === true,
      max_concurrency: Number.isInteger(primaryAuthHook?.maxConcurrency) && primaryAuthHook.maxConcurrency > 0 ? primaryAuthHook.maxConcurrency : 0,
      max_accounts: Number.isInteger(primaryAuthHook?.maxAccounts) && primaryAuthHook.maxAccounts > 0 ? primaryAuthHook.maxAccounts : 0,
    },
  };
}

function sdkAuthHeaders(npm, apiKey) {
  if (!apiKey) return {};
  const s = String(npm || "").toLowerCase();
  if (s.includes("anthropic")) {
    return { "x-api-key": apiKey, "anthropic-version": "2023-06-01" };
  }
  return { authorization: `Bearer ${apiKey}` };
}

async function ensureRefreshed(store, info) {
  const auth = store.auth;
  if (!auth || auth.type !== "oauth" || typeof primaryAuthHook?.refresh !== "function") return;
  const expires = Number(auth.expires ?? 0);
  const lead = Number.isFinite(primaryAuthHook.refreshLead) ? primaryAuthHook.refreshLead : 5 * 60 * 1000;
  if (expires > 0 && Date.now() + lead >= expires) {
    const key = store.accountKey || store.providerId || "default";
    let pending = refreshInflight.get(key);
    if (!pending) {
      pending = Promise.resolve()
        .then(() => primaryAuthHook.refresh(auth, info))
        .finally(() => {
          if (refreshInflight.get(key) === pending) {
            refreshInflight.delete(key);
          }
        });
      refreshInflight.set(key, pending);
    }
    const next = await pending;
    if (next && typeof next === "object") {
      store.auth = { ...auth, ...next };
      store.updatedAuth = store.auth;
    }
  }
}

function extractAccountID(r) {
  if (!r || typeof r !== "object") return "";
  for (const k of ["accountId", "account_id", "email", "user", "username", "name"]) {
    if (typeof r[k] === "string" && r[k].trim()) return r[k].trim().slice(0, 128);
  }
  return "";
}

function resolveTargetURL(incomingURL, loaderOpts, info, model) {
  const raw = String(incomingURL || "");
  let parsed;
  try {
    parsed = new URL(raw);
  } catch {
    return raw;
  }
  if (parsed.origin !== SENTINEL_ORIGIN) return raw;
  const base = safeString(loaderOpts?.baseURL || model?.api?.url || info.api || "", 500);
  if (!base) return raw;
  const baseURL = new URL(base);
  const basePath = baseURL.pathname.replace(/\/+$/, "");
  let reqPath = parsed.pathname;
  if (basePath && reqPath.startsWith("/v1/") && (basePath.endsWith("/v1") || basePath.endsWith("/v1beta"))) {
    reqPath = reqPath.slice(3);
  }
  baseURL.pathname = basePath + reqPath;
  baseURL.search = parsed.search;
  return baseURL.href;
}

const handlers = {
  async init(params) {
    const target = params?.target_dir;
    if (!target) throw new Error("target_dir is required");
    chosenOptions = params?.options && typeof params.options === "object" ? { ...params.options } : {};
    pluginHooks = [];
    primaryAuthHook = null;

    const entries = resolveEntries(target);
    if (entries.length === 0) throw new Error("no JavaScript entrypoint found in plugin package");

    const input = {
      client: makeOpenCodeClient(),
      project: { id: "opengent", worktree: process.cwd(), vcs: undefined, time: { created: Date.now() } },
      directory: process.cwd(),
      worktree: process.cwd(),
      serverUrl: new URL("http://127.0.0.1:4096"),
      magpie: {
        option: currentOption,
        options: currentOptionsMap,
        account: () => callScope.getStore()?.accountKey ?? "",
        cardActions: false,
        askedOnlySearches: false,
        chatSearches: true,
      },
    };

    let fns = [];
    for (const file of entries) {
      const mod = await import(pathToFileURL(file).href);
      fns = extractPluginFns(mod);
      if (fns.length > 0) break;
    }
    if (fns.length === 0) {
      throw new Error("package exports no OpenCode v1 plugin function");
    }
    for (const fn of fns) {
      const h = (await fn(input, chosenOptions)) ?? {};
      pluginHooks.push({ hooks: h });
      if (h.auth && typeof h.auth === "object") {
        primaryAuthHook = h.auth;
      }
    }
    return await inspectDescriptor(params?.auth ?? null);
  },

  async inspect(params) {
    const opts = params?.options && typeof params.options === "object" ? { ...params.options } : chosenOptions;
    return await inspectDescriptor(params?.auth ?? null, opts);
  },

  async authorize(params) {
    cleanupExpiredSessions();
    if (oauthSessions.size >= MAX_OAUTH_SESSIONS) {
      throw new Error("too many concurrent OAuth sessions; please retry shortly");
    }
    if (!primaryAuthHook || !Array.isArray(primaryAuthHook.methods)) {
      throw new Error("plugin defines no auth methods");
    }
    const idx = Number(params?.method_index ?? 0);
    const m = primaryAuthHook.methods[idx];
    if (!m || m.type !== "oauth" || typeof m.authorize !== "function") {
      throw new Error(`auth method ${idx} is not an oauth method`);
    }
    const ctl = new AbortController();
    const store = {
      providerId: activeProviderId,
      accountKey: activeProviderId,
      auth: null,
      options: params?.options ?? chosenOptions,
      updatedAuth: null,
    };
    const inputs = m.prompts?.length ? (params?.inputs ?? {}) : undefined;
    const res = await callScope.run(store, () => m.authorize(inputs, { signal: ctl.signal }));
    if (res?.type === "failed") {
      return { ok: false, error: safeString(res.error || "authorization failed", 400) };
    }
    if (typeof res?.callback !== "function") {
      return { ok: false, error: "plugin oauth authorize returned no callback" };
    }
    const sid = `ogp_${crypto.randomUUID().replace(/-/g, "")}`;
    oauthSessions.set(sid, { providerId: activeProviderId, a: res, options: store.options, createdAt: Date.now() });
    const instructions = safeString(res.instructions || "", 500);
    const match = DEVICE_CODE_RE.exec(instructions);
    return {
      ok: true,
      session_id: sid,
      url: normalizeWebsite(res.url || ""),
      instructions,
      method: res.method === "code" ? "code" : "auto",
      device_code: match ? match[1] : "",
    };
  },

  async callback(params) {
    cleanupExpiredSessions();
    const sid = String(params?.session_id ?? "");
    const sess = oauthSessions.get(sid);
    if (!sess) {
      return { ok: false, error: "oauth session not found or expired; start sign-in again" };
    }
    oauthSessions.delete(sid);
    const ctl = new AbortController();
    const store = {
      providerId: sess.providerId,
      accountKey: sess.providerId,
      auth: null,
      options: sess.options ?? chosenOptions,
      updatedAuth: null,
    };
    const res = await callScope.run(store, () =>
      sess.a.method === "code" ? sess.a.callback(String(params?.code ?? ""), { signal: ctl.signal }) : sess.a.callback(undefined, { signal: ctl.signal }),
    );
    if (!res || res.type !== "success") {
      return { ok: false, error: safeString(res?.error || "oauth callback failed", 400) };
    }
    let authObj = store.updatedAuth;
    if (!authObj) {
      if ("key" in res) {
        authObj = { type: "api", key: res.key, accountId: extractAccountID(res) || undefined };
      } else {
        authObj = {
          type: "oauth",
          access: res.access ?? "",
          refresh: res.refresh ?? "",
          expires: typeof res.expires === "number" ? res.expires : 0,
          accountId: extractAccountID(res) || undefined,
        };
      }
    }
    return {
      ok: true,
      auth: authObj,
      account_id: extractAccountID(res) || extractAccountID(authObj),
    };
  },

  async apiKey(params) {
    if (!primaryAuthHook || !Array.isArray(primaryAuthHook.methods)) {
      const key = String(params?.key ?? "").trim();
      if (!key) return { ok: false, error: "api key is required" };
      return { ok: true, auth: { type: "api", key }, account_id: "" };
    }
    const idx = Number(params?.method_index ?? 0);
    const m = primaryAuthHook.methods[idx];
    if (!m || m.type !== "api") {
      throw new Error(`auth method ${idx} is not an api method`);
    }
    const key = String(params?.key ?? "").trim();
    const inputs = params?.inputs ?? {};
    if (typeof m.authorize !== "function") {
      if (!key && !m.keyless) return { ok: false, error: "api key is required" };
      return {
        ok: true,
        auth: { type: "api", key, ...(Object.keys(inputs).length ? { metadata: inputs } : {}) },
        account_id: "",
      };
    }
    const ctl = new AbortController();
    const store = {
      providerId: activeProviderId,
      accountKey: activeProviderId,
      auth: key ? { type: "api", key } : null,
      options: params?.options ?? chosenOptions,
      updatedAuth: null,
    };
    const res = await callScope.run(store, () => m.authorize({ ...inputs, ...(key ? { key } : {}) }, { signal: ctl.signal }));
    if (!res || res.type !== "success") {
      return { ok: false, error: safeString(res?.error || "api key validation failed", 400) };
    }
    const authObj = store.updatedAuth ?? (
      "refresh" in res || "access" in res
        ? { type: "oauth", access: res.access ?? "", refresh: res.refresh ?? "", expires: res.expires ?? 0, accountId: extractAccountID(res) || undefined }
        : { type: "api", key: res.key ?? key, ...(Object.keys(inputs).length ? { metadata: inputs } : {}) }
    );
    return { ok: true, auth: authObj, account_id: extractAccountID(res) || extractAccountID(authObj) };
  },

  async check(params) {
    const { id, entry } = pickProviderEntry();
    const info = buildProviderInfo(id, entry);
    const store = {
      providerId: id,
      accountKey: params?.account_key || id,
      auth: params?.auth ?? null,
      options: params?.options ?? chosenOptions,
      updatedAuth: null,
    };
    return await callScope.run(store, async () => {
      await ensureRefreshed(store, info);
      if (typeof primaryAuthHook?.loader === "function") {
        await primaryAuthHook.loader(async () => store.auth, info);
      }
      const desc = await inspectDescriptor(store.auth, store.options);
      return {
        ok: true,
        models: desc.discovered_models,
        auth_updated: store.updatedAuth ?? undefined,
      };
    });
  },
};

async function handleFetch(id, params) {
  const ctl = new AbortController();
  inflightFetches.set(id, ctl);
  try {
    const { id: pid, entry } = pickProviderEntry();
    const providerId = params?.provider_id || pid;
    const info = buildProviderInfo(providerId, entry);
    const store = {
      providerId,
      accountKey: params?.account_key || providerId,
      auth: params?.auth ?? null,
      options: params?.options ?? chosenOptions,
      updatedAuth: null,
    };
    await callScope.run(store, async () => {
      await ensureRefreshed(store, info);
      let loaderOpts = {};
      if (typeof primaryAuthHook?.loader === "function") {
        loaderOpts = (await primaryAuthHook.loader(async () => store.auth, info)) ?? {};
      } else if (store.auth?.type === "api" && store.auth.key) {
        loaderOpts = { apiKey: store.auth.key };
      } else if (store.auth?.type === "oauth" && store.auth.access) {
        loaderOpts = { apiKey: store.auth.access };
      }
      const modelId = String(params?.model ?? "");
      const modelInfo = info.models[modelId] ?? { id: modelId, providerID: providerId, api: { id: modelId, npm: params?.npm || info.npm } };
      const npm = params?.npm || modelInfo?.api?.npm || info.npm || "";

      const headers = new Headers();
      for (const [k, v] of Object.entries(sdkAuthHeaders(npm, loaderOpts.apiKey))) {
        headers.set(k, v);
      }
      for (const [k, v] of Object.entries(loaderOpts.headers ?? {})) {
        headers.set(k, String(v));
      }
      for (const [k, v] of Object.entries(params?.headers ?? {})) {
        headers.set(k, String(v));
      }

      // Run OpenCode chat.headers hooks if present.
      for (const h of pluginHooks) {
        const fn = h.hooks?.["chat.headers"];
        if (typeof fn !== "function") continue;
        const out = { headers: {} };
        try {
          await fn(
            {
              sessionID: params?.session_id ?? "",
              agent: "build",
              model: modelInfo,
              provider: { source: "custom", info, options: loaderOpts },
              message: {
                id: "",
                sessionID: params?.session_id ?? "",
                role: "user",
                time: { created: Date.now() },
                agent: "build",
                model: { providerID: providerId, modelID: modelId },
              },
            },
            out,
          );
          for (const [k, v] of Object.entries(out.headers ?? {})) {
            headers.set(k, String(v));
          }
        } catch (e) {
          writeErr("chat.headers error:", e?.message ?? String(e));
        }
      }

      const targetURL = resolveTargetURL(params?.url, loaderOpts, info, modelInfo);
      const fn = typeof loaderOpts.fetch === "function" ? loaderOpts.fetch : guardedFetch;
      const body = params?.body_base64 ? Buffer.from(params.body_base64, "base64") : undefined;
      const res = await fn(targetURL, {
        method: params?.method || "POST",
        headers,
        body,
        signal: ctl.signal,
      });

      const rh = headersToMultiMap(res.headers);
      const headAuth = store.updatedAuth;
      if (headAuth !== null) {
        store.updatedAuth = null;
      }
      await sendFrameAsync({
        id,
        event: "head",
        status: res.status,
        headers: rh,
        auth_updated: headAuth ?? undefined,
      });

      if (res.body) {
        const reader = res.body.getReader();
        const MAX_CHUNK = 64 * 1024;
        let totalBytes = 0;
        try {
          while (true) {
            if (ctl.signal.aborted) break;
            const { done, value } = await reader.read();
            if (done) break;
            if (!value || value.byteLength === 0) continue;
            totalBytes += value.byteLength;
            if (totalBytes > MAX_FETCH_RESPONSE_BYTES) {
              throw new Error("plugin response body exceeded 64 MiB limit");
            }
            const buf = Buffer.from(value.buffer, value.byteOffset, value.byteLength);
            for (let off = 0; off < buf.length; off += MAX_CHUNK) {
              if (ctl.signal.aborted) break;
              const slice = buf.subarray(off, Math.min(buf.length, off + MAX_CHUNK));
              await sendFrameAsync({ id, event: "chunk", data: slice.toString("base64") });
            }
          }
        } finally {
          reader.releaseLock();
        }
      }
      if (ctl.signal.aborted) {
        sendFrame({ id, error: { message: "aborted" } });
        return;
      }
      const tailAuth = store.updatedAuth;
      store.updatedAuth = null;
      await sendFrameAsync({ id, result: null, auth_updated: tailAuth ?? undefined });
    });
  } catch (e) {
    sendFrame({ id, error: { message: safeString(e?.message ?? String(e), 500) } });
  } finally {
    inflightFetches.delete(id);
  }
}

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on("line", (line) => {
  const trimmed = line.trim();
  if (!trimmed) return;
  let req;
  try {
    req = JSON.parse(trimmed);
  } catch {
    return;
  }
  const { id, method, params } = req;
  if (method === "abort") {
    const targetId = params?.id;
    const ctl = inflightFetches.get(targetId);
    if (ctl) ctl.abort();
    return;
  }
  if (method === "fetch") {
    void handleFetch(id, params);
    return;
  }
  const fn = handlers[method];
  if (!fn) {
    sendFrame({ id, error: { message: `unknown method: ${method}` } });
    return;
  }
  Promise.resolve()
    .then(() => fn(params))
    .then((result) => sendFrame({ id, result }))
    .catch((e) => sendFrame({ id, error: { message: safeString(e?.message ?? String(e), 500) } }));
});

rl.on("close", () => {
  for (const ctl of inflightFetches.values()) ctl.abort();
  process.exit(0);
});
