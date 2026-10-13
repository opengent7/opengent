/** 登录后返回的站内路径：只接受以单个 / 开头的相对路径，避免开放重定向。 */
export function safeRedirect(target: unknown): string {
  if (typeof target !== "string" || !target.startsWith("/") || target.startsWith("//")) return "/";
  if (target.startsWith("/login") || target.startsWith("/change-password")) return "/";
  return target;
}
