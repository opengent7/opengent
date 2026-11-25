import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  API_KEY_RE,
  type GatewayAccount,
  type GatewayAccountLimits,
  MAX_ACCOUNT_CONCURRENCY,
  MAX_ACCOUNT_RPM,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type AccountDialogProps = {
  tenant: string;
  providerId: string;
  /** create：名称、API Key 与限额；edit：名称、状态与限额；rotate：只替换 API Key。 */
  mode: "create" | "edit" | "rotate";
  account: GatewayAccount | null;
  onClose: () => void;
};

/** 限额输入：留空表示平台默认值，否则为 0–max 的整数（0 为不限）。 */
const limitField = (max: number, message: string) =>
  z
    .string()
    .trim()
    .refine((v) => v === "" || (/^\d+$/.test(v) && Number(v) <= max), message);

const limitText = (v: number | undefined) => (v === undefined ? "" : String(v));
const limitValue = (v: string) => (v.trim() === "" ? undefined : Number(v.trim()));

/**
 * 自有供应商配置的 `api_key` 账户。API Key 只写不读：输入框为密码框、不回显，保存后对话框关闭、表单清空，列表只显示
 * 服务端返回的末 4 位（AGENTS.md §3.6）。新建与编辑时可以设置账户的调度限额（留空使用平台默认值，编辑时整体替换）。
 */
export function AccountDialog({ tenant, providerId, mode, account, onClose }: AccountDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const needsKey = mode !== "edit";
  const needsLabel = mode !== "rotate";
  const schema = z.object({
    account_label: needsLabel
      ? z
          .string()
          .trim()
          .min(1, t("modelGateway:validation.accountLabel"))
          .max(100, t("modelGateway:validation.accountLabel"))
      : z.string(),
    api_key: needsKey
      ? z
          .string()
          .trim()
          .min(1, t("modelGateway:validation.apiKey"))
          .regex(API_KEY_RE, t("modelGateway:validation.apiKeyFormat"))
      : z.string(),
    active: z.boolean(),
    max_concurrency: limitField(
      MAX_ACCOUNT_CONCURRENCY,
      t("modelGateway:validation.maxConcurrency"),
    ),
    max_rpm: limitField(MAX_ACCOUNT_RPM, t("modelGateway:validation.maxRpm")),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      account_label: account?.account_label ?? "",
      api_key: "",
      active: (account?.status ?? "active") !== "disabled",
      max_concurrency: limitText(account?.limits.max_concurrency),
      max_rpm: limitText(account?.limits.max_rpm),
    },
  });
  const { errors } = form.formState;
  const save = useApiMutation({
    mutationFn: (v: Values) => {
      const status = v.active ? ("active" as const) : ("disabled" as const);
      const limits: GatewayAccountLimits = {};
      const conc = limitValue(v.max_concurrency);
      const rpm = limitValue(v.max_rpm);
      if (conc !== undefined) limits.max_concurrency = conc;
      if (rpm !== undefined) limits.max_rpm = rpm;
      if (mode === "create") {
        return api.modelGateway.createAccount({
          path: { provider: providerId },
          body: {
            account_label: v.account_label,
            auth_kind: "api_key",
            api_key: v.api_key,
            status,
            limits,
          },
        });
      }
      const path = { provider: providerId, account: account!.id };
      return api.modelGateway.updateAccount({
        path,
        body:
          mode === "rotate"
            ? { api_key: v.api_key }
            : { account_label: v.account_label, status, limits },
      });
    },
    invalidate: [modelGatewayKeys.accounts(tenant, providerId)],
    success: (result) =>
      mode === "edit"
        ? t("modelGateway:accounts.updated")
        : t("modelGateway:accounts.keySaved", { last4: result.credential_last4 }),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => {
      // 不在内存中保留明文：清空表单再关闭。
      form.reset({
        account_label: "",
        api_key: "",
        active: true,
        max_concurrency: "",
        max_rpm: "",
      });
      onClose();
    },
  });
  const title =
    mode === "create"
      ? t("modelGateway:accounts.create")
      : mode === "rotate"
        ? t("modelGateway:accounts.rotateTitle", { name: account?.account_label ?? "" })
        : t("modelGateway:accounts.edit", { name: account?.account_label ?? "" });

  return (
    <Dialog open onOpenChange={(o) => !o && !save.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            {mode === "rotate"
              ? t("modelGateway:accounts.rotateDescription")
              : t("modelGateway:accounts.dialogDescription")}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            save.mutate(v, { onError: setError });
          })}
        >
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={gatewayErrorMessage(error, "accountSave")} />
            ) : null}
            {needsLabel ? (
              <Field data-invalid={Boolean(errors.account_label)}>
                <FieldLabel htmlFor="mga-label">
                  {t("modelGateway:accounts.fields.label")}
                </FieldLabel>
                <Input
                  id="mga-label"
                  autoFocus
                  aria-invalid={Boolean(errors.account_label)}
                  {...form.register("account_label")}
                />
                <FieldError errors={[errors.account_label]} />
              </Field>
            ) : null}
            {needsKey ? (
              <Field data-invalid={Boolean(errors.api_key)}>
                <FieldLabel htmlFor="mga-key">
                  {t("modelGateway:accounts.fields.apiKey")}
                </FieldLabel>
                <Input
                  id="mga-key"
                  type="password"
                  autoComplete="off"
                  autoFocus={!needsLabel}
                  placeholder={
                    account?.credential_last4
                      ? t("modelGateway:currentKey", { last4: account.credential_last4 })
                      : undefined
                  }
                  aria-invalid={Boolean(errors.api_key)}
                  {...form.register("api_key")}
                />
                <FieldDescription>{t("modelGateway:writeOnlyHelp")}</FieldDescription>
                <FieldError errors={[errors.api_key]} />
              </Field>
            ) : null}
            {needsLabel ? (
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={Boolean(errors.max_concurrency)}>
                  <FieldLabel htmlFor="mga-concurrency">
                    {t("modelGateway:accounts.fields.maxConcurrency")}
                  </FieldLabel>
                  <Input
                    id="mga-concurrency"
                    inputMode="numeric"
                    className="tabular-nums"
                    placeholder={t("modelGateway:accounts.limitDefault")}
                    aria-invalid={Boolean(errors.max_concurrency)}
                    {...form.register("max_concurrency")}
                  />
                  <FieldError errors={[errors.max_concurrency]} />
                </Field>
                <Field data-invalid={Boolean(errors.max_rpm)}>
                  <FieldLabel htmlFor="mga-rpm">
                    {t("modelGateway:accounts.fields.maxRpm")}
                  </FieldLabel>
                  <Input
                    id="mga-rpm"
                    inputMode="numeric"
                    className="tabular-nums"
                    placeholder={t("modelGateway:accounts.limitDefault")}
                    aria-invalid={Boolean(errors.max_rpm)}
                    {...form.register("max_rpm")}
                  />
                  <FieldError errors={[errors.max_rpm]} />
                </Field>
                <FieldDescription className="sm:col-span-2">
                  {t("modelGateway:accounts.limitsHelp")}
                </FieldDescription>
              </div>
            ) : null}
            {needsLabel ? (
              <Field orientation="horizontal">
                <Controller
                  control={form.control}
                  name="active"
                  render={({ field }) => (
                    <Switch
                      id="mga-active"
                      checked={field.value}
                      onCheckedChange={field.onChange}
                    />
                  )}
                />
                <FieldLabel htmlFor="mga-active">
                  {t("modelGateway:accounts.fields.enabled")}
                </FieldLabel>
              </Field>
            ) : null}
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button type="button" variant="outline" disabled={save.isPending} onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {mode === "rotate" ? t("modelGateway:accounts.rotate") : t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
