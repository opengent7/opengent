import { Link, useNavigate } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { readSSOInitiatorNonce } from "~/features/auth/crossTab";
import { getOIDCVerificationInfo, verifyOIDCEmail } from "~/features/auth/session";
import {
  completeSSORedirect,
  safeOIDCReturnTo,
  useStripLocationHash,
} from "~/features/auth/ssoRedirect";

export { safeOIDCReturnTo };

export function tokenFromHash(hash: string): string | undefined {
  return new URLSearchParams(hash.replace(/^#/, "")).get("token") || undefined;
}

async function runSSOVerify(args: {
  token: string;
  navigate: ReturnType<typeof useNavigate>;
  unconfirmedLogoutTitle: string;
  setError: (err: unknown) => void;
  setVerifying: (v: boolean) => void;
}): Promise<void> {
  try {
    const { mustChangePassword, returnTo } = await verifyOIDCEmail(args.token);
    await completeSSORedirect({
      mustChangePassword,
      returnTo,
      navigate: args.navigate,
      unconfirmedLogoutTitle: args.unconfirmedLogoutTitle,
    });
  } catch (err) {
    if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
    args.setError(err);
  } finally {
    args.setVerifying(false);
  }
}

export function SSOVerifyPage() {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [token] = useState(() => tokenFromHash(window.location.hash));
  const [tenantName, setTenantName] = useState<string>();
  const [initiatorNonceMismatch, setInitiatorNonceMismatch] = useState(false);
  const [loadingInfo, setLoadingInfo] = useState(Boolean(token));
  const [infoAttempt, setInfoAttempt] = useState(0);
  const latestAttemptRef = useRef(0);
  const [infoError, setInfoError] = useState<unknown>(null);
  const [verifying, setVerifying] = useState(false);
  const [error, setError] = useState<unknown>(null);

  useStripLocationHash();

  function retryInfo() {
    if (!token) return;
    setLoadingInfo(true);
    setInfoError(null);
    setInfoAttempt((attempt) => attempt + 1);
  }

  useEffect(() => {
    if (!token) return;
    latestAttemptRef.current = infoAttempt;
    let active = true;
    const isCurrent = () => active && latestAttemptRef.current === infoAttempt;
    void getOIDCVerificationInfo(token)
      .then((info) => {
        if (!isCurrent()) return;
        setTenantName(info.tenantName);
        if (info.initiatorNonce) {
          setInitiatorNonceMismatch(readSSOInitiatorNonce() !== info.initiatorNonce);
        } else {
          setInitiatorNonceMismatch(false);
        }
      })
      .catch((err: unknown) => {
        if (isCurrent()) setInfoError(err);
      })
      .finally(() => {
        if (isCurrent()) setLoadingInfo(false);
      });
    return () => {
      active = false;
    };
  }, [token, infoAttempt]);

  async function verify() {
    if (!token) return;
    setVerifying(true);
    setError(null);
    await runSSOVerify({
      token,
      navigate,
      unconfirmedLogoutTitle: t("login.previous_session_unconfirmed"),
      setError,
      setVerifying,
    });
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
              <Button variant="outline" disabled={loadingInfo} onClick={retryInfo}>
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
