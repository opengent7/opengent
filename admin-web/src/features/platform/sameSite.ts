// UI 侧轻量同站提示用常见多段公共后缀表；严格权威校验以后端 Go golang.org/x/net/publicsuffix 为准。
const MULTI_PART_PUBLIC_SUFFIXES = new Set([
  "co.uk",
  "org.uk",
  "ac.uk",
  "gov.uk",
  "com.cn",
  "net.cn",
  "org.cn",
  "gov.cn",
  "com.au",
  "net.au",
  "org.au",
  "co.nz",
  "org.nz",
  "net.nz",
  "co.jp",
  "ne.jp",
  "or.jp",
  "co.kr",
  "com.hk",
  "com.tw",
  "com.sg",
  "com.br",
  "co.za",
  "co.in",
  "co.id",
  "com.mx",
  "com.ar",
  "com.tr",
  "com.my",
  "com.ph",
  "com.vn",
  "co.il",
  "com.ua",
  "com.pl",
]);

function registrableSite(hostname: string): string | null {
  const clean = hostname.replace(/\.+$/, "").toLowerCase();
  if (!clean || clean === "localhost" || clean.endsWith(".localhost")) return null;
  if (/^\d+(?:\.\d+){3}$/.test(clean) || clean.includes(":")) return null;
  const parts = clean.split(".").filter(Boolean);
  if (parts.length < 2) return null;
  const lastTwo = parts.slice(-2).join(".");
  if (MULTI_PART_PUBLIC_SUFFIXES.has(lastTwo)) {
    return parts.length >= 3 ? parts.slice(-3).join(".") : null;
  }
  return lastTwo;
}

/** 平台主机与 env_domain 相同、互为子域名或同属一个可注册站点时，实例页面可能共享平台 Cookie 作用域（PRD §7.7）。仅限 http(s) 来源；用于 UI 提示，权威判定以服务端为准。 */
export function sharesSite(publicURL: string, envDomain: string): boolean {
  let host: string;
  try {
    const parsed = new URL(publicURL.trim());
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return false;
    host = parsed.hostname.toLowerCase().replace(/\.+$/, "");
  } catch {
    return false;
  }
  const env = envDomain
    .trim()
    .toLowerCase()
    .replace(/^\*\./, "")
    .replace(/^\.+|\.+$/g, "");
  if (!env || !host) return false;
  if (host === env || host.endsWith(`.${env}`) || env.endsWith(`.${host}`)) return true;
  const hostSite = registrableSite(host);
  const envSite = registrableSite(env);
  return hostSite !== null && hostSite === envSite;
}

function isLocalHost(host: string): boolean {
  const h = host.toLowerCase().replace(/^\[|\]$/g, "");
  return h === "localhost" || h.endsWith(".localhost") || h === "127.0.0.1" || h === "::1";
}

/** 对外公布的控制台配 localhost env_domain 时，外部客户端无法解析实例地址。 */
export function envDomainIsLocalOnPublicSite(publicURL: string, envDomain: string): boolean {
  let host: string;
  try {
    host = new URL(publicURL).hostname.toLowerCase();
  } catch {
    return false;
  }
  const env = envDomain.trim().toLowerCase().replace(/^\*\./, "");
  if (!env || !host) return false;
  return !isLocalHost(host) && isLocalHost(env);
}
