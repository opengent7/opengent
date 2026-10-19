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

/** 使用邮件中的一次性令牌确认首次 OIDC 身份绑定；只由用户点击验证页按钮触发。 */
export async function verifyOIDCEmail(
  token: string,
): Promise<{ mustChangePassword: boolean; returnTo: string }> {
  const t = await api.auth.verifyOIDCEmail({ body: { token } });
  accept(t);
  return { mustChangePassword: t.must_change_password, returnTo: t.return_to };
}

/** 读取首次 OIDC 绑定的可信租户信息；此操作不会消费邮箱验证令牌。 */
export async function getOIDCVerificationInfo(token: string): Promise<{ tenantName: string }> {
  const info = await api.auth.getOIDCVerificationInfo({ body: { token } });
  return { tenantName: info.tenant_name };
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

/** 兑换注册验证令牌；approved 时服务端以 Cookie 下发 Refresh Token，与密码登录相同。 */
export async function verifySignup(token: string) {
  const result = await api.auth.verifySignup({ body: { token } });
  if (result.status === "approved") {
    if (!result.access_token) throw new Error("Incomplete signup session");
    accept({ access_token: result.access_token, must_change_password: false });
  }
  return result;
}
