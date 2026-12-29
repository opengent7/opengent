import { createClient, OpenGentApiError } from "@opengent/sdk";

import { wrapFetchWithRetryAfter } from "~/api/queryClient";
import { withPlatformRefreshLock } from "~/features/auth/crossTab";
import { i18n } from "~/i18n";

let currentTenant: string | undefined;
let sessionExpiredHandler: (() => void) | undefined;
let sessionChangedHandler: (() => void) | undefined;

export function setCurrentTenant(slug: string | undefined): void {
  currentTenant = slug;
}

export function setSessionExpiredHandler(fn: (() => void) | undefined): void {
  sessionExpiredHandler = fn;
}

export function setSessionChangedHandler(fn: (() => void) | undefined): void {
  sessionChangedHandler = fn;
}

export const api = createClient({
  baseUrl: window.location.origin,
  credentials: "include",
  fetch: wrapFetchWithRetryAfter(),
  retry: { attempts: 1 },
  tenant: () => currentTenant,
  acceptLanguage: () => i18n.resolvedLanguage || i18n.language || undefined,
  onSessionExpired: () => sessionExpiredHandler?.(),
  onSessionChanged: () => (sessionChangedHandler ?? sessionExpiredHandler)?.(),
  withRefreshLock: withPlatformRefreshLock,
});

export { OpenGentApiError as ApiError };
