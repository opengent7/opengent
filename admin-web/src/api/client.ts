import { createClient, OpenGentApiError } from "@opengent/sdk";

import { i18n } from "~/i18n";

let currentTenant: string | undefined;
let sessionExpiredHandler: (() => void) | undefined;

export function setCurrentTenant(slug: string | undefined): void {
  currentTenant = slug;
}

export function setSessionExpiredHandler(fn: (() => void) | undefined): void {
  sessionExpiredHandler = fn;
}

/** 同源 API 客户端：Access Token 仅存内存，Refresh Token 走 HttpOnly Cookie。 */
export const api = createClient({
  baseUrl: window.location.origin,
  credentials: "include",
  tenant: () => currentTenant,
  acceptLanguage: () => i18n.resolvedLanguage || i18n.language || undefined,
  onSessionExpired: () => sessionExpiredHandler?.(),
});

export { OpenGentApiError as ApiError };
