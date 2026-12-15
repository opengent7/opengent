import { Link, useNavigate } from "@tanstack/react-router";
import { useEffect, useLayoutEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { readSSOInitiatorNonce } from "~/features/auth/crossTab";
import { getOIDCVerificationInfo, verifyOIDCEmail } from "~/features/auth/session";

export function tokenFromHash(hash: string): string | undefined {
  return new URLSearchParams(hash.replace(/^#/, "")).get("token") || undefined;
}

function hasUnsafeReturnCharacter(value: string): boolean {
  for (const character of value) {
    const code = character.charCodeAt(0);
    if (code <= 0x1f || code === 0x7f || character === "\\") return true;
  }
  return false;
}

export function safeOIDCReturnTo(returnTo: string): string {
  return returnTo.length <= 1024 &&
    returnTo.startsWith("/") &&
    !returnTo.startsWith("//") &&
    !hasUnsafeReturnCharacter(returnTo)
    ? returnTo
    : "/";
}

/** 首次 SSO 邮箱验证。必须点击按钮才提交，避免邮件扫描器消费一次性令牌。 */
export function SSOVerifyPage() {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [token] = useState(() => tokenFromHash(window.location.hash));
  const [tenantName, setTenantName] = useState<string>();
  const [initiatorNonceMismatch, setInitiatorNonceMismatch] = useState(false);
  const [loadingInfo, setLoadingInfo] = useState(Boolean(token));
  const [infoError, setInfoError] = useState<unknown>(null);
  const [verifying, setVerifying] = useState(false);
  const [error, setError] = useState<unknown>(null);

  useLayoutEffect(() => {
    if (window.location.hash) {
      window.history.replaceState(
        window.history.state,
        "",
        `${window.location.pathname}${window.location.search}`,
      );
    }
  }, []);

  async function retryInfo() {
    if (!token) return;
    setLoadingInfo(true);
    setInfoError(null);
    try {
      const info = await getOIDCVerificationInfo(token);
      setTenantName(info.tenantName);
      if (info.initiatorNonce) {
        setInitiatorNonceMismatch(readSSOInitiatorNonce() !== info.initiatorNonce);
      } else {
        setInitiatorNonceMismatch(false);
      }
    } catch (err) {
      setInfoError(err);
    } finally {
      setLoadingInfo(false);
    }
  }

  useEffect(() => {
    if (!token) return;
    let active = true;
    void getOIDCVerificationInfo(token)
      .then((info) => {
        if (!active) return;
        setTenantName(info.tenantName);
        if (info.initiatorNonce) {
          setInitiatorNonceMismatch(readSSOInitiatorNonce() !== info.initiatorNonce);
        } else {
          setInitiatorNonceMismatch(false);
        }
      })
      .catch((err: unknown) => {
        if (active) setInfoError(err);
      })
      .finally(() => {
        if (active) setLoadingInfo(false);
      });
    return () => {
      active = false;
    };
  }, [token]);

  async function verify() {
    if (!token) return;
    setVerifying(true);
    setError(null);
    try {
      const { mustChangePassword, returnTo } = await verifyOIDCEmail(token);
      const destination = safeOIDCReturnTo(returnTo);
      // "/" 是 t3code Web 等站点根应用发起 SSO 时的合法返回地址（OpengentSignIn 传 return_to="/"），
      // 必须整页跳回站点根，不能当成 /admin 内路由处理。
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
    } catch (err) {
      if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
      setError(err);
    } finally {
      setVerifying(false);
    }
  }

  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>{t("ssoVerify.title")}</CardTitle>
            <CardDescription>
              {loadingInfo
                ? t("ssoVerify.loading")
                : tenantName
                  ? t("ssoVerify.description")
                  : t("ssoVerify.unavailable")}
              {tenantName ? (
                <span className="mt-1 block font-medium text-foreground">
                  {t("ssoVerify.tenant")}: {tenantName}
                </span>
              ) : null}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {token ? null : (
              <Alert variant="destructive">
                <AlertDescription>{t("ssoVerify.missing")}</AlertDescription>
              </Alert>
            )}
            {initiatorNonceMismatch ? (
              <Alert variant="destructive">
                <AlertDescription>{t("ssoVerify.wrongTab")}</AlertDescription>
              </Alert>
            ) : null}
            {infoError ? <ErrorAlert error={infoError} /> : null}
            {error ? <ErrorAlert error={error} /> : null}
            {infoError ? (
              <Button variant="outline" disabled={loadingInfo} onClick={() => void retryInfo()}>
                {loadingInfo ? <Spinner data-icon="inline-start" /> : null}
                {t("ssoVerify.retry")}
              </Button>
            ) : null}
            <Button
              size="lg"
              disabled={!token || loadingInfo || !tenantName || initiatorNonceMismatch || verifying}
              onClick={() => void verify()}
            >
              {loadingInfo || verifying ? <Spinner data-icon="inline-start" /> : null}
              {t("ssoVerify.confirm")}
            </Button>
            <Button variant="link" nativeButton={false} render={<Link to="/login" />}>
              {t("signup.backToLogin")}
            </Button>
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}
