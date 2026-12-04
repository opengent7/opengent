import { zodResolver } from "@hookform/resolvers/zod";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import type { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signupErrorKey, signupSchema } from "~/features/auth/signup";
import { matchLocale } from "~/i18n";

export function SignupPage() {
  return <AuthLayout>{() => <SignupCard />}</AuthLayout>;
}

function SignupCard() {
  const { t, i18n } = useTranslation("auth");
  const [sent, setSent] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const schema = signupSchema({
    email: t("validation.email"),
    required: t("signup.required"),
    password: t("signup.passwordHelp"),
    slug: t("signup.slugHelp"),
  });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { email: "", name: "", password: "", tenant_name: "", tenant_slug: "" },
  });
  const submit = form.handleSubmit(async (values) => {
    setError(null);
    try {
      await api.auth.signup({ body: { ...values, locale: matchLocale(i18n.language) ?? "zh-CN" } });
      form.reset();
      setSent(true);
    } catch (err) {
      if (signupErrorKey(err) === "signup.errors.conflict")
        form.setError("tenant_slug", { message: t("signup.errors.conflict") });
      setError(err);
    }
  });
  const key = signupErrorKey(error);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("signup.title")}</CardTitle>
        <CardDescription>{t(sent ? "signup.checkEmail" : "signup.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {sent ? (
          <Alert>
            <AlertDescription>{t("signup.emailSent")}</AlertDescription>
          </Alert>
        ) : (
          <form noValidate onSubmit={submit}>
            <FieldGroup>
              {error ? (
                key ? (
                  <Alert variant="destructive">
                    <AlertDescription>{t(key)}</AlertDescription>
                  </Alert>
                ) : (
                  <ErrorAlert error={error} />
                )
              ) : null}
              {(["email", "name", "password", "tenant_name", "tenant_slug"] as const).map(
                (name) => (
                  <Field key={name} data-invalid={Boolean(form.formState.errors[name])}>
                    <FieldLabel htmlFor={`signup-${name}`}>{t(`signup.fields.${name}`)}</FieldLabel>
                    <Input
                      id={`signup-${name}`}
                      type={name === "password" ? "password" : name === "email" ? "email" : "text"}
                      autoComplete={
                        name === "password"
                          ? "new-password"
                          : name === "email"
                            ? "email"
                            : name === "name"
                              ? "name"
                              : "off"
                      }
                      aria-invalid={Boolean(form.formState.errors[name])}
                      {...form.register(name)}
                    />
                    <FieldError errors={[form.formState.errors[name]]} />
                  </Field>
                ),
              )}
              <Button type="submit" size="lg" disabled={form.formState.isSubmitting}>
                {form.formState.isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("signup.submit")}
              </Button>
            </FieldGroup>
          </form>
        )}
        <Button variant="link" nativeButton={false} render={<Link to="/login" />}>
          {t("signup.backToLogin")}
        </Button>
      </CardContent>
    </Card>
  );
}
