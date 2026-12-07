/** 平台主机与 env_domain 相同或互为子域名时，实例页面可能共享平台 Cookie 作用域。 */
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
