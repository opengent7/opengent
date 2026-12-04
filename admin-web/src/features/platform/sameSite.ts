/**
 * 实例域名与平台是否同站（需求文档 §7.7）：env_domain 与平台主机相同，或其中一个是另一个的子域名时，实例页面可以读写平台
 * Cookie 的作用域，需要提示风险。
 */
export function sharesSite(publicURL: string, envDomain: string): boolean {
  let host: string;
  try {
    host = new URL(publicURL).hostname.toLowerCase();
  } catch {
    return false;
  }
  const env = envDomain.toLowerCase().replace(/^\*\./, "");
  if (!env || !host) return false;
  return host === env || host.endsWith(`.${env}`) || env.endsWith(`.${host}`);
}

function isLocalHost(host: string): boolean {
  const h = host.toLowerCase().replace(/^\[|\]$/g, "");
  return h === "localhost" || h.endsWith(".localhost") || h === "127.0.0.1" || h === "::1";
}

/**
 * 控制台地址已经对外公布（非本机回环），但实例环境域名仍停留在 localhost / *.localhost 时，
 * 外部桌面端与 Web 客户端无法解析实例地址，进入实例必败。
 */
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
