import { zodResolver } from "@hookform/resolvers/zod";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { apiTokenKeys } from "~/features/api-tokens/api";
import { meKeys, meQuery } from "~/features/auth/api";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signOutAndRedirect } from "~/features/auth/session";

export const MIN_PASSWORD_LENGTH = 12;

type ChangePasswordPageProps = { forced: boolean; redirectTo?: string };
type ChangePasswordCardProps = { forced: boolean; inShell?: boolean; redirectTo?: string };

export function AccountPasswordPage() {
  const { t } = useTranslation("auth");
  return (
    <div className="flex max-w-lg flex-col gap-6">
      <PageHeader title={t("changePassword.title")} description={t("changePassword.description")} />
      <ChangePasswordFormCard forced={false} inShell />
    </div>
  );
}

export function ChangePasswordPage({ forced, redirectTo = "/" }: ChangePasswordPageProps) {
  return (
    <AuthLayout>
      {() => <ChangePasswordFormCard forced={forced} redirectTo={redirectTo} />}
    </AuthLayout>
  );
}

export function ChangePasswordFormCard({
  forced,
  inShell = false,
  redirectTo = "/",
}: ChangePasswordCardProps) {
  const { t } = useTranslation(["auth", "common"]);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [error, setError] = useState<unknown>(null);
  const schema = z
    .object({
      current: z.string().min(1, t("auth:validation.required")),
      next: z.string().min(MIN_PASSWORD_LENGTH, t("auth:validation.passwordLength")).max(256),
      confirm: z.string(),
    })
    .refine((v) => v.next === v.confirm, {
      path: ["confirm"],
      message: t("auth:validation.passwordMismatch"),
    })
    .refine((v) => v.next !== v.current, {
      path: ["next"],
      message: t("auth:validation.passwordSame"),
    });
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { current: "", next: "", confirm: "" },
  });

  const onSubmit = form.handleSubmit(async (v) => {
    setError(null);
    try {
      await api.me.changeMyPassword({
        body: { current_password: v.current, new_password: v.next },
      });
      // 重新读取当前用户：壳层的 beforeLoad 用缓存判断是否仍需改密；同时刷新被服务端吊销的其他会话与 API Token 列表。
      const refreshed = await queryClient.fetchQuery({ ...meQuery(), staleTime: 0 });
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: meKeys.sessions() }),
        queryClient.invalidateQueries({ queryKey: apiTokenKeys.list(refreshed.user.id) }),
      ]);
      toast.add({ title: t("auth:changePassword.success"), type: "success" });
      if (inShell) {
        form.reset();
      } else {
        await navigate({ to: redirectTo });
      }
    } catch (err) {
      setError(err);
    }
  });

  const onSignOut = () => signOutAndRedirect(queryClient, navigate);

  const { errors, isSubmitting } = form.formState;
  return (
    <Card>
      <form onSubmit={onSubmit} noValidate>
        {inShell ? null : (
          <CardHeader>
            <CardTitle>{t("auth:changePassword.title")}</CardTitle>
            <CardDescription>
              {forced ? t("auth:changePassword.forced") : t("auth:changePassword.description")}
            </CardDescription>
          </CardHeader>
        )}
        <CardContent className={inShell ? "pt-6" : undefined}>
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field data-invalid={Boolean(errors.current)}>
              <FieldLabel htmlFor="pw-current">{t("auth:changePassword.current")}</FieldLabel>
              <Input
                id="pw-current"
                type="password"
                autoComplete="current-password"
                autoFocus
                aria-invalid={Boolean(errors.current)}
                {...form.register("current")}
              />
              <FieldError errors={[errors.current]} />
            </Field>
            <Field data-invalid={Boolean(errors.next)}>
              <FieldLabel htmlFor="pw-new">{t("auth:changePassword.new")}</FieldLabel>
              <Input
                id="pw-new"
                type="password"
                autoComplete="new-password"
                aria-invalid={Boolean(errors.next)}
                {...form.register("next")}
              />
              <FieldDescription>{t("auth:changePassword.hint")}</FieldDescription>
              <FieldError errors={[errors.next]} />
            </Field>
            <Field data-invalid={Boolean(errors.confirm)}>
              <FieldLabel htmlFor="pw-confirm">{t("auth:changePassword.confirm")}</FieldLabel>
              <Input
                id="pw-confirm"
                type="password"
                autoComplete="new-password"
                aria-invalid={Boolean(errors.confirm)}
                {...form.register("confirm")}
              />
              <FieldError errors={[errors.confirm]} />
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className={inShell ? "justify-end gap-2" : "flex justify-between gap-2"}>
          {inShell ? null : forced ? (
            <Button type="button" variant="ghost" onClick={onSignOut}>
              {t("common:actions.signOut")}
            </Button>
          ) : (
            <Button type="button" variant="ghost" onClick={() => void navigate({ to: "/" })}>
              {t("common:actions.cancel")}
            </Button>
          )}
          <Button type="submit" disabled={isSubmitting}>
            {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
            {t("auth:changePassword.submit")}
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}
