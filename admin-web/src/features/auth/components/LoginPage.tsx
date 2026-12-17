import { zodResolver } from "@hookform/resolvers/zod";
import { Link, useNavigate } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { toast } from "~/components/ui/toast";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { safeOIDCReturnTo } from "~/features/auth/components/SSOVerifyPage";
import { signIn, startSSOLogin } from "~/features/auth/session";
import { ssoErrorMessageKey } from "~/features/auth/ssoError";
import { signupOptionsQuery } from "~/features/auth/api";

type LoginPageProps = {
  redirectTo: string;
  ssoError?: string;
  ssoTenant?: string;
  ssoReturnTo?: string;
};

type LoginFormProps = { redirectTo: string };

export function LoginPage({ redirectTo, ssoError, ssoTenant, ssoReturnTo }: LoginPageProps) {
  const { t } = useTranslation("auth");
  const signup = useQuery(signupOptionsQuery());
  const autoSSORef = useRef(false);

  useEffect(() => {
    if (!ssoTenant || autoSSORef.current) return;
    autoSSORef.current = true;
    const targetReturn = ssoReturnTo ? safeOIDCReturnTo(ssoReturnTo) : `/admin${redirectTo}`;
    void startSSOLogin(ssoTenant, targetReturn).then((url) => {
      window.location.assign(url);
    });
  }, [redirectTo, ssoReturnTo, ssoTenant]);
  return (
    <AuthLayout>
      {(product) => (
        <Card>
          <CardHeader>
            <CardTitle>{t("login.title")}</CardTitle>
            <CardDescription>{t("login.description", { product })}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {ssoError ? (
              <Alert variant={ssoError === "verification_required" ? "default" : "destructive"}>
                <AlertDescription>{t(ssoErrorMessageKey(ssoError))}</AlertDescription>
              </Alert>
            ) : null}
            <Tabs defaultValue="password">
              <TabsList className="w-full">
                <TabsTrigger value="password">{t("login.password_tab")}</TabsTrigger>
                <TabsTrigger value="sso">{t("login.sso_tab")}</TabsTrigger>
              </TabsList>
              <TabsContent value="password" className="pt-4">
                <PasswordForm redirectTo={redirectTo} />
              </TabsContent>
              <TabsContent value="sso" className="pt-4">
                <SSOForm redirectTo={redirectTo} />
              </TabsContent>
            </Tabs>
            {signup.data && signup.data.mode !== "disabled" ? (
              <Button variant="link" nativeButton={false} render={<Link to="/signup" />}>
                {t("signup.title")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}

function PasswordForm({ redirectTo }: LoginFormProps) {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({
    email: z.email(t("validation.email")),
    password: z.string().min(1, t("validation.required")),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { email: "", password: "" },
  });

  const onSubmit = form.handleSubmit(async (values) => {
    setError(null);
    try {
      const { mustChangePassword, unconfirmedPreviousLogout } = await signIn(
        values.email.trim(),
        values.password,
      );
      if (unconfirmedPreviousLogout) {
        toast.add({
          type: "warning",
          title: t("login.previous_session_unconfirmed"),
        });
      }
      if (mustChangePassword) {
        await navigate({
          to: "/change-password",
          search: redirectTo !== "/" ? { redirect: redirectTo } : {},
        });
      } else {
        await navigate({ to: redirectTo });
      }
    } catch (err) {
      if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
      setError(err);
    }
  });

  const requiredTenant =
    isApiError(error, "SSO_REQUIRED") && typeof error.details?.tenant_slug === "string"
      ? error.details.tenant_slug
      : undefined;
  const { errors, isSubmitting } = form.formState;
  return (
    <form onSubmit={onSubmit} noValidate>
      <FieldGroup>
        {requiredTenant ? (
          <Alert>
            <AlertDescription>
              {t("login.sso_required", { tenant: requiredTenant })}
            </AlertDescription>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                void startSSOLogin(requiredTenant, `/admin${redirectTo}`).then((url) => {
                  window.location.assign(url);
                });
              }}
            >
              {t("login.sso_required_button", { tenant: requiredTenant })}
            </Button>
          </Alert>
        ) : error ? (
          <ErrorAlert error={error} />
        ) : null}
        <Field data-invalid={Boolean(errors.email)}>
          <FieldLabel htmlFor="login-email">{t("login.email")}</FieldLabel>
          <Input
            id="login-email"
            type="email"
            autoComplete="username"
            autoFocus
            aria-invalid={Boolean(errors.email)}
            {...form.register("email")}
          />
          <FieldError errors={[errors.email]} />
        </Field>
        <Field data-invalid={Boolean(errors.password)}>
          <FieldLabel htmlFor="login-password">{t("login.password")}</FieldLabel>
          <Input
            id="login-password"
            type="password"
            autoComplete="current-password"
            aria-invalid={Boolean(errors.password)}
            {...form.register("password")}
          />
          <FieldError errors={[errors.password]} />
        </Field>
        <Button type="submit" size="lg" disabled={isSubmitting}>
          {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
          {t("login.submit")}
        </Button>
      </FieldGroup>
    </form>
  );
}

function SSOForm({ redirectTo }: LoginFormProps) {
  const { t } = useTranslation("auth");
  const [error, setError] = useState<unknown>(null);
  const [notFound, setNotFound] = useState(false);
  const schema = z.object({ tenant: z.string().trim().min(1, t("validation.slugOrEmail")) });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { tenant: "" },
  });
  const onSubmit = form.handleSubmit(async (values) => {
    setError(null);
    setNotFound(false);
    const input = values.tenant.trim();
    if (input.includes("@")) {
      try {
        const route = await api.auth.getSSORoute({ query: { email: input } });
        const url = await startSSOLogin(route.tenant_slug, `/admin${redirectTo}`);
        window.location.assign(url);
      } catch (err) {
        if (isApiError(err, "NOT_FOUND")) {
          setNotFound(true);
        } else {
          setError(err);
        }
      }
      return;
    }
    const url = await startSSOLogin(input, `/admin${redirectTo}`);
    window.location.assign(url);
  });
  const { errors, isSubmitting } = form.formState;
  return (
    <form onSubmit={onSubmit} noValidate>
      <FieldGroup>
        {notFound ? (
          <Alert variant="destructive">
            <AlertDescription>{t("login.sso_email_not_found")}</AlertDescription>
          </Alert>
        ) : error ? (
          <ErrorAlert error={error} />
        ) : null}
        <Field data-invalid={Boolean(errors.tenant)}>
          <FieldLabel htmlFor="login-tenant">{t("login.tenant_or_email")}</FieldLabel>
          <Input
            id="login-tenant"
            autoComplete="username"
            placeholder={t("login.tenant_or_email_placeholder")}
            aria-invalid={Boolean(errors.tenant)}
            {...form.register("tenant")}
          />
          <FieldDescription>{t("login.sso_description")}</FieldDescription>
          <FieldError errors={[errors.tenant]} />
        </Field>
        <Button type="submit" size="lg" variant="outline" disabled={isSubmitting}>
          {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
          {t("login.sso_submit")}
        </Button>
      </FieldGroup>
    </form>
  );
}
