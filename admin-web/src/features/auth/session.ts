import { OpenGentApiError } from "@opengent/sdk";

import { api } from "~/api/client";
import { useShellStore } from "~/features/shell/store";

type TokenResponse = { access_token: string; must_change_password: boolean };

let restoring: Promise<boolean> | undefined;

function accept(t: TokenResponse): void {
  api.setTokens({ accessToken: t.access_token });
}

/** 内存无 Access Token 时用 Refresh Cookie 换取；并发调用共用一次刷新。 */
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

export async function signOut(): Promise<void> {
  try {
    await api.auth.logout({ body: {} });
  } finally {
    api.session.accessToken = undefined;
    useShellStore.getState().clearNavigationHistory();
  }
}

export function ssoLoginURL(tenantSlug: string, returnTo: string): string {
  const q = new URLSearchParams({ return_to: returnTo });
  return `/api/v1/auth/oidc/${encodeURIComponent(tenantSlug)}/authorize?${q.toString()}`;
}

export async function verifySignup(token: string) {
  const result = await api.auth.verifySignup({ body: { token } });
  if (result.status === "approved") {
    if (!result.access_token) throw new Error("Incomplete signup session");
    accept({ access_token: result.access_token, must_change_password: false });
  }
  return result;
}
