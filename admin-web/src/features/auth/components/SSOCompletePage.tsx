import { Link, useNavigate } from "@tanstack/react-router";
import { useEffect, useLayoutEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { safeOIDCReturnTo } from "~/features/auth/components/SSOVerifyPage";
import {
  consumeUnconfirmedPreviousLogoutNotice,
  readSSOInitiatorNonce,
  stripSSOReturnNonce,
} from "~/features/auth/crossTab";
import { completeOIDCLogin } from "~/features/auth/session";

type CompletionResult = { mustChangePassword: boolean; returnTo: string };

const inFlightCompletions = new Map<string, Promise<CompletionResult>>();

function runCompletionOnce(code: string): Promise<CompletionResult> {
  let pending = inFlightCompletions.get(code);
  if (!pending) {
    pending = completeOIDCLogin(code);
    inFlightCompletions.set(code, pending);
    const cleanup = () => {
      // external: React StrictMode double-mounts effects in development and must observe the settled promise before clearing.
      queueMicrotask(() => {
        if (inFlightCompletions.get(code) === pending) {
          inFlightCompletions.delete(code);
        }
      });
    };
    void pending.then(cleanup, cleanup);
  }
  return pending;
}

export function completionParamsFromHash(hash: string): { code?: string; nonce?: string } {
  const params = new URLSearchParams(hash.replace(/^#/, ""));
  const code = params.get("code") || undefined;
  const nonce = params.get("nonce") || undefined;
  return { code, nonce };
}

export function SSOCompletePage() {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [initial] = useState(() => {
    const parsed = completionParamsFromHash(window.location.hash);
    const expectedNonce = readSSOInitiatorNonce();
    const mismatch = Boolean(
      parsed.code && (!parsed.nonce || !expectedNonce || expectedNonce !== parsed.nonce),
    );
    return { ...parsed, mismatch };
  });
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

  useEffect(() => {
    if (!initial.code || initial.mismatch) return;

    let active = true;
    void runCompletionOnce(initial.code)
      .then(async ({ mustChangePassword, returnTo }) => {
        if (!active) return;
        if (consumeUnconfirmedPreviousLogoutNotice()) {
          toast.add({
            type: "warning",
            title: t("login.previous_session_unconfirmed"),
          });
        }
        const destination = stripSSOReturnNonce(safeOIDCReturnTo(returnTo));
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
  }, [initial.code, initial.mismatch, navigate, t]);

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
