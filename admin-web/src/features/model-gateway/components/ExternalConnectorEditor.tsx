import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { PlugIcon, TriangleAlertIcon } from "~/components/icons";
import { useEffect, useState } from "react";
import { Controller, useForm, useFormState, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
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
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "~/components/ui/sheet";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  API_KEY_RE,
  type GatewayProvider,
  gatewayPluginsQuery,
  modelGatewayKeys,
  type PluginKey,
  validGatewayURL,
} from "~/features/model-gateway/api";
import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import {
  EFFORT_ROUNDINGS,
  EffortRoundingField,
} from "~/features/model-gateway/components/EffortRoundingField";
import {
  SINGLE_ACCOUNT_PLUGINS,
  SingleUpstreamAccountField,
} from "~/features/model-gateway/components/SingleUpstreamAccountField";
import { connectorCompat } from "~/features/model-gateway/connectorCompat";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { sameDestination } from "~/features/model-gateway/providerDraft";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

export const EXTERNAL_PLUGIN_KEYS = ["cliproxyapi", "litellm", "new-api", "sub2api"] as const;
export type ExternalPluginKey = (typeof EXTERNAL_PLUGIN_KEYS)[number];

const GROUP_ID_RE = /^[1-9][0-9]{0,18}$/;
const MANAGEMENT_SCOPES = ["none", "self", "dedicated"] as const;

export type ExternalConnectorEditorProps = {
  tenant: string;
  initial: GatewayProvider | null;
  initialPluginKey?: ExternalPluginKey;
  onSwitchToNative?: () => void;
  onClose: () => void;
  onSaved?: (provider: GatewayProvider) => void;
};

function isExternalPluginKey(k: PluginKey | undefined): k is ExternalPluginKey {
  return k !== undefined && (EXTERNAL_PLUGIN_KEYS as readonly string[]).includes(k);
}

function computeRebindFlags(
  editing: boolean,
  initial: GatewayProvider | null,
  hadManagement: boolean,
  next: { plugin_key: ExternalPluginKey; inference_base_url: string; management_base_url: string },
) {
  const pluginChanged = editing && next.plugin_key !== initial?.plugin_key;
  const inferenceDestChanged =
    editing &&
    (pluginChanged || !sameDestination(initial?.inference_base_url ?? "", next.inference_base_url));
  const managementTargetChanged =
    editing &&
    next.management_base_url.trim() !== "" &&
    (!hadManagement ||
      pluginChanged ||
      !sameDestination(initial?.management_base_url ?? "", next.management_base_url));
  const managementDestChanged = hadManagement && managementTargetChanged;
  const newApiCrossUse =
    managementTargetChanged && (next.plugin_key === "new-api" || initial?.plugin_key === "new-api");
  return {
    pluginChanged,
    inferenceDestChanged,
    managementTargetChanged,
    managementDestChanged,
    newApiCrossUse,
  };
}

export function ExternalConnectorEditor({
  tenant,
  initial,
  initialPluginKey,
  onSwitchToNative,
  onClose,
  onSaved,
}: ExternalConnectorEditorProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const editing = initial !== null;
  const hadManagement = Boolean(initial?.management_base_url);
  const wasDedicated = initial?.management_scope === "dedicated";
  const plugins = useQuery(gatewayPluginsQuery(tenant));

  const pluginByKey = new Map((plugins.data?.items ?? []).map((p) => [p.plugin_key, p]));
  const firstEnabledExternal = (plugins.data?.items ?? []).find(
    (p) =>
      isExternalPluginKey(p.plugin_key) &&
      p.status === "enabled" &&
      p.platform_status !== "denied" &&
      p.unavailable_reason !== "digest_mismatch",
  )?.plugin_key as ExternalPluginKey | undefined;

  const defaultPluginKey: ExternalPluginKey = isExternalPluginKey(initial?.plugin_key)
    ? initial.plugin_key
    : (initialPluginKey ?? firstEnabledExternal ?? "cliproxyapi");

  const dedicatedAllowed = (key: string) =>
    pluginByKey.get(key as PluginKey)?.allow_dedicated_management === true;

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
      plugin_key: z.enum(EXTERNAL_PLUGIN_KEYS),
      conversion: z.enum(["opengent", "backend"]),
      name: z
        .string()
        .trim()
        .min(1, t("modelGateway:validation.name"))
        .max(100, t("modelGateway:validation.name")),
      status: z.enum(["active", "disabled"]),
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
      price_rate: z
        .string()
        .trim()
        .refine((v) => {
          if (v === "") return true;
          const n = Number(v);
          return Number.isFinite(n) && n >= 0 && n <= 100;
        }, t("modelGateway:validation.priceRate")),
      count_free: z.boolean(),
      management_scope: z.enum(MANAGEMENT_SCOPES),
      dedicated_attestation: z.string().max(128),
      single_upstream_account: z.boolean(),
    })
    .superRefine((v, ctx) => {
      const issue = (path: string, message: string) =>
        ctx.addIssue({ code: "custom", path: [path], message });
      if (v.inference_base_url === "") {
        issue("inference_base_url", t("modelGateway:validation.inferenceUrl"));
      }
      if (!editing && v.inference_api_key === "") {
        issue("inference_api_key", t("modelGateway:validation.inferenceKey"));
      }
      const rebind = computeRebindFlags(editing, initial, hadManagement, v);
      if (
        editing &&
        (rebind.inferenceDestChanged || rebind.newApiCrossUse) &&
        v.inference_api_key === ""
      ) {
        issue(
          "inference_api_key",
          rebind.newApiCrossUse && !rebind.inferenceDestChanged
            ? t("modelGateway:providerEditor.rebindNewApiInferenceHint")
            : t("modelGateway:providerEditor.rebindInferenceHint"),
        );
      }
      if (editing && rebind.managementDestChanged && v.management_api_key === "") {
        issue("management_api_key", t("modelGateway:providerEditor.rebindManagementHint"));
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
      plugin_key: defaultPluginKey,
      conversion: initial?.conversion ?? "opengent",
      name: initial?.name ?? "",
      status: initial?.status ?? "active",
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
      price_rate: initial?.price_rate !== undefined ? String(initial.price_rate) : "1",
      count_free: initial?.count_free ?? false,
      management_scope: initial?.management_scope ?? "none",
      dedicated_attestation: "",
      single_upstream_account: initial?.single_upstream_account ?? false,
    },
  });

  useEffect(() => {
    if (editing || initialPluginKey || !firstEnabledExternal) return;
    if (!form.formState.dirtyFields.plugin_key) {
      form.setValue("plugin_key", firstEnabledExternal);
    }
  }, [editing, firstEnabledExternal, form, initialPluginKey]);

  const [scopeValid, setScopeValid] = useState(true);
  const pluginKey = useWatch({ control: form.control, name: "plugin_key" });
  const autoDisable = useWatch({ control: form.control, name: "auto_disable_missing" });
  const countFree = useWatch({ control: form.control, name: "count_free" });
  const managementScope = useWatch({ control: form.control, name: "management_scope" });
  const watchedName = useWatch({ control: form.control, name: "name" });
  const watchedInference = useWatch({ control: form.control, name: "inference_base_url" });
  const watchedManagement = useWatch({ control: form.control, name: "management_base_url" });
  const attestation = useWatch({ control: form.control, name: "dedicated_attestation" });

  const selectedPlugin = pluginByKey.get(pluginKey);
  const pluginDenied =
    selectedPlugin?.platform_status === "denied" ||
    selectedPlugin?.unavailable_reason === "digest_mismatch";
  const pluginDisabledOnTenant =
    selectedPlugin !== undefined && selectedPlugin.status === "disabled";
  const { pluginChanged, inferenceDestChanged, managementDestChanged, newApiCrossUse } =
    computeRebindFlags(editing, initial, hadManagement, {
      plugin_key: pluginKey,
      inference_base_url: watchedInference,
      management_base_url: watchedManagement,
    });
  const pluginBlocked = (!editing || pluginChanged) && (pluginDenied || pluginDisabledOnTenant);

  const enablePluginMutation = useApiMutation({
    mutationFn: (pluginId: string) =>
      api.modelGatewayPlugins.enable({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: pluginId },
      }),
    invalidate: [modelGatewayKeys.plugins(tenant), modelGatewayKeys.providers(tenant)],
    success: t("modelGateway:pluginCatalog.toast.enabled", {
      name: t(`modelGateway:plugins.${pluginKey}`),
    }),
    error: (err) => gatewayErrorMessage(err, "pluginToggle"),
  });

  const singleAccountOffered = SINGLE_ACCOUNT_PLUGINS.includes(pluginKey);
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
  const attested = !mustAttest || attestation.trim() === watchedName.trim();
  const { errors } = form.formState;

  const save = useApiMutation({
    mutationFn: (v: Values) => {
      const priceRate = Number(v.price_rate.trim() || "1");
      if (initial) {
        type UrlField =
          | "inference_base_url"
          | "management_base_url"
          | "backend_version"
          | "external_scope_ref";
        const changed = (k: UrlField) => (v[k] !== initial[k] ? v[k] : undefined);
        const nextEffortRounding =
          v.effort_rounding !== (initial.effort_rounding ?? "inherit")
            ? v.effort_rounding
            : undefined;
        const nextPriceRate = priceRate !== (initial.price_rate ?? 1) ? priceRate : undefined;
        const nextCountFree =
          v.count_free !== (initial.count_free ?? false) ? v.count_free : undefined;
        const nextScope = scopeOf(v);
        const nextManagementScope =
          nextScope !== (initial.management_scope ?? "none") ? nextScope : undefined;
        const nextDedicatedAttestation =
          nextScope === "dedicated" && attestationNeeded(v)
            ? v.dedicated_attestation.trim()
            : undefined;
        const nextSingleAccount =
          singleAccountOffered &&
          v.single_upstream_account !== (initial.single_upstream_account ?? false)
            ? v.single_upstream_account
            : undefined;
        return api.modelGateway.updateProvider({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { provider: initial.id },
          body: {
            plugin_key: v.plugin_key !== initial.plugin_key ? v.plugin_key : undefined,
            name: v.name,
            conversion: v.conversion !== initial.conversion ? v.conversion : undefined,
            status: v.status,
            allowed_project_ids: v.allowed_project_ids,
            model_sync: v.model_sync ? "on" : "off",
            auto_disable_missing: v.auto_disable_missing,
            disable_on_empty_list: v.auto_disable_missing && v.disable_on_empty_list,
            notify_email: v.auto_disable_missing && v.notify_email,
            effort_rounding: nextEffortRounding,
            price_rate: nextPriceRate,
            count_free: nextCountFree,
            inference_base_url: changed("inference_base_url"),
            inference_api_key: v.inference_api_key || undefined,
            management_base_url:
              hadManagement && v.management_base_url === "" ? "" : changed("management_base_url"),
            management_api_key: v.management_api_key || undefined,
            backend_version: changed("backend_version"),
            external_scope_ref: changed("external_scope_ref"),
            management_scope: nextManagementScope,
            dedicated_attestation: nextDedicatedAttestation,
            single_upstream_account: nextSingleAccount,
          },
        });
      }
      return api.modelGateway.createProvider({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          plugin_key: v.plugin_key,
          conversion: v.conversion,
          name: v.name,
          status: v.status,
          allowed_project_ids: v.allowed_project_ids,
          model_sync: v.model_sync ? "on" : "off",
          auto_disable_missing: v.auto_disable_missing,
          disable_on_empty_list: v.auto_disable_missing && v.disable_on_empty_list,
          notify_email: v.auto_disable_missing && v.notify_email,
          effort_rounding: v.effort_rounding === "inherit" ? undefined : v.effort_rounding,
          ...(priceRate !== 1 ? { price_rate: Number(v.price_rate.trim() || "1") } : {}),
          ...(v.count_free ? { count_free: true } : {}),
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
        },
      });
    },
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.globalHealth(tenant),
      ...(initial ? [modelGatewayKeys.provider(tenant, initial.id)] : []),
    ],
    success: initial ? t("modelGateway:providers.updated") : t("modelGateway:providers.created"),
    toastError: false,
    onSuccess: (result) => {
      onSaved?.(result);
      onClose();
    },
  });

  const { isDirty } = useFormState({ control: form.control });
  const closeGuard = useDirtyGuard({ dirty: isDirty, onClose, blocked: save.isPending });
  const switchGuard = useDirtyGuard({
    dirty: isDirty,
    onClose: () => onSwitchToNative?.(),
    blocked: save.isPending,
  });

  const rebindPlaceholder = (last4: string) =>
    last4
      ? t("modelGateway:providerEditor.rebindInlineKeyPlaceholder", { last4 })
      : t("modelGateway:keyPlaceholder");

  const keepHint = (last4: string) =>
    last4 ? t("modelGateway:keepKey", { last4 }) : t("modelGateway:keyPlaceholder");

  return (
    <Sheet open onOpenChange={closeGuard.onOpenChange}>
      <SheetContent
        side="right"
        showCloseButton={false}
        className="flex w-full flex-col gap-0 p-0 sm:max-w-2xl"
      >
        <SheetHeader className="border-b px-6 py-4">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex min-w-0 items-center gap-2.5">
              <div className="flex size-8 shrink-0 items-center justify-center rounded-lg border bg-muted/50 text-foreground">
                <PlugIcon className="size-4" />
              </div>
              <SheetTitle className="truncate text-sm font-medium">
                {initial
                  ? t("modelGateway:providers.edit", { name: initial.name })
                  : watchedName.trim() || t("modelGateway:providerEditor.externalCreateTitle")}
              </SheetTitle>
              {onSwitchToNative ? (
                <ToggleGroup
                  value={["external"]}
                  onValueChange={(vals) => {
                    if (vals[0] === "native") switchGuard.requestClose();
                  }}
                  variant="outline"
                  size="sm"
                  spacing={0}
                  className="ml-2"
                >
                  <ToggleGroupItem value="native">
                    {t("modelGateway:providerEditor.nativeMode")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="external">
                    {t("modelGateway:providerEditor.externalMode")}
                  </ToggleGroupItem>
                </ToggleGroup>
              ) : null}
            </div>
            <Controller
              control={form.control}
              name="status"
              render={({ field }) => (
                <Switch
                  id="mgw-ext-status"
                  aria-label={t("modelGateway:providers.fields.enabled")}
                  checked={field.value === "active"}
                  onCheckedChange={(c) => field.onChange(c ? "active" : "disabled")}
                />
              )}
            />
          </div>
        </SheetHeader>

        <form
          noValidate
          className="flex flex-1 flex-col overflow-hidden"
          onSubmit={form.handleSubmit((v) => {
            if (!scopeValid) return;
            setError(null);
            save.mutate(v, { onError: setError });
          })}
        >
          <div className="flex-1 overflow-y-auto px-6 py-5">
            <FieldGroup>
              {error ? (
                <ErrorAlert error={error} message={gatewayErrorMessage(error, "providerSave")} />
              ) : null}

              <Field>
                <div className="flex items-center gap-1.5">
                  <FieldLabel>{t("modelGateway:providers.fields.plugin")}</FieldLabel>
                  <HelpTip content={t("modelGateway:pluginHelp.external")} />
                </div>
                <Controller
                  control={form.control}
                  name="plugin_key"
                  render={({ field }) => (
                    <OptionSelect
                      label={t("modelGateway:providers.fields.plugin")}
                      value={field.value}
                      options={EXTERNAL_PLUGIN_KEYS.map((k) => {
                        const info = pluginByKey.get(k);
                        const denied =
                          info?.platform_status === "denied" ||
                          info?.unavailable_reason === "digest_mismatch";
                        const off = info !== undefined && info.status === "disabled";
                        const suffix = denied
                          ? ` (${t("modelGateway:providerEditor.pluginStatusDenied")})`
                          : off
                            ? ` (${t("modelGateway:providerEditor.pluginStatusDisabled")})`
                            : "";
                        return {
                          value: k,
                          label: `${t(`modelGateway:plugins.${k}`)}${suffix}`,
                          disabled: denied,
                        };
                      })}
                      onChange={(k) => {
                        const nextKey = k as ExternalPluginKey;
                        field.onChange(nextKey);
                        if (!SINGLE_ACCOUNT_PLUGINS.includes(nextKey)) {
                          form.setValue("single_upstream_account", false);
                        }
                        const nextCompat = connectorCompat(nextKey);
                        if (!nextCompat?.selfTier && !nextCompat?.dedicatedTier) {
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

              {(!editing || pluginChanged) && pluginDenied ? (
                <Alert variant="destructive" data-testid="external-plugin-denied">
                  <TriangleAlertIcon />
                  <AlertTitle>{t("modelGateway:providerEditor.pluginDeniedTitle")}</AlertTitle>
                  <AlertDescription>
                    {t("modelGateway:providerEditor.pluginDeniedDescription")}
                  </AlertDescription>
                </Alert>
              ) : (!editing || pluginChanged) && pluginDisabledOnTenant && selectedPlugin ? (
                <Alert data-testid="external-plugin-disabled">
                  <TriangleAlertIcon className="text-warning-foreground" />
                  <AlertTitle>{t("modelGateway:providerEditor.pluginDisabledTitle")}</AlertTitle>
                  <AlertDescription className="flex flex-col gap-2">
                    <span>{t("modelGateway:providerEditor.pluginDisabledDescription")}</span>
                    <div>
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={enablePluginMutation.isPending}
                        onClick={() => enablePluginMutation.mutate(selectedPlugin.id)}
                      >
                        {enablePluginMutation.isPending ? (
                          <Spinner data-icon="inline-start" />
                        ) : null}
                        {t("modelGateway:providerEditor.enablePluginInline")}
                      </Button>
                    </div>
                  </AlertDescription>
                </Alert>
              ) : null}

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
                  placeholder={
                    initial
                      ? inferenceDestChanged || newApiCrossUse
                        ? rebindPlaceholder(initial.inference_key_last4)
                        : keepHint(initial.inference_key_last4)
                      : undefined
                  }
                  aria-invalid={Boolean(errors.inference_api_key)}
                  {...form.register("inference_api_key")}
                />
                {inferenceDestChanged || newApiCrossUse ? (
                  <FieldDescription>
                    {newApiCrossUse && !inferenceDestChanged
                      ? t("modelGateway:providerEditor.rebindNewApiInferenceHint")
                      : t("modelGateway:providerEditor.rebindInferenceHint")}
                  </FieldDescription>
                ) : null}
                <FieldError errors={[errors.inference_api_key]} />
              </Field>

              <FieldSeparator />

              {selfTier || dedicatedTier || hadManagement ? (
                <FieldSet>
                  <FieldLegend variant="label">
                    {t("modelGateway:providers.managementLegend")}
                  </FieldLegend>
                  <FieldDescription>{t("modelGateway:providers.managementHelp")}</FieldDescription>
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
                          ? managementDestChanged
                            ? rebindPlaceholder(initial.management_key_last4)
                            : keepHint(initial.management_key_last4)
                          : undefined
                      }
                      aria-invalid={Boolean(errors.management_api_key)}
                      {...form.register("management_api_key")}
                    />
                    {managementDestChanged ? (
                      <FieldDescription>
                        {t("modelGateway:providerEditor.rebindManagementHint")}
                      </FieldDescription>
                    ) : null}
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
                    <SingleUpstreamAccountField checked={field.value} onChange={field.onChange} />
                  )}
                />
              ) : null}

              <Field>
                <FieldLabel>{t("modelGateway:providers.fields.projects")}</FieldLabel>
                <Controller
                  control={form.control}
                  name="allowed_project_ids"
                  render={({ field }) => (
                    <ProjectScopePicker
                      tenant={tenant}
                      idPrefix="mgw-ext-project"
                      label={t("modelGateway:providers.fields.projects")}
                      value={field.value}
                      onChange={field.onChange}
                      onValidChange={setScopeValid}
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

              <Field data-invalid={Boolean(errors.price_rate)}>
                <FieldLabel htmlFor="mgw-ext-price-rate">
                  {t("modelGateway:providerEditor.priceRateLabel")}
                </FieldLabel>
                <Input
                  id="mgw-ext-price-rate"
                  type="number"
                  step="0.05"
                  min={0}
                  max={100}
                  className="w-36 tabular-nums"
                  disabled={countFree}
                  aria-invalid={Boolean(errors.price_rate)}
                  {...form.register("price_rate")}
                />
                <FieldDescription>
                  {t("modelGateway:providerEditor.priceRateHint")}
                </FieldDescription>
                <FieldError errors={[errors.price_rate]} />
              </Field>
              <Field orientation="horizontal">
                <Controller
                  control={form.control}
                  name="count_free"
                  render={({ field }) => (
                    <Switch
                      id="mgw-ext-count-free"
                      checked={field.value}
                      onCheckedChange={field.onChange}
                    />
                  )}
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="mgw-ext-count-free">
                    {t("modelGateway:providerEditor.countFreeLabel")}
                  </FieldLabel>
                  <FieldDescription>
                    {t("modelGateway:providerEditor.countFreeHint")}
                  </FieldDescription>
                </div>
              </Field>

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
                        id="mgw-ext-model-sync"
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    )}
                  />
                  <FieldLabel htmlFor="mgw-ext-model-sync">
                    {t("modelGateway:modelSync.periodic")}
                  </FieldLabel>
                </Field>
                <Field orientation="horizontal">
                  <Controller
                    control={form.control}
                    name="auto_disable_missing"
                    render={({ field }) => (
                      <Switch
                        id="mgw-ext-auto-disable"
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    )}
                  />
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor="mgw-ext-auto-disable">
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
                            id="mgw-ext-disable-on-empty"
                            checked={field.value}
                            onCheckedChange={field.onChange}
                          />
                        )}
                      />
                      <div className="flex items-center gap-1.5">
                        <FieldLabel htmlFor="mgw-ext-disable-on-empty">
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
                            id="mgw-ext-notify-email"
                            checked={field.value}
                            onCheckedChange={field.onChange}
                          />
                        )}
                      />
                      <div className="flex items-center gap-1.5">
                        <FieldLabel htmlFor="mgw-ext-notify-email">
                          {t("modelGateway:modelSync.notifyEmail")}
                        </FieldLabel>
                        <HelpTip content={t("modelGateway:modelSync.notifyEmailHelp")} />
                      </div>
                    </Field>
                  </>
                ) : null}
              </FieldSet>
            </FieldGroup>
          </div>

          <SheetFooter className="flex-row justify-end gap-2 border-t px-6 py-3.5">
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={closeGuard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button
              type="submit"
              disabled={!scopeValid || save.isPending || !attested || pluginBlocked}
            >
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </SheetFooter>
        </form>
      </SheetContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
      <ConfirmDialog {...switchGuard.confirmProps} />
    </Sheet>
  );
}
