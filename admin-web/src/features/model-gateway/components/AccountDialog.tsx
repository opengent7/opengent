import { zodResolver } from "@hookform/resolvers/zod";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import {
  API_KEY_RE,
  type GatewayAccount,
  type GatewayAccountLimits,
  MAX_ACCOUNT_CONCURRENCY,
  MAX_ACCOUNT_RPM,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { parseBulkApiKeys } from "~/features/model-gateway/modelFamilies";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

type AccountDialogProps = {
  tenant: string;
  providerId: string;
  mode: "create" | "edit" | "rotate";
  account: GatewayAccount | null;
  onClose: () => void;
};

const limitField = (max: number, message: string) =>
  z
    .string()
    .trim()
    .refine((v) => v === "" || (/^\d+$/.test(v) && Number(v) <= max), message);

const limitText = (v: number | undefined) => (v === undefined ? "" : String(v));
const limitValue = (v: string) => (v.trim() === "" ? undefined : Number(v.trim()));

export function isValidServiceTokenJson(raw: string): boolean {
  try {
    const parsed: unknown = JSON.parse(raw);
    return (
      typeof parsed === "object" &&
      parsed !== null &&
      !Array.isArray(parsed) &&
      Object.keys(parsed as Record<string, unknown>).length > 0
    );
  } catch {
    return false;
  }
}

async function createBulkGatewayAccounts(args: {
  tenant: string;
  providerId: string;
  accountLabel: string;
  keys: string[];
  status: "active" | "disabled";
  limits: GatewayAccountLimits;
  queryClient: ReturnType<typeof useQueryClient>;
}): Promise<{ account: GatewayAccount; count: number }> {
  let created = 0;
  try {
    const accounts = await mapWithConcurrency(
      args.keys,
      DEFAULT_BULK_CONCURRENCY,
      async (apiKey, i) => {
        const account = await api.modelGateway.createAccount({
          headers: { "X-OpenGent-Tenant": args.tenant },
          path: { provider: args.providerId },
          body: {
            account_label: `${args.accountLabel} #${i + 1}`.slice(0, 100),
            auth_kind: "api_key",
            api_key: apiKey,
            status: args.status,
            limits: args.limits,
          },
        });
        created += 1;
        return account;
      },
    );
    return { account: accounts[accounts.length - 1]!, count: accounts.length };
  } catch (err) {
    if (created > 0) {
      void args.queryClient.invalidateQueries({
        queryKey: modelGatewayKeys.accounts(args.tenant, args.providerId),
      });
    }
    throw err;
  }
}

export function AccountDialog({ tenant, providerId, mode, account, onClose }: AccountDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [error, setError] = useState<unknown>(null);
  const [bulkMode, setBulkMode] = useState(false);
  const [serviceTokenMode, setServiceTokenMode] = useState(account?.auth_kind === "service_token");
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
      ? serviceTokenMode
        ? z
            .string()
            .trim()
            .min(2, t("modelGateway:validation.apiKey"))
            .max(16384, t("modelGateway:validation.serviceTokenJson"))
            .refine(isValidServiceTokenJson, t("modelGateway:validation.serviceTokenJson"))
        : mode === "create"
          ? z
              .string()
              .trim()
              .min(1, t("modelGateway:validation.apiKey"))
              .refine((v) => {
                const keys = parseBulkApiKeys(v);
                return (
                  keys.length > 0 && keys.length <= 50 && keys.every((k) => API_KEY_RE.test(k))
                );
              }, t("modelGateway:validation.apiKeyFormat"))
          : z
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
        if (serviceTokenMode) {
          return api.modelGateway
            .createAccount({
              headers: { "X-OpenGent-Tenant": tenant },
              path: { provider: providerId },
              body: {
                account_label: v.account_label,
                auth_kind: "service_token",
                api_key: v.api_key.trim(),
                status,
                limits,
              },
            })
            .then((created) => ({ account: created, count: 1 }));
        }
        const keys = parseBulkApiKeys(v.api_key);
        if (keys.length > 1) {
          return createBulkGatewayAccounts({
            tenant,
            providerId,
            accountLabel: v.account_label,
            keys,
            status,
            limits,
            queryClient,
          });
        }
        return api.modelGateway
          .createAccount({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { provider: providerId },
            body: {
              account_label: v.account_label,
              auth_kind: "api_key",
              api_key: keys[0] ?? v.api_key,
              status,
              limits,
            },
          })
          .then((created) => ({ account: created, count: 1 }));
      }
      const path = { provider: providerId, account: account!.id };
      return api.modelGateway
        .updateAccount({
          headers: { "X-OpenGent-Tenant": tenant },
          path,
          body:
            mode === "rotate"
              ? { api_key: v.api_key }
              : { account_label: v.account_label, status, limits },
        })
        .then((updated) => ({ account: updated, count: 1 }));
    },
    invalidate: [
      modelGatewayKeys.accounts(tenant, providerId),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (result) =>
      mode === "edit"
        ? t("modelGateway:accounts.updated")
        : result.count > 1
          ? t("modelGateway:providerEditor.bulkKeysAdded", { count: result.count })
          : t("modelGateway:accounts.keySaved", { last4: result.account.credential_last4 }),
    toastError: false,
    onSuccess: () => {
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

  const guard = useDirtyGuard({
    dirty: form.formState.isDirty,
    blocked: save.isPending,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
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
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel htmlFor="mga-key">
                    {t("modelGateway:accounts.fields.apiKey")}
                  </FieldLabel>
                  {mode === "create" ? (
                    <div className="flex items-center gap-1">
                      <Button
                        type="button"
                        variant={serviceTokenMode ? "secondary" : "ghost"}
                        size="xs"
                        onClick={() => {
                          setServiceTokenMode((s) => !s);
                          setBulkMode(false);
                        }}
                      >
                        {t("modelGateway:accounts.serviceTokenMode")}
                      </Button>
                      {!serviceTokenMode ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="xs"
                          onClick={() => setBulkMode((b) => !b)}
                        >
                          {bulkMode
                            ? t("modelGateway:accounts.singleMode")
                            : t("modelGateway:accounts.bulkMode")}
                        </Button>
                      ) : null}
                    </div>
                  ) : null}
                </div>
                {serviceTokenMode ? (
                  <>
                    <Textarea
                      id="mga-key"
                      rows={5}
                      autoComplete="off"
                      className="font-mono text-xs"
                      placeholder={t("modelGateway:accounts.serviceTokenPlaceholder")}
                      aria-invalid={Boolean(errors.api_key)}
                      {...form.register("api_key")}
                    />
                    <FieldDescription>
                      {t("modelGateway:accounts.serviceTokenHint")}
                    </FieldDescription>
                  </>
                ) : mode === "create" && bulkMode ? (
                  <Textarea
                    id="mga-key"
                    rows={3}
                    autoComplete="off"
                    className="font-mono text-xs"
                    placeholder={t("modelGateway:providerEditor.keyInputPlaceholder")}
                    aria-invalid={Boolean(errors.api_key)}
                    {...form.register("api_key")}
                  />
                ) : (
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
                    onPaste={
                      mode === "create"
                        ? (e) => {
                            const text = e.clipboardData.getData("text");
                            if (/[\r\n]/.test(text) && parseBulkApiKeys(text).length > 1) {
                              e.preventDefault();
                              setBulkMode(true);
                              form.setValue("api_key", text, {
                                shouldValidate: true,
                                shouldDirty: true,
                              });
                            }
                          }
                        : undefined
                    }
                  />
                )}
                <FieldDescription>
                  {mode === "create" && bulkMode
                    ? t("modelGateway:accounts.bulkHelp")
                    : t("modelGateway:writeOnlyHelp")}
                </FieldDescription>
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
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {mode === "rotate" ? t("modelGateway:accounts.rotate") : t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
