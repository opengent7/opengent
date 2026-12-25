import { zodResolver } from "@hookform/resolvers/zod";
import { Link } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import type { components } from "@opengent/sdk";
import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { tokenFromHash } from "~/features/auth/components/SSOVerifyPage";
import { useStripLocationHash } from "~/features/auth/ssoRedirect";
import { formatDateTime } from "~/lib/format";

type InvitationPreview = components["schemas"]["InvitationPreview"];

export function InvitePage() {
  const { t } = useTranslation("auth");
  const [token] = useState(() => tokenFromHash(window.location.hash));
  const [preview, setPreview] = useState<InvitationPreview>();
  const [acceptedTenant, setAcceptedTenant] = useState<string>();
  const [previewAttempt, setPreviewAttempt] = useState(0);
  const startedAttempt = useRef<number | undefined>(undefined);
  const mountedRef = useRef(false);
  const [loading, setLoading] = useState(Boolean(token));
  const [previewError, setPreviewError] = useState<unknown>(null);
  const [error, setError] = useState<unknown>(null);

  useStripLocationHash();

  useEffect(() => {
    if (!token) return;
    mountedRef.current = true;
    const attempt = previewAttempt;
    if (startedAttempt.current === attempt) {
      return () => {
        mountedRef.current = false;
      };
    }
    startedAttempt.current = attempt;
    void api.invitations
      .preview({ body: { token } })
      .then((value) => {
        if (mountedRef.current && startedAttempt.current === attempt) setPreview(value);
      })
      .catch((err: unknown) => {
        if (mountedRef.current && startedAttempt.current === attempt) setPreviewError(err);
      })
      .finally(() => {
        if (mountedRef.current && startedAttempt.current === attempt) setLoading(false);
      });
    return () => {
      mountedRef.current = false;
    };
  }, [token, previewAttempt]);

  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>{t("invite.title")}</CardTitle>
            <CardDescription>
              {loading
                ? t("invite.loading")
                : preview
                  ? t("invite.description", { tenant: preview.tenant_name })
                  : t("invite.unavailable")}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {!token ? (
              <Alert variant="destructive">
                <AlertDescription>{t("invite.missing")}</AlertDescription>
              </Alert>
            ) : null}
            {previewError ? <ErrorAlert error={previewError} /> : null}
            {previewError ? (
              <Button
                variant="outline"
                disabled={loading}
                onClick={() => {
                  setLoading(true);
                  setPreviewError(null);
                  setPreviewAttempt((attempt) => attempt + 1);
                }}
              >
                {loading ? <Spinner data-icon="inline-start" /> : null}
                {t("invite.retry")}
              </Button>
            ) : null}
            {acceptedTenant ? (
              <>
                <Alert>
                  <AlertDescription>
                    {t("invite.accepted", { email: preview?.email ?? "" })}
                  </AlertDescription>
                </Alert>
                <Button
                  nativeButton={false}
                  render={<Link to="/login" search={{ redirect: `/t/${acceptedTenant}` }} />}
                >
                  {t("invite.goToLogin")}
                </Button>
              </>
            ) : preview ? (
              <InviteForm
                token={token!}
                preview={preview}
                error={error}
                onError={setError}
                onAccepted={(tenantSlug) => setAcceptedTenant(tenantSlug)}
              />
            ) : null}
            <Button variant="link" nativeButton={false} render={<Link to="/login" />}>
              {t("invite.backToLogin")}
            </Button>
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}

type InviteFormProps = {
  token: string;
  preview: InvitationPreview;
  error: unknown;
  onError: (error: unknown) => void;
  onAccepted: (tenantSlug: string) => void;
};

function InviteForm({ token, preview, error, onError, onAccepted }: InviteFormProps) {
  const { t } = useTranslation("auth");
  const schema = z
    .object({
      name: z.string().trim().min(1, t("invite.validation.name")).max(100),
      password: z.string().min(12, t("validation.passwordLength")).max(256),
      confirm: z.string(),
    })
    .refine((v) => v.password === v.confirm, {
      path: ["confirm"],
      message: t("validation.passwordMismatch"),
    });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { name: "", password: "", confirm: "" },
  });

  const submit = form.handleSubmit(async (values) => {
    onError(null);
    try {
      const result = await api.invitations.accept({
        body: { token, name: values.name, password: values.password },
      });
      onAccepted(result.tenant_slug);
    } catch (err) {
      onError(err);
    }
  });
  const { errors, isSubmitting } = form.formState;
  return (
    <>
      <dl className="grid gap-2 rounded-md bg-muted/50 p-3 text-sm">
        <div className="flex justify-between gap-4">
          <dt className="text-muted-foreground">{t("invite.email")}</dt>
          <dd className="font-medium">{preview.email}</dd>
        </div>
        <div className="flex justify-between gap-4">
          <dt className="text-muted-foreground">{t("invite.role")}</dt>
          <dd className="font-medium">{t(`invite.roles.${preview.role}`)}</dd>
        </div>
        <div className="flex justify-between gap-4">
          <dt className="text-muted-foreground">{t("invite.expires")}</dt>
          <dd className="font-medium">{formatDateTime(preview.expires_at)}</dd>
        </div>
      </dl>
      <Alert>
        <AlertDescription>{t("invite.existingAccountHint")}</AlertDescription>
      </Alert>
      <form onSubmit={submit} noValidate>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field data-invalid={Boolean(errors.name)}>
            <FieldLabel htmlFor="invite-name">{t("invite.name")}</FieldLabel>
            <Input
              id="invite-name"
              autoComplete="name"
              aria-invalid={Boolean(errors.name)}
              {...form.register("name")}
            />
            <FieldError errors={[errors.name]} />
          </Field>
          <Field data-invalid={Boolean(errors.password)}>
            <FieldLabel htmlFor="invite-password">{t("invite.password")}</FieldLabel>
            <Input
              id="invite-password"
              type="password"
              autoComplete="new-password"
              aria-invalid={Boolean(errors.password)}
              {...form.register("password")}
            />
            <FieldDescription>{t("invite.passwordHelp")}</FieldDescription>
            <FieldError errors={[errors.password]} />
          </Field>
          <Field data-invalid={Boolean(errors.confirm)}>
            <FieldLabel htmlFor="invite-confirm">{t("invite.confirm")}</FieldLabel>
            <Input
              id="invite-confirm"
              type="password"
              autoComplete="new-password"
              aria-invalid={Boolean(errors.confirm)}
              {...form.register("confirm")}
            />
            <FieldError errors={[errors.confirm]} />
          </Field>
          <Button type="submit" size="lg" disabled={isSubmitting}>
            {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
            {t("invite.submit")}
          </Button>
        </FieldGroup>
      </form>
    </>
  );
}
