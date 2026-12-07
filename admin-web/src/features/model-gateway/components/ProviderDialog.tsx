import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSeparator,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { connectorCompat } from "~/features/model-gateway/connectorCompat";
import {
  EFFORT_ROUNDINGS,
  EffortRoundingField,
} from "~/features/model-gateway/components/EffortRoundingField";
import {
  SINGLE_ACCOUNT_PLUGINS,
  SingleUpstreamAccountField,
} from "~/features/model-gateway/components/SingleUpstreamAccountField";
import {
  API_KEY_RE,
  type GatewayProvider,
  gatewayPluginsQuery,
  modelGatewayKeys,
  PLUGIN_KEYS,
  UPSTREAM_PROVIDERS,
  validGatewayURL,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type ProviderDialogProps = {
  tenant: string;
  initial: GatewayProvider | null;
  onClose: () => void;
  /** 保存成功后（新建时可跳转到详情继续添加账户与模型）。 */
  onSaved?: (provider: GatewayProvider) => void;
};

/** Sub2API 的 dedicated 级别需要连接分组的数字 ID（external_scope_ref）。 */
const GROUP_ID_RE = /^[1-9][0-9]{0,18}$/;
const MANAGEMENT_SCOPES = ["none", "self", "dedicated"] as const;

/**
 * 新建 / 修改自有供应商配置（plugin_key=opengent）或外部模型网关连接（CLIProxyAPI / New API / Sub2API）。种类与上游
 * 供应商创建后不能修改。凭据只写不读：输入框不回显，修改时留空表示保持不变，保存后只显示末 4 位。
 */
export function ProviderDialog({ tenant, initial, onClose, onSaved }: ProviderDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const editing = initial !== null;
  const hadManagement = Boolean(initial?.management_base_url);
  const wasDedicated = initial?.management_scope === "dedicated";
  // 平台是否为插件打开了"允许专属管理"（租户插件视图）；读不到时按未允许处理。
  const plugins = useQuery(gatewayPluginsQuery(tenant));
  const dedicatedAllowed = (key: string) =>
    plugins.data?.items.some(
      (p) => p.plugin_key === key && p.allow_dedicated_management === true,
    ) ?? false;
  // 新申请 dedicated，或 dedicated 连接改了推理 / 管理地址时，租户管理员要重新输入连接名确认（PR E.5）。
  const attestationNeeded = (v: {
    management_scope: string;
    inference_base_url: string;
    management_base_url: string;
  }) =>
    v.management_scope === "dedicated" &&
    (!wasDedicated ||
      v.inference_base_url !== (initial?.inference_base_url ?? "") ||
      v.management_base_url !== (initial?.management_base_url ?? ""));
  const url = (msg: string) =>
    z
      .string()
      .trim()
      .refine((v) => v === "" || validGatewayURL(v), msg);
  const schema = z
    .object({
      plugin_key: z.enum(PLUGIN_KEYS),
      conversion: z.enum(["opengent", "backend"]),
      name: z
        .string()
        .trim()
        .min(1, t("modelGateway:validation.name"))
        .max(100, t("modelGateway:validation.name")),
      status: z.enum(["active", "disabled"]),
      upstream_provider: z.enum(UPSTREAM_PROVIDERS).or(z.literal("")),
      upstream_base_url: url(t("modelGateway:validation.url")),
      inference_base_url: url(t("modelGateway:validation.url")),
      inference_api_key: z
        .string()
        .trim()
        .refine((v) => v === "" || API_KEY_RE.test(v), t("modelGateway:validation.apiKeyFormat")),
      management_base_url: z.string().trim(),
      management_api_key: z.string().trim(),
      backend_version: z.string().trim().max(64),
      external_scope_ref: z.string().trim().max(256),
      allowed_project_ids: z.array(z.string()).max(200),
      model_sync: z.boolean(),
      auto_disable_missing: z.boolean(),
      disable_on_empty_list: z.boolean(),
      notify_email: z.boolean(),
      effort_rounding: z.enum(EFFORT_ROUNDINGS),
      management_scope: z.enum(MANAGEMENT_SCOPES),
      dedicated_attestation: z.string().max(128),
      single_upstream_account: z.boolean(),
    })
    .superRefine((v, ctx) => {
      const issue = (path: string, message: string) =>
        ctx.addIssue({ code: "custom", path: [path], message });
      if (v.plugin_key === "opengent") {
        if (v.upstream_provider === "") {
          issue("upstream_provider", t("modelGateway:validation.upstreamProvider"));
        }
        if (v.upstream_provider === "openai_compatible" && v.upstream_base_url === "") {
          issue("upstream_base_url", t("modelGateway:validation.compatibleUrl"));
        }
        return;
      }
      if (v.inference_base_url === "") {
        issue("inference_base_url", t("modelGateway:validation.inferenceUrl"));
      }
      if (!editing && v.inference_api_key === "") {
        issue("inference_api_key", t("modelGateway:validation.inferenceKey"));
      }
      const compat = connectorCompat(v.plugin_key);
      const mgmtActive = Boolean(compat?.selfTier || compat?.dedicatedTier || hadManagement);
      if (mgmtActive) {
        if (v.management_base_url !== "" && !validGatewayURL(v.management_base_url)) {
          issue("management_base_url", t("modelGateway:validation.url"));
        }
        if (v.management_api_key !== "" && !API_KEY_RE.test(v.management_api_key)) {
          issue("management_api_key", t("modelGateway:validation.apiKeyFormat"));
        }
        if (v.management_api_key !== "" && v.management_base_url === "") {
          issue("management_base_url", t("modelGateway:validation.managementUrl"));
        }
        if (v.management_base_url !== "" && v.management_api_key === "" && !hadManagement) {
          issue("management_api_key", t("modelGateway:validation.managementKey"));
        }
      }
      if (v.management_scope === "dedicated" && connectorCompat(v.plugin_key)?.dedicatedTier) {
        if (v.management_base_url === "") {
          issue("management_base_url", t("modelGateway:validation.managementForDedicated"));
        } else if (v.management_api_key === "" && !hadManagement) {
          issue("management_api_key", t("modelGateway:validation.managementForDedicated"));
        }
        if (v.plugin_key === "sub2api" && !GROUP_ID_RE.test(v.external_scope_ref)) {
          issue("external_scope_ref", t("modelGateway:validation.scopeRefGroup"));
        }
        if (attestationNeeded(v) && v.dedicated_attestation.trim() !== v.name) {
          issue("dedicated_attestation", t("modelGateway:validation.attestation"));
        }
      }
      if (v.management_scope === "self" && connectorCompat(v.plugin_key)?.selfTier) {
        if (v.management_base_url === "") {
          issue("management_base_url", t("modelGateway:validation.managementForScope"));
        } else if (v.management_api_key === "" && !hadManagement) {
          issue("management_api_key", t("modelGateway:validation.managementForScope"));
        }
        if (v.external_scope_ref === "") {
          issue("external_scope_ref", t("modelGateway:validation.scopeRefSelf"));
        }
      }
    });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      plugin_key: initial?.plugin_key ?? "opengent",
      conversion: initial?.conversion ?? "opengent",
      name: initial?.name ?? "",
      status: initial?.status ?? "active",
      upstream_provider: initial?.upstream_provider ?? "anthropic",
      upstream_base_url: initial?.upstream_base_url ?? "",
      inference_base_url: initial?.inference_base_url ?? "",
      inference_api_key: "",
      management_base_url: initial?.management_base_url ?? "",
      management_api_key: "",
      backend_version: initial?.backend_version ?? "",
      external_scope_ref: initial?.external_scope_ref ?? "",
      allowed_project_ids: initial?.allowed_project_ids ?? [],
      model_sync: initial?.model_sync === "on",
      auto_disable_missing: initial?.auto_disable_missing ?? false,
      disable_on_empty_list: initial?.disable_on_empty_list ?? false,
      notify_email: initial?.notify_email ?? false,
      effort_rounding: initial?.effort_rounding ?? "inherit",
      management_scope: initial?.management_scope ?? "none",
      dedicated_attestation: "",
      single_upstream_account: initial?.single_upstream_account ?? false,
    },
  });
  const pluginKey = useWatch({ control: form.control, name: "plugin_key" });
  const upstream = useWatch({ control: form.control, name: "upstream_provider" });
  const autoDisable = useWatch({ control: form.control, name: "auto_disable_missing" });
  const managementScope = useWatch({ control: form.control, name: "management_scope" });
  const watchedName = useWatch({ control: form.control, name: "name" });
  const watchedInference = useWatch({ control: form.control, name: "inference_base_url" });
  const watchedManagement = useWatch({ control: form.control, name: "management_base_url" });
  const attestation = useWatch({ control: form.control, name: "dedicated_attestation" });
  const native = pluginKey === "opengent";
  // 第 195 项：只有 New API 与 Sub2API 的连接能确认"后端只有一个上游账户"
  const singleAccountOffered = SINGLE_ACCOUNT_PLUGINS.includes(pluginKey);
  // self 级别只对提供它的插件（New API）可选；dedicated（全局管理凭据）对三个 connector 提供，但要平台为该插件打开"允许专属管理"
  // 才能新选（plan §6.1.1）。
  const selfTier = connectorCompat(pluginKey)?.selfTier ?? false;
  const dedicatedTier = connectorCompat(pluginKey)?.dedicatedTier ?? false;
  const canDedicate = dedicatedTier && dedicatedAllowed(pluginKey);
  const scopeOf = (v: Values) =>
    (v.management_scope === "self" && selfTier) ||
    (v.management_scope === "dedicated" && dedicatedTier)
      ? v.management_scope
      : "none";
  const dedicated = managementScope === "dedicated" && dedicatedTier;
  const mustAttest =
    dedicated &&
    attestationNeeded({
      management_scope: managementScope,
      inference_base_url: watchedInference.trim(),
      management_base_url: watchedManagement.trim(),
    });
  // 确认连接名之前不能提交（输入与名称逐字相同）。
  const attested = !mustAttest || attestation.trim() === watchedName.trim();
  const { errors } = form.formState;

  const save = useApiMutation({
    mutationFn: (v: Values) => {
      if (initial) {
        // 地址类字段只在变化时提交：被路由组引用的连接不能改指向（服务端返回 CONFLICT）。
        type UrlField =
          | "upstream_base_url"
          | "inference_base_url"
          | "management_base_url"
          | "backend_version"
          | "external_scope_ref";
        const changed = (k: UrlField) => (v[k] !== initial[k] ? v[k] : undefined);
        return api.modelGateway.updateProvider({
          path: { provider: initial.id },
          body: {
            name: v.name,
            ...(native
              ? {}
              : { conversion: v.conversion !== initial.conversion ? v.conversion : undefined }),
            status: v.status,
            allowed_project_ids: v.allowed_project_ids,
            model_sync: v.model_sync ? "on" : "off",
            auto_disable_missing: v.auto_disable_missing,
            // 两个细节开关只在自动停用开启时有意义（服务端在关闭时一并关闭）。
            disable_on_empty_list: v.auto_disable_missing && v.disable_on_empty_list,
            notify_email: v.auto_disable_missing && v.notify_email,
            effort_rounding:
              v.effort_rounding !== (initial.effort_rounding ?? "inherit")
                ? v.effort_rounding
                : undefined,
            ...(native
              ? { upstream_base_url: changed("upstream_base_url") }
              : {
                  inference_base_url: changed("inference_base_url"),
                  inference_api_key: v.inference_api_key || undefined,
                  management_base_url:
                    hadManagement && v.management_base_url === ""
                      ? ""
                      : changed("management_base_url"),
                  management_api_key: v.management_api_key || undefined,
                  backend_version: changed("backend_version"),
                  external_scope_ref: changed("external_scope_ref"),
                  management_scope:
                    scopeOf(v) !== (initial.management_scope ?? "none") ? scopeOf(v) : undefined,
                  dedicated_attestation:
                    scopeOf(v) === "dedicated" && attestationNeeded(v)
                      ? v.dedicated_attestation.trim()
                      : undefined,
                  single_upstream_account:
                    singleAccountOffered &&
                    v.single_upstream_account !== (initial.single_upstream_account ?? false)
                      ? v.single_upstream_account
                      : undefined,
                }),
          },
        });
      }
      return api.modelGateway.createProvider({
        body: {
          plugin_key: v.plugin_key,
          // 自有内核只能由 OpenGent 转换（切换类型后不带上外部连接的选择）
          conversion: native ? "opengent" : v.conversion,
          name: v.name,
          status: v.status,
          allowed_project_ids: v.allowed_project_ids,
          model_sync: v.model_sync ? "on" : "off",
          auto_disable_missing: v.auto_disable_missing,
          disable_on_empty_list: v.auto_disable_missing && v.disable_on_empty_list,
          notify_email: v.auto_disable_missing && v.notify_email,
          effort_rounding: v.effort_rounding === "inherit" ? undefined : v.effort_rounding,
          ...(native
            ? {
                upstream_provider: v.upstream_provider || undefined,
                upstream_base_url: v.upstream_base_url || undefined,
              }
            : {
                inference_base_url: v.inference_base_url,
                inference_api_key: v.inference_api_key,
                management_base_url:
                  selfTier || dedicatedTier ? v.management_base_url || undefined : undefined,
                management_api_key:
                  selfTier || dedicatedTier ? v.management_api_key || undefined : undefined,
                backend_version: v.backend_version || undefined,
                external_scope_ref: v.external_scope_ref || undefined,
                management_scope: scopeOf(v) === "none" ? undefined : scopeOf(v),
                dedicated_attestation:
                  scopeOf(v) === "dedicated" ? v.dedicated_attestation.trim() : undefined,
                single_upstream_account:
                  singleAccountOffered && v.single_upstream_account ? true : undefined,
              }),
        },
      });
    },
    invalidate: [
      modelGatewayKeys.providers(tenant),
      ...(initial ? [modelGatewayKeys.provider(tenant, initial.id)] : []),
    ],
    success: initial ? t("modelGateway:providers.updated") : t("modelGateway:providers.created"),
    error: (err) => gatewayErrorMessage(err, "providerSave"),
    onSuccess: (result) => {
      onSaved?.(result);
      onClose();
    },
  });

  const keepHint = (last4: string) =>
    last4 ? t("modelGateway:keepKey", { last4 }) : t("modelGateway:keyPlaceholder");

  return (
    <Dialog open onOpenChange={(o) => !o && !save.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("modelGateway:providers.edit", { name: initial.name })
              : t("modelGateway:providers.create")}
          </DialogTitle>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            save.mutate(v, { onError: setError });
          })}
        >
          <div className="max-h-[65vh] overflow-y-auto">
            <FieldGroup>
              {error ? (
                <ErrorAlert error={error} message={gatewayErrorMessage(error, "providerSave")} />
              ) : null}
              <Field>
                <div className="flex items-center gap-1.5">
                  <FieldLabel>{t("modelGateway:providers.fields.plugin")}</FieldLabel>
                  <HelpTip
                    content={t(
                      native
                        ? "modelGateway:pluginHelp.native"
                        : "modelGateway:pluginHelp.external",
                    )}
                  />
                </div>
                <Controller
                  control={form.control}
                  name="plugin_key"
                  render={({ field }) => (
                    <OptionSelect
                      label={t("modelGateway:providers.fields.plugin")}
                      value={field.value}
                      disabled={editing}
                      options={PLUGIN_KEYS.map((k) => ({
                        value: k,
                        label: t(`modelGateway:plugins.${k}`),
                      }))}
                      onChange={(k) => {
                        const nextKey = k as Values["plugin_key"];
                        field.onChange(nextKey);
                        const nextCompat = connectorCompat(nextKey);
                        if (
                          nextKey === "opengent" ||
                          (!nextCompat?.selfTier && !nextCompat?.dedicatedTier)
                        ) {
                          form.setValue("management_base_url", "");
                          form.setValue("management_api_key", "");
                          form.setValue("management_scope", "none");
                          form.setValue("dedicated_attestation", "");
                          form.clearErrors([
                            "management_base_url",
                            "management_api_key",
                            "management_scope",
                            "dedicated_attestation",
                          ]);
                        }
                      }}
                    />
                  )}
                />
              </Field>
              <ConnectorCompatNotice tenant={tenant} pluginKey={pluginKey} />
              <Field data-invalid={Boolean(errors.name)}>
                <FieldLabel htmlFor="mgw-name">
                  {t("modelGateway:providers.fields.name")}
                </FieldLabel>
                <Input
                  id="mgw-name"
                  aria-invalid={Boolean(errors.name)}
                  {...form.register("name")}
                />
                <FieldError errors={[errors.name]} />
              </Field>
              {native ? (
                <>
                  <Field data-invalid={Boolean(errors.upstream_provider)}>
                    <FieldLabel>{t("modelGateway:providers.fields.upstream")}</FieldLabel>
                    <Controller
                      control={form.control}
                      name="upstream_provider"
                      render={({ field }) => (
                        <OptionSelect
                          label={t("modelGateway:providers.fields.upstream")}
                          value={field.value || undefined}
                          disabled={editing}
                          options={UPSTREAM_PROVIDERS.map((k) => ({
                            value: k,
                            label: t(`modelGateway:upstreams.${k}`),
                          }))}
                          onChange={(k) => field.onChange(k)}
                        />
                      )}
                    />
                    <FieldError errors={[errors.upstream_provider]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.upstream_base_url)}>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="mgw-upstream-url">
                        {t("modelGateway:providers.fields.upstreamUrl")}
                      </FieldLabel>
                      <HelpTip
                        content={
                          upstream === "openai_compatible"
                            ? t("modelGateway:providers.compatibleUrlHelp")
                            : t("modelGateway:providers.upstreamUrlHelp")
                        }
                      />
                    </div>
                    <Input
                      id="mgw-upstream-url"
                      className="font-mono"
                      aria-invalid={Boolean(errors.upstream_base_url)}
                      {...form.register("upstream_base_url")}
                    />
                    <FieldError errors={[errors.upstream_base_url]} />
                  </Field>
                </>
              ) : (
                <>
                  <Field>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel>{t("modelGateway:providers.fields.conversion")}</FieldLabel>
                      <HelpTip content={t("modelGateway:conversion.help")} />
                    </div>
                    <Controller
                      control={form.control}
                      name="conversion"
                      render={({ field }) => (
                        <OptionSelect
                          label={t("modelGateway:providers.fields.conversion")}
                          value={field.value}
                          options={[
                            { value: "opengent", label: t("modelGateway:conversion.opengent") },
                            { value: "backend", label: t("modelGateway:conversion.backend") },
                          ]}
                          onChange={(v) => field.onChange(v)}
                        />
                      )}
                    />
                  </Field>
                  <Field data-invalid={Boolean(errors.inference_base_url)}>
                    <FieldLabel htmlFor="mgw-inference-url">
                      {t("modelGateway:providers.fields.inferenceUrl")}
                    </FieldLabel>
                    <Input
                      id="mgw-inference-url"
                      className="font-mono"
                      placeholder="https://"
                      aria-invalid={Boolean(errors.inference_base_url)}
                      {...form.register("inference_base_url")}
                    />
                    <FieldError errors={[errors.inference_base_url]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.inference_api_key)}>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="mgw-inference-key">
                        {t("modelGateway:providers.fields.inferenceKey")}
                      </FieldLabel>
                      <HelpTip content={t("modelGateway:writeOnlyHelp")} />
                    </div>
                    <Input
                      id="mgw-inference-key"
                      type="password"
                      autoComplete="off"
                      placeholder={initial ? keepHint(initial.inference_key_last4) : undefined}
                      aria-invalid={Boolean(errors.inference_api_key)}
                      {...form.register("inference_api_key")}
                    />
                    <FieldError errors={[errors.inference_api_key]} />
                  </Field>
                  <FieldSeparator />
                  {selfTier || dedicatedTier || hadManagement ? (
                    <FieldSet>
                      <FieldLegend variant="label">
                        {t("modelGateway:providers.managementLegend")}
                      </FieldLegend>
                      <FieldDescription>
                        {t("modelGateway:providers.managementHelp")}
                      </FieldDescription>
                      <Field data-invalid={Boolean(errors.management_base_url)}>
                        <FieldLabel htmlFor="mgw-management-url">
                          {t("modelGateway:providers.fields.managementUrl")}
                        </FieldLabel>
                        <Input
                          id="mgw-management-url"
                          className="font-mono"
                          placeholder="https://"
                          aria-invalid={Boolean(errors.management_base_url)}
                          {...form.register("management_base_url")}
                        />
                        <FieldError errors={[errors.management_base_url]} />
                      </Field>
                      <Field data-invalid={Boolean(errors.management_api_key)}>
                        <FieldLabel htmlFor="mgw-management-key">
                          {t("modelGateway:providers.fields.managementKey")}
                        </FieldLabel>
                        <Input
                          id="mgw-management-key"
                          type="password"
                          autoComplete="off"
                          placeholder={
                            initial && hadManagement
                              ? keepHint(initial.management_key_last4)
                              : undefined
                          }
                          aria-invalid={Boolean(errors.management_api_key)}
                          {...form.register("management_api_key")}
                        />
                        <FieldError errors={[errors.management_api_key]} />
                      </Field>
                      {selfTier || dedicatedTier ? (
                        <Field>
                          <div className="flex items-center gap-1.5">
                            <FieldLabel>
                              {t("modelGateway:providers.fields.managementScope")}
                            </FieldLabel>
                            <HelpTip
                              content={
                                managementScope === "self"
                                  ? t("modelGateway:managementScope.selfHelp")
                                  : managementScope === "dedicated"
                                    ? t("modelGateway:managementScope.dedicatedHelp")
                                    : t("modelGateway:managementScope.help")
                              }
                            />
                          </div>
                          <Controller
                            control={form.control}
                            name="management_scope"
                            render={({ field }) => (
                              <OptionSelect
                                label={t("modelGateway:providers.fields.managementScope")}
                                value={field.value}
                                options={MANAGEMENT_SCOPES.filter(
                                  (k) =>
                                    k === "none" ||
                                    (k === "self" && selfTier) ||
                                    (k === "dedicated" && dedicatedTier),
                                ).map((k) => ({
                                  value: k,
                                  label: t(`modelGateway:managementScope.scopes.${k}`),
                                  // 平台未允许时不能新选 dedicated（已是 dedicated 的连接保留显示）。
                                  disabled: k === "dedicated" && !canDedicate,
                                }))}
                                onChange={(k) => field.onChange(k)}
                              />
                            )}
                          />
                          {dedicatedTier && !canDedicate ? (
                            <FieldDescription data-testid="dedicated-not-allowed">
                              {t("modelGateway:managementScope.dedicatedNotAllowed")}
                            </FieldDescription>
                          ) : null}
                        </Field>
                      ) : (
                        <FieldDescription>
                          {t("modelGateway:managementScope.notOffered")}
                        </FieldDescription>
                      )}
                      {dedicated ? (
                        <Alert variant="destructive" data-testid="dedicated-warning">
                          <TriangleAlertIcon />
                          <AlertTitle>
                            {t("modelGateway:managementScope.dedicatedWarningTitle")}
                          </AlertTitle>
                          <AlertDescription>
                            {t("modelGateway:managementScope.dedicatedWarning")}
                          </AlertDescription>
                        </Alert>
                      ) : null}
                      {mustAttest ? (
                        <Field data-invalid={Boolean(errors.dedicated_attestation)}>
                          <FieldLabel htmlFor="mgw-attestation">
                            {t("modelGateway:managementScope.attestationLabel")}
                          </FieldLabel>
                          <Input
                            id="mgw-attestation"
                            autoComplete="off"
                            placeholder={watchedName}
                            aria-invalid={Boolean(errors.dedicated_attestation)}
                            {...form.register("dedicated_attestation")}
                          />
                          <FieldDescription>
                            {t("modelGateway:managementScope.attestationHelp", {
                              name: watchedName,
                            })}
                          </FieldDescription>
                          <FieldError errors={[errors.dedicated_attestation]} />
                        </Field>
                      ) : null}
                    </FieldSet>
                  ) : (
                    <FieldDescription data-testid="management-not-offered">
                      {t("modelGateway:managementScope.notOffered")}
                    </FieldDescription>
                  )}
                  <Field data-invalid={Boolean(errors.external_scope_ref)}>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="mgw-scope">
                        {t("modelGateway:providers.fields.scopeRef")}
                      </FieldLabel>
                      <HelpTip
                        content={
                          dedicated && pluginKey === "sub2api"
                            ? t("modelGateway:providers.scopeRefGroupHelp")
                            : t("modelGateway:providers.scopeRefHelp")
                        }
                      />
                    </div>
                    <Input
                      id="mgw-scope"
                      className="font-mono"
                      aria-invalid={Boolean(errors.external_scope_ref)}
                      {...form.register("external_scope_ref")}
                    />
                    <FieldError errors={[errors.external_scope_ref]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.backend_version)}>
                    <FieldLabel htmlFor="mgw-backend-version">
                      {t("modelGateway:providers.fields.backendVersion")}
                    </FieldLabel>
                    <Input
                      id="mgw-backend-version"
                      className="font-mono"
                      aria-invalid={Boolean(errors.backend_version)}
                      {...form.register("backend_version")}
                    />
                    <FieldError errors={[errors.backend_version]} />
                  </Field>
                  {singleAccountOffered ? (
                    <Controller
                      control={form.control}
                      name="single_upstream_account"
                      render={({ field }) => (
                        <SingleUpstreamAccountField
                          checked={field.value}
                          onChange={field.onChange}
                        />
                      )}
                    />
                  ) : null}
                </>
              )}
              <Field>
                <FieldLabel>{t("modelGateway:providers.fields.projects")}</FieldLabel>
                <Controller
                  control={form.control}
                  name="allowed_project_ids"
                  render={({ field }) => (
                    <ProjectScopePicker
                      tenant={tenant}
                      idPrefix="mgw-project"
                      label={t("modelGateway:providers.fields.projects")}
                      value={field.value}
                      onChange={field.onChange}
                    />
                  )}
                />
              </Field>
              <Controller
                control={form.control}
                name="effort_rounding"
                render={({ field }) => (
                  <EffortRoundingField value={field.value} onChange={field.onChange} />
                )}
              />
              <FieldSeparator />
              <FieldSet>
                <FieldLegend variant="label">{t("modelGateway:modelSync.legend")}</FieldLegend>
                <FieldDescription>{t("modelGateway:modelSync.help")}</FieldDescription>
                <Field orientation="horizontal">
                  <Controller
                    control={form.control}
                    name="model_sync"
                    render={({ field }) => (
                      <Switch
                        id="mgw-model-sync"
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    )}
                  />
                  <FieldLabel htmlFor="mgw-model-sync">
                    {t("modelGateway:modelSync.periodic")}
                  </FieldLabel>
                </Field>
                <Field orientation="horizontal">
                  <Controller
                    control={form.control}
                    name="auto_disable_missing"
                    render={({ field }) => (
                      <Switch
                        id="mgw-auto-disable"
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    )}
                  />
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor="mgw-auto-disable">
                      {t("modelGateway:modelSync.autoDisable")}
                    </FieldLabel>
                    <HelpTip content={t("modelGateway:modelSync.autoDisableHelp")} />
                  </div>
                </Field>
                {autoDisable ? (
                  <>
                    <Field orientation="horizontal">
                      <Controller
                        control={form.control}
                        name="disable_on_empty_list"
                        render={({ field }) => (
                          <Switch
                            id="mgw-disable-on-empty"
                            checked={field.value}
                            onCheckedChange={field.onChange}
                          />
                        )}
                      />
                      <div className="flex items-center gap-1.5">
                        <FieldLabel htmlFor="mgw-disable-on-empty">
                          {t("modelGateway:modelSync.disableOnEmpty")}
                        </FieldLabel>
                        <HelpTip content={t("modelGateway:modelSync.disableOnEmptyHelp")} />
                      </div>
                    </Field>
                    <Field orientation="horizontal">
                      <Controller
                        control={form.control}
                        name="notify_email"
                        render={({ field }) => (
                          <Switch
                            id="mgw-notify-email"
                            checked={field.value}
                            onCheckedChange={field.onChange}
                          />
                        )}
                      />
                      <div className="flex items-center gap-1.5">
                        <FieldLabel htmlFor="mgw-notify-email">
                          {t("modelGateway:modelSync.notifyEmail")}
                        </FieldLabel>
                        <HelpTip content={t("modelGateway:modelSync.notifyEmailHelp")} />
                      </div>
                    </Field>
                  </>
                ) : null}
              </FieldSet>
              <FieldSeparator />
              <Field orientation="horizontal">
                <Controller
                  control={form.control}
                  name="status"
                  render={({ field }) => (
                    <Switch
                      id="mgw-status"
                      checked={field.value === "active"}
                      onCheckedChange={(c) => field.onChange(c ? "active" : "disabled")}
                    />
                  )}
                />
                <FieldLabel htmlFor="mgw-status">
                  {t("modelGateway:providers.fields.enabled")}
                </FieldLabel>
              </Field>
            </FieldGroup>
          </div>
          <DialogFooter className="mt-6">
            <Button type="button" variant="outline" disabled={save.isPending} onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={save.isPending || !attested}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
