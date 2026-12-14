import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { meQuery } from "~/features/auth/api";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signOutAndRedirect } from "~/features/auth/session";

export type NativeLoginRequest = {
  code_challenge: string;
  code_challenge_method: "S256";
  redirect_uri: string;
  state?: string;
};

/** 桌面端 PKCE 授权确认页：不自动签发授权码，须用户确认账号，避免把浏览器已有会话误授给客户端。 */
export function NativeLoginPage({ request }: { request: NativeLoginRequest }) {
  const { t } = useTranslation(["auth", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const here = useLocation({ select: (location) => location.href });
  const me = useQuery(meQuery());
  const authorize = useMutation({
    mutationFn: () => api.auth.createNativeAuthorization({ body: request }),
    onSuccess: (r) => window.location.assign(r.redirect_url),
  });
  const switchAccount = useMutation({
    mutationFn: () => signOutAndRedirect(queryClient, navigate, { redirect: here }),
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
              <Button
                nativeButton={false}
                render={<Link to="/change-password" search={{ redirect: here }} />}
              >
                {t("auth:nativeLogin.goChangePassword")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}
