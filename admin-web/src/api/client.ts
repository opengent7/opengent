import { createClient, OpenGentApiError } from "@opengent/sdk";

let currentTenant: string | undefined;

export function setCurrentTenant(slug: string | undefined): void {
  currentTenant = slug;
}

/** 同源 API 客户端：Access Token 仅存内存，Refresh Token 走 HttpOnly Cookie。 */
export const api = createClient({
  baseUrl: window.location.origin,
  credentials: "include",
  tenant: () => currentTenant,
});

export { OpenGentApiError as ApiError };
