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
