import { createClient, OpenGentApiError } from "@opengent/sdk";

/** 当前租户（slug），由租户作用域路由设置，SDK 每次请求时读取并注入 X-OpenGent-Tenant（AGENTS.md §4.5）。 */
let currentTenant: string | undefined;

export function setCurrentTenant(slug: string | undefined): void {
  currentTenant = slug;
}

export function getCurrentTenant(): string | undefined {
  return currentTenant;
}

const sessionExpiredListeners = new Set<() => void>();

/** 会话失效（刷新令牌失败）时通知，壳层据此跳转登录页。 */
export function onSessionExpired(listener: () => void): () => void {
  sessionExpiredListeners.add(listener);
  return () => sessionExpiredListeners.delete(listener);
}

/**
 * 平台 API 客户端。Admin Web 与 API 同源：Access Token 只放在内存中，Refresh Token 在 HttpOnly Cookie 中
 * （credentials: "include"），刷新由 SDK 自动完成。
 */
export const api = createClient({
  baseUrl: window.location.origin,
  credentials: "include",
  tenant: () => currentTenant,
  onSessionExpired: () => {
    for (const l of sessionExpiredListeners) l();
  },
});

export { OpenGentApiError as ApiError };
