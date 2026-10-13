import { OpenGentApiError } from "@opengent/sdk";

import { api } from "~/api/client";

/** 平台 API 的令牌响应（登录与刷新）。 */
type TokenResponse = { access_token: string; must_change_password: boolean };

let restoring: Promise<boolean> | undefined;

function accept(t: TokenResponse): void {
  api.setTokens({ accessToken: t.access_token });
}

/**
 * 确保有可用的 Access Token：内存中没有时用 Refresh Token Cookie 换取（页面刷新、OIDC 登录返回后）。
 * 并发调用共用一次刷新。返回是否已登录。
 */
export function restoreSession(): Promise<boolean> {
  if (api.session.accessToken) return Promise.resolve(true);
  restoring ??= api.auth
    .refreshToken({ body: {} })
    .then((t) => {
      accept(t);
      return true;
    })
    .catch((err: unknown) => {
      if (err instanceof OpenGentApiError && (err.status === 401 || err.status === 403)) {
        return false;
      }
      throw err;
    })
    .finally(() => {
      restoring = undefined;
    });
  return restoring;
}

/** 账号密码登录；Refresh Token 以 Cookie 下发。返回是否需要先修改初始密码。 */
export async function signIn(
  email: string,
  password: string,
): Promise<{ mustChangePassword: boolean }> {
  const t = await api.auth.login({
    body: { email, password, device: "Admin Web", refresh_token_delivery: "cookie" },
  });
  accept(t);
  return { mustChangePassword: t.must_change_password };
}

/** 登出：吊销登录会话并清除内存中的令牌（失败也清除本地状态）。 */
export async function signOut(): Promise<void> {
  try {
    await api.auth.logout({ body: {} });
  } finally {
    api.session.accessToken = undefined;
  }
}

/** 企业 SSO（租户 OIDC）登录地址；完成后回到 returnTo，再由 restoreSession 换取令牌。 */
export function ssoLoginURL(tenantSlug: string, returnTo: string): string {
  const q = new URLSearchParams({ return_to: returnTo });
  return `/api/v1/auth/oidc/${encodeURIComponent(tenantSlug)}/authorize?${q.toString()}`;
}
