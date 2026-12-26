import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type FormEvent, useEffect, useRef, useState } from "react";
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
import { signupOptionsQuery } from "~/features/auth/api";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { safeOIDCReturnTo } from "~/features/auth/components/SSOVerifyPage";
import { signIn, startSSOLogin } from "~/features/auth/session";
import { ssoErrorMessageKey } from "~/features/auth/ssoError";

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

async function runPasswordSignIn(args: {
  email: string;
  password: string;
  redirectTo: string;
  unconfirmedLogoutTitle: string;
  navigate: ReturnType<typeof useNavigate>;
  setError: (err: unknown) => void;
  setIsSubmitting: (submitting: boolean) => void;
}): Promise<void> {
  try {
    const { mustChangePassword, unconfirmedPreviousLogout } = await signIn(
      args.email,
      args.password,
    );
    if (unconfirmedPreviousLogout) {
      toast.add({
        type: "warning",
        title: args.unconfirmedLogoutTitle,
      });
    }
    if (mustChangePassword) {
      await args.navigate({
        to: "/change-password",
        search: args.redirectTo !== "/" ? { redirect: args.redirectTo } : {},
      });
    } else {
      await args.navigate({ to: args.redirectTo });
    }
  } catch (err) {
    if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
    args.setError(err);
  } finally {
    args.setIsSubmitting(false);
  }
}

async function runSSOSignIn(args: {
  input: string;
  redirectTo: string;
  setNotFound: (v: boolean) => void;
  setError: (err: unknown) => void;
  setIsSubmitting: (submitting: boolean) => void;
}): Promise<void> {
  try {
    if (args.input.includes("@")) {
      try {
        const route = await api.auth.getSSORoute({ query: { email: args.input } });
        const url = await startSSOLogin(route.tenant_slug, `/admin${args.redirectTo}`);
        window.location.assign(url);
      } catch (err) {
        if (isApiError(err, "NOT_FOUND")) {
          args.setNotFound(true);
        } else {
          args.setError(err);
        }
      }
      return;
    }
    const url = await startSSOLogin(args.input, `/admin${args.redirectTo}`);
    window.location.assign(url);
  } finally {
    args.setIsSubmitting(false);
  }
}

function PasswordForm({ redirectTo }: LoginFormProps) {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [fieldErrors, setFieldErrors] = useState<{
    email?: { message: string };
    password?: { message: string };
  }>({});
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const onSubmit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const schema = z.object({
      email: z.email(t("validation.email")),
      password: z.string().min(1, t("validation.required")),
    });
    const parsed = schema.safeParse({ email, password });
    if (!parsed.success) {
      const next: { email?: { message: string }; password?: { message: string } } = {};
      for (const issue of parsed.error.issues) {
        const key = issue.path[0];
        if (key === "email" && !next.email) next.email = { message: issue.message };
        if (key === "password" && !next.password) next.password = { message: issue.message };
      }
      setFieldErrors(next);
      return;
    }
    setFieldErrors({});
    setError(null);
    setIsSubmitting(true);
    await runPasswordSignIn({
      email: parsed.data.email.trim(),
      password: parsed.data.password,
      redirectTo,
      unconfirmedLogoutTitle: t("login.previous_session_unconfirmed"),
      navigate,
      setError,
      setIsSubmitting,
    });
  };

  const requiredTenant =
    isApiError(error, "SSO_REQUIRED") && typeof error.details?.tenant_slug === "string"
      ? error.details.tenant_slug
      : undefined;
  return (
    <form onSubmit={(e) => void onSubmit(e)} noValidate>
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
        <Field data-invalid={Boolean(fieldErrors.email)}>
          <FieldLabel htmlFor="login-email">{t("login.email")}</FieldLabel>
          <Input
            id="login-email"
            type="email"
            autoComplete="username"
            autoFocus
            aria-invalid={Boolean(fieldErrors.email)}
            value={email}
            onChange={(e) => {
              setEmail(e.target.value);
              if (fieldErrors.email) setFieldErrors((prev) => ({ ...prev, email: undefined }));
            }}
          />
          <FieldError errors={[fieldErrors.email]} />
        </Field>
        <Field data-invalid={Boolean(fieldErrors.password)}>
          <FieldLabel htmlFor="login-password">{t("login.password")}</FieldLabel>
          <Input
            id="login-password"
            type="password"
            autoComplete="current-password"
            aria-invalid={Boolean(fieldErrors.password)}
            value={password}
            onChange={(e) => {
              setPassword(e.target.value);
              if (fieldErrors.password) {
                setFieldErrors((prev) => ({ ...prev, password: undefined }));
              }
            }}
          />
          <FieldError errors={[fieldErrors.password]} />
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
  const [tenant, setTenant] = useState("");
  const [tenantError, setTenantError] = useState<{ message: string } | undefined>(undefined);
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [notFound, setNotFound] = useState(false);

  const onSubmit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const schema = z.object({ tenant: z.string().trim().min(1, t("validation.slugOrEmail")) });
    const parsed = schema.safeParse({ tenant });
    if (!parsed.success) {
      setTenantError({ message: parsed.error.issues[0]?.message ?? t("validation.slugOrEmail") });
      return;
    }
    setTenantError(undefined);
    setError(null);
    setNotFound(false);
    setIsSubmitting(true);
    await runSSOSignIn({
      input: parsed.data.tenant.trim(),
      redirectTo,
      setNotFound,
      setError,
      setIsSubmitting,
    });
  };

  return (
    <form onSubmit={(e) => void onSubmit(e)} noValidate>
      <FieldGroup>
        {notFound ? (
          <Alert variant="destructive">
            <AlertDescription>{t("login.sso_email_not_found")}</AlertDescription>
          </Alert>
        ) : error ? (
          <ErrorAlert error={error} />
        ) : null}
        <Field data-invalid={Boolean(tenantError)}>
          <FieldLabel htmlFor="login-tenant">{t("login.tenant_or_email")}</FieldLabel>
          <Input
            id="login-tenant"
            autoComplete="username"
            placeholder={t("login.tenant_or_email_placeholder")}
            aria-invalid={Boolean(tenantError)}
            value={tenant}
            onChange={(e) => {
              setTenant(e.target.value);
              if (tenantError) setTenantError(undefined);
            }}
          />
          <FieldDescription>{t("login.sso_description")}</FieldDescription>
          <FieldError errors={[tenantError]} />
        </Field>
        <Button type="submit" size="lg" variant="outline" disabled={isSubmitting}>
          {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
          {t("login.sso_submit")}
        </Button>
      </FieldGroup>
    </form>
  );
}
