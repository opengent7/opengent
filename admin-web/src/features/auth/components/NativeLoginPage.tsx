import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { meQuery } from "~/features/auth/api";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signOut } from "~/features/auth/session";

export type NativeLoginRequest = {
  code_challenge: string;
  code_challenge_method: "S256";
  redirect_uri: string;
  state?: string;
};

/**
 * 桌面端登录（需求文档 §11.2 C3）：用户已在浏览器中登录平台，确认用哪个账号登录客户端后，页面签发一次性授权码并跳回客户端
 * （`opengent://auth/callback?code=…`）。授权码由客户端用 PKCE 兑换令牌，令牌不经过浏览器。
 * 不自动签发：浏览器里已登录的账号不一定是用户想在客户端使用的账号，"使用其他账号"先登出浏览器会话再回到这里。
 */
export function NativeLoginPage({ request }: { request: NativeLoginRequest }) {
  const { t } = useTranslation(["auth", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  // 路由内的地址（不含 /admin 基础路径），登录后回到这里。
  const here = useLocation({ select: (location) => location.href });
  const me = useQuery(meQuery());
  const authorize = useMutation({
    mutationFn: () => api.auth.createNativeAuthorization({ body: request }),
    onSuccess: (r) => window.location.assign(r.redirect_url),
  });
  const switchAccount = useMutation({
    mutationFn: async () => {
      await signOut();
      queryClient.clear();
    },
    onSettled: () => void navigate({ to: "/login", search: { redirect: here } }),
  });
  const email = me.data?.user.email;

  const mustChange = isApiError(authorize.error, "PASSWORD_CHANGE_REQUIRED");
  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>{t("auth:nativeLogin.title")}</CardTitle>
            <CardDescription>
              {authorize.isSuccess
                ? t("auth:nativeLogin.returned")
                : mustChange
                  ? t("auth:nativeLogin.changePassword")
                  : t("auth:nativeLogin.choose")}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {!authorize.isSuccess && !mustChange ? (
              <>
                <Button
                  disabled={email === undefined || authorize.isPending || switchAccount.isPending}
                  onClick={() => authorize.mutate()}
                >
                  {email === undefined
                    ? t("auth:nativeLogin.authorizing")
                    : t("auth:nativeLogin.continueAs", { email })}
                </Button>
                <Button
                  variant="outline"
                  disabled={authorize.isPending || switchAccount.isPending}
                  onClick={() => switchAccount.mutate()}
                >
                  {t("auth:nativeLogin.switchAccount")}
                </Button>
              </>
            ) : null}
            {authorize.isPending ? (
              <p className="flex items-center gap-2 text-sm text-muted-foreground">
                <Spinner />
                {t("auth:nativeLogin.authorizing")}
              </p>
            ) : null}
            {authorize.isSuccess ? (
              <Button
                variant="outline"
                nativeButton={false}
                render={<a href={authorize.data.redirect_url} />}
              >
                {t("auth:nativeLogin.open")}
              </Button>
            ) : null}
            {authorize.isError && !mustChange ? <ErrorAlert error={authorize.error} /> : null}
            {mustChange ? (
              <Button nativeButton={false} render={<a href="/admin/change-password" />}>
                {t("auth:nativeLogin.goChangePassword")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}
