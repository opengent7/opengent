import { zodResolver } from "@hookform/resolvers/zod";
import { CircleAlertIcon } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";

import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCreateSSHInstall, useSSHInstall } from "~/features/machines/api";
import {
  sshInstallBody,
  sshInstallSchema,
  type SSHInstallFormValues,
} from "~/features/machines/schema";

type SSHInstallFormProps = {
  tenant: string;
  targetId: string;
  active?: boolean;
  onBusyChange?: (busy: boolean) => void;
};

/** SSH 凭据只用于提交安装请求；安装进度与输出保存在租户隔离的查询缓存中。 */
export function SSHInstallForm({
  tenant,
  targetId,
  active = true,
  onBusyChange,
}: SSHInstallFormProps) {
  const { t } = useTranslation(["machines", "common"]);
  const id = useId();
  const [installId, setInstallId] = useState("");
  const [error, setError] = useState<unknown>(null);
  const create = useCreateSSHInstall(tenant, targetId);
  const install = useSSHInstall(tenant, targetId, installId);
  const form = useForm<SSHInstallFormValues>({
    resolver: zodResolver(sshInstallSchema),
    defaultValues: {
      host: "",
      port: 22,
      username: "",
      auth_method: "private_key",
      private_key: "",
      password: "",
      host_key_fingerprint: "",
      keep_credential: false,
    },
  });
  const authMethod = useWatch({ control: form.control, name: "auth_method" });
  const { errors, isSubmitting } = form.formState;
  const result = install.data;
  const busy = isSubmitting || result?.status === "pending" || result?.status === "running";
  const { resetField } = form;

  useEffect(() => {
    if (!active) {
      resetField("private_key");
      resetField("password");
    }
  }, [active, resetField]);

  useEffect(() => {
    onBusyChange?.(busy);
  }, [busy, onBusyChange]);

  async function submit(values: SSHInstallFormValues) {
    if (busy) return;
    setError(null);
    const body = sshInstallBody(values);
    // Clear both inputs immediately, including when the request fails.
    form.resetField("private_key");
    form.resetField("password");
    try {
      const created = await create.mutateAsync(body);
      setInstallId(created.id);
      toast.add({ type: "success", title: t("machines:sshInstall.started") });
    } catch (err) {
      if (isApiError(err, "INVALID_ARGUMENT") && err.details?.field === "host_key_fingerprint") {
        form.setError(
          "host_key_fingerprint",
          {
            message: body.host_key_fingerprint
              ? "machines:sshInstall.validation.fingerprint"
              : "machines:sshInstall.validation.fingerprintRequired",
          },
          { shouldFocus: true },
        );
      } else {
        setError(err);
      }
    } finally {
      // Detach the mutation observer so gcTime: 0 releases its credential variables.
      create.reset();
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <form onSubmit={form.handleSubmit(submit)} noValidate>
        <FieldSet disabled={busy}>
          <FieldGroup>
            <Field data-invalid={Boolean(errors.host)}>
              <FieldLabel htmlFor={`${id}-host`}>{t("machines:sshInstall.host")}</FieldLabel>
              <Input
                id={`${id}-host`}
                aria-required
                aria-invalid={Boolean(errors.host)}
                aria-describedby={errors.host ? `${id}-host-error` : undefined}
                {...form.register("host")}
              />
              {errors.host?.message ? (
                <FieldError id={`${id}-host-error`}>{t(errors.host.message as never)}</FieldError>
              ) : null}
            </Field>
            <Field data-invalid={Boolean(errors.port)}>
              <FieldLabel htmlFor={`${id}-port`}>{t("machines:sshInstall.port")}</FieldLabel>
              <Input
                id={`${id}-port`}
                type="number"
                aria-required
                min={1}
                max={65535}
                aria-invalid={Boolean(errors.port)}
                aria-describedby={errors.port ? `${id}-port-error` : undefined}
                {...form.register("port", { valueAsNumber: true })}
              />
              {errors.port?.message ? (
                <FieldError id={`${id}-port-error`}>{t(errors.port.message as never)}</FieldError>
              ) : null}
            </Field>
            <Field data-invalid={Boolean(errors.username)}>
              <FieldLabel htmlFor={`${id}-username`}>
                {t("machines:sshInstall.username")}
              </FieldLabel>
              <Input
                id={`${id}-username`}
                autoComplete="username"
                aria-required
                aria-invalid={Boolean(errors.username)}
                aria-describedby={errors.username ? `${id}-username-error` : undefined}
                {...form.register("username")}
              />
              {errors.username?.message ? (
                <FieldError id={`${id}-username-error`}>
                  {t(errors.username.message as never)}
                </FieldError>
              ) : null}
            </Field>
            <Field>
              <FieldLabel>{t("machines:sshInstall.authMethod")}</FieldLabel>
              <Controller
                control={form.control}
                name="auth_method"
                render={({ field }) => (
                  <ToggleGroup
                    variant="outline"
                    size="sm"
                    disabled={busy}
                    aria-label={t("machines:sshInstall.authMethod")}
                    value={[field.value]}
                    onValueChange={(values) => {
                      const next = values[0];
                      if (next !== "private_key" && next !== "password") return;
                      field.onChange(next);
                      form.resetField("private_key");
                      form.resetField("password");
                    }}
                  >
                    <ToggleGroupItem value="private_key">
                      {t("machines:sshInstall.privateKey")}
                    </ToggleGroupItem>
                    <ToggleGroupItem value="password">
                      {t("machines:sshInstall.password")}
                    </ToggleGroupItem>
                  </ToggleGroup>
                )}
              />
            </Field>
            <Field data-invalid={Boolean(errors[authMethod])}>
              <FieldLabel htmlFor={`${id}-credential`}>
                {t(
                  authMethod === "private_key"
                    ? "machines:sshInstall.privateKey"
                    : "machines:sshInstall.password",
                )}
              </FieldLabel>
              {authMethod === "private_key" ? (
                <Textarea
                  id={`${id}-credential`}
                  rows={4}
                  aria-required
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono text-xs"
                  aria-invalid={Boolean(errors.private_key)}
                  aria-describedby={errors.private_key ? `${id}-credential-error` : undefined}
                  {...form.register("private_key")}
                />
              ) : (
                <Input
                  id={`${id}-credential`}
                  type="password"
                  aria-required
                  autoComplete="new-password"
                  aria-invalid={Boolean(errors.password)}
                  aria-describedby={errors.password ? `${id}-credential-error` : undefined}
                  {...form.register("password")}
                />
              )}
              {errors[authMethod]?.message ? (
                <FieldError id={`${id}-credential-error`}>
                  {t(errors[authMethod].message as never)}
                </FieldError>
              ) : null}
            </Field>
            <Field data-invalid={Boolean(errors.host_key_fingerprint)}>
              <FieldLabel htmlFor={`${id}-fingerprint`}>
                {t("machines:sshInstall.fingerprint")}
              </FieldLabel>
              <Input
                id={`${id}-fingerprint`}
                className="font-mono"
                aria-invalid={Boolean(errors.host_key_fingerprint)}
                aria-describedby={
                  errors.host_key_fingerprint
                    ? `${id}-fingerprint-help ${id}-fingerprint-error`
                    : `${id}-fingerprint-help`
                }
                {...form.register("host_key_fingerprint")}
              />
              <FieldDescription id={`${id}-fingerprint-help`}>
                {t("machines:sshInstall.fingerprintHelp")}
              </FieldDescription>
              {errors.host_key_fingerprint?.message ? (
                <FieldError id={`${id}-fingerprint-error`}>
                  {t(errors.host_key_fingerprint.message as never)}
                </FieldError>
              ) : null}
            </Field>
            <Field orientation="horizontal">
              <Controller
                control={form.control}
                name="keep_credential"
                render={({ field }) => (
                  <Checkbox
                    id={`${id}-keep`}
                    checked={field.value}
                    onCheckedChange={field.onChange}
                    onBlur={field.onBlur}
                    disabled={busy}
                    aria-describedby={`${id}-keep-help`}
                  />
                )}
              />
              <FieldContent>
                <FieldLabel htmlFor={`${id}-keep`}>
                  {t("machines:sshInstall.keepCredential")}
                </FieldLabel>
                <FieldDescription id={`${id}-keep-help`}>
                  {t("machines:sshInstall.keepCredentialHelp")}
                </FieldDescription>
              </FieldContent>
            </Field>
            <Button type="submit" className="self-start" disabled={busy}>
              {busy ? <Spinner data-icon="inline-start" /> : null}
              {t("machines:sshInstall.submit")}
            </Button>
          </FieldGroup>
        </FieldSet>
      </form>
      {error ? <SSHInstallError error={error} /> : null}
      {install.error ? <SSHInstallError error={install.error} /> : null}
      {installId && install.isPending ? <Skeleton className="h-24" /> : null}
      {result ? (
        <div className="flex flex-col gap-3">
          <div className="flex items-center gap-2" role="status">
            <span className="text-xs text-muted-foreground">{t("machines:fields.status")}</span>
            <StatusBadge kind="operation" status={result.status} />
          </div>
          {result.host_key_fingerprint ? (
            <dl className="flex flex-col gap-1 text-xs">
              <dt className="text-muted-foreground">
                {t("machines:sshInstall.recordedFingerprint")}
              </dt>
              <dd className="break-all font-mono">{result.host_key_fingerprint}</dd>
            </dl>
          ) : null}
          {result.error ? (
            <Alert variant="destructive">
              <CircleAlertIcon />
              <AlertTitle>{t("machines:sshInstall.error")}</AlertTitle>
              <AlertDescription className="break-all">{result.error}</AlertDescription>
            </Alert>
          ) : null}
          <Field>
            <FieldLabel id={`${id}-output-label`}>{t("machines:sshInstall.output")}</FieldLabel>
            <pre
              role="region"
              aria-labelledby={`${id}-output-label`}
              tabIndex={0}
              className="max-h-64 overflow-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap break-all"
            >
              {result.output || t("machines:sshInstall.noOutput")}
            </pre>
          </Field>
        </div>
      ) : null}
    </div>
  );
}

function SSHInstallError({ error }: { error: unknown }) {
  const { t } = useTranslation("machines");
  const message = isApiError(error, "CONFLICT", "INVALID_STATE", "UNAVAILABLE")
    ? t(`sshInstall.errors.${error.code}` as never)
    : undefined;
  return <ErrorAlert error={error} message={message} />;
}
