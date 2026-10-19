import { zodResolver } from "@hookform/resolvers/zod";
import { Link, useNavigate } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signIn, ssoLoginURL } from "~/features/auth/session";
import { signupOptionsQuery } from "~/features/auth/api";

type LoginPageProps = { redirectTo: string; ssoError?: string };

/** sso_error 来自地址栏，只识别服务端定义的原因，其余显示通用文案。 */
function ssoErrorMessageKey(reason: string) {
  switch (reason) {
    case "verification_required":
      return "login.sso_verification_required";
    case "verification_unavailable":
      return "login.sso_verification_unavailable";
    default:
      return "login.sso_failed";
  }
}
type LoginFormProps = { redirectTo: string };

export function LoginPage({ redirectTo, ssoError }: LoginPageProps) {
  const { t } = useTranslation("auth");
  const signup = useQuery(signupOptionsQuery());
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
              <Button variant="link" render={<Link to="/signup" />}>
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
      const { mustChangePassword } = await signIn(values.email.trim(), values.password);
      await navigate({ to: mustChangePassword ? "/change-password" : redirectTo });
    } catch (err) {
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
              onClick={() =>
                window.location.assign(ssoLoginURL(requiredTenant, `/admin${redirectTo}`))
              }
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
  const schema = z.object({ tenant: z.string().trim().min(1, t("validation.slug")) });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { tenant: "" },
  });
  const onSubmit = form.handleSubmit((values) => {
    // OIDC 回调后回到 Admin Web（挂在 /admin 下），再由登录页换取令牌。
    window.location.assign(ssoLoginURL(values.tenant, `/admin${redirectTo}`));
  });
  const { errors } = form.formState;
  return (
    <form onSubmit={onSubmit} noValidate>
      <FieldGroup>
        <Field data-invalid={Boolean(errors.tenant)}>
          <FieldLabel htmlFor="login-tenant">{t("login.tenant")}</FieldLabel>
          <Input
            id="login-tenant"
            placeholder={t("login.tenant_placeholder")}
            aria-invalid={Boolean(errors.tenant)}
            {...form.register("tenant")}
          />
          <FieldDescription>{t("login.sso_description")}</FieldDescription>
          <FieldError errors={[errors.tenant]} />
        </Field>
        <Button type="submit" size="lg" variant="outline">
          {t("login.sso_submit")}
        </Button>
      </FieldGroup>
    </form>
  );
}
