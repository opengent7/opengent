import { useMutation } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";

export type NativeLoginRequest = {
  code_challenge: string;
  code_challenge_method: "S256";
  redirect_uri: string;
  state?: string;
};

/**
 * 桌面端登录（需求文档 §11.2 C3）：用户已在浏览器中登录平台，页面签发一次性授权码并跳回客户端
 * （`opengent://auth/callback?code=…`）。授权码由客户端用 PKCE 兑换令牌，令牌不经过浏览器。
 */
export function NativeLoginPage({ request }: { request: NativeLoginRequest }) {
  const { t } = useTranslation(["auth", "common"]);
  const authorize = useMutation({
    mutationFn: () => api.auth.createNativeAuthorization({ body: request }),
    onSuccess: (r) => window.location.assign(r.redirect_url),
  });
  // 只签发一次（开发模式下 effect 会执行两次）。
  const started = useRef(false);
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    authorize.mutate();
  }, [authorize]);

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
                  : t("auth:nativeLogin.description")}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {authorize.isPending ? (
              <p className="flex items-center gap-2 text-sm text-muted-foreground">
                <Spinner />
                {t("auth:nativeLogin.authorizing")}
              </p>
            ) : null}
            {authorize.isSuccess ? (
              <Button variant="outline" render={<a href={authorize.data.redirect_url} />}>
                {t("auth:nativeLogin.open")}
              </Button>
            ) : null}
            {authorize.isError && !mustChange ? <ErrorAlert error={authorize.error} /> : null}
            {mustChange ? (
              <Button render={<a href="/admin/change-password" />}>
                {t("auth:nativeLogin.goChangePassword")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}
