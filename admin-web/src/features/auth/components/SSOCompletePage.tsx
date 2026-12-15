import { Link, useNavigate } from "@tanstack/react-router";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { safeOIDCReturnTo } from "~/features/auth/components/SSOVerifyPage";
import { readSSOInitiatorNonce } from "~/features/auth/crossTab";
import { completeOIDCLogin } from "~/features/auth/session";

export function completionParamsFromHash(hash: string): { code?: string; nonce?: string } {
  const params = new URLSearchParams(hash.replace(/^#/, ""));
  const code = params.get("code") || undefined;
  const nonce = params.get("nonce") || undefined;
  return { code, nonce };
}

/** SSO v2 两段登录完成页：读取 fragment 中的 code/nonce，立即清除 URL fragment，核对同标签页 initiator_nonce 后原子换取会话。 */
export function SSOCompletePage() {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [initial] = useState(() => {
    const parsed = completionParamsFromHash(window.location.hash);
    const expectedNonce = readSSOInitiatorNonce();
    const mismatch = Boolean(
      parsed.code && parsed.nonce && (!expectedNonce || expectedNonce !== parsed.nonce),
    );
    return { ...parsed, mismatch };
  });
  const [error, setError] = useState<unknown>(null);
  const startedRef = useRef(false);

  useLayoutEffect(() => {
    if (window.location.hash) {
      window.history.replaceState(
        window.history.state,
        "",
        `${window.location.pathname}${window.location.search}`,
      );
    }
  }, []);

  useEffect(() => {
    if (startedRef.current) return;
    if (!initial.code || initial.mismatch) return;
    startedRef.current = true;

    let active = true;
    void completeOIDCLogin(initial.code)
      .then(async ({ mustChangePassword, returnTo }) => {
        if (!active) return;
        const destination = safeOIDCReturnTo(returnTo);
        const adminRoutePath =
          destination === "/admin" || destination.startsWith("/admin/")
            ? destination.slice("/admin".length) || "/"
            : undefined;
        if (mustChangePassword) {
          await navigate({
            to: "/change-password",
            search: adminRoutePath && adminRoutePath !== "/" ? { redirect: adminRoutePath } : {},
          });
          return;
        }
        if (adminRoutePath !== undefined) {
          await navigate({ to: adminRoutePath as "/" });
          return;
        }
        window.location.assign(destination);
      })
      .catch((err: unknown) => {
        if (!active) return;
        if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
        setError(err);
      });
    return () => {
      active = false;
    };
  }, [initial.code, initial.mismatch, navigate]);

  const missingCode = !initial.code;
  const mismatch = initial.mismatch;
  const failed = missingCode || mismatch || Boolean(error);

  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>{t("ssoComplete.title")}</CardTitle>
            <CardDescription>
              {failed ? t("ssoComplete.failed") : t("ssoComplete.completing")}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {!failed ? (
              <div className="flex items-center gap-2 text-sm text-muted-foreground">
                <Spinner />
                <span>{t("ssoComplete.completing")}</span>
              </div>
            ) : null}
            {missingCode ? (
              <Alert variant="destructive">
                <AlertDescription>{t("ssoComplete.missing")}</AlertDescription>
              </Alert>
            ) : null}
            {mismatch ? (
              <Alert variant="destructive">
                <AlertDescription>{t("ssoComplete.wrongTab")}</AlertDescription>
              </Alert>
            ) : null}
            {error ? <ErrorAlert error={error} /> : null}
            {failed ? (
              <Button variant="link" nativeButton={false} render={<Link to="/login" />}>
                {t("signup.backToLogin")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}
