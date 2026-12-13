import { Link, useNavigate } from "@tanstack/react-router";
import { useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { tokenFromHash } from "~/features/auth/components/SSOVerifyPage";
import { verifySignup } from "~/features/auth/session";
import { meKeys } from "~/features/auth/api";

/** Consume the email token only after an explicit click, never during page load. */
export function SignupVerifyPage() {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [token] = useState(() => tokenFromHash(window.location.hash));
  const [pending, setPending] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  useLayoutEffect(() => {
    if (window.location.hash)
      window.history.replaceState(
        window.history.state,
        "",
        `${window.location.pathname}${window.location.search}`,
      );
  }, []);
  async function confirm() {
    if (!token || busy || pending) return;
    setBusy(true);
    setError(null);
    try {
      const result = await verifySignup(token);
      if (result.status === "pending_approval") setPending(true);
      else {
        queryClient.removeQueries({ queryKey: meKeys.all });
        await navigate({ to: "/t/$tenantSlug", params: { tenantSlug: result.tenant_slug } });
      }
    } catch (err) {
      if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>{t("signupVerify.title")}</CardTitle>
            <CardDescription>{t("signupVerify.description")}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {!token ? (
              <Alert variant="destructive">
                <AlertDescription>{t("signupVerify.missing")}</AlertDescription>
              </Alert>
            ) : null}
            {error ? <ErrorAlert error={error} /> : null}
            {pending ? (
              <Alert>
                <AlertDescription>{t("signupVerify.pending")}</AlertDescription>
              </Alert>
            ) : (
              <Button disabled={!token || busy} onClick={() => void confirm()}>
                {busy ? <Spinner data-icon="inline-start" /> : null}
                {t("signupVerify.confirm")}
              </Button>
            )}
            <Button variant="link" nativeButton={false} render={<Link to="/login" />}>
              {t("signup.backToLogin")}
            </Button>
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}
