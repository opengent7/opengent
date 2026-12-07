import { createClient, OpenGentApiError } from "@opengent/sdk";

let currentTenant: string | undefined;

export function setCurrentTenant(slug: string | undefined): void {
  currentTenant = slug;
}

export function getCurrentTenant(): string | undefined {
  return currentTenant;
}

const sessionExpiredListeners = new Set<() => void>();

export function onSessionExpired(listener: () => void): () => void {
  sessionExpiredListeners.add(listener);
  return () => sessionExpiredListeners.delete(listener);
}

/** 同源 API 客户端：Access Token 仅存内存，Refresh Token 走 HttpOnly Cookie。 */
export const api = createClient({
  baseUrl: window.location.origin,
  credentials: "include",
  tenant: () => currentTenant,
  onSessionExpired: () => {
    for (const l of sessionExpiredListeners) l();
  },
});

export { OpenGentApiError as ApiError };
