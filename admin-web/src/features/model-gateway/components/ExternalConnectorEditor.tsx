import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { PlugIcon, TriangleAlertIcon } from "~/components/icons";
import { memo, useEffect, useState } from "react";
import {
  type Control,
  Controller,
  type UseFormRegister,
  useForm,
  useFormState,
  useWatch,
} from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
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
  type TenantPlugin,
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
type ManagementScope = (typeof MANAGEMENT_SCOPES)[number];

type ExternalConnectorValues = {
  plugin_key: ExternalPluginKey;
  conversion: "opengent" | "backend";
  name: string;
  status: "active" | "disabled";
  inference_base_url: string;
  inference_api_key: string;
  management_base_url: string;
  management_api_key: string;
  backend_version: string;
  external_scope_ref: string;
  allowed_project_ids: string[];
  model_sync: boolean;
  auto_disable_missing: boolean;
  effort_rounding: (typeof EFFORT_ROUNDINGS)[number];
  price_rate: string;
  count_free: boolean;
  management_scope: ManagementScope;
  dedicated_attestation: string;
  single_upstream_account: boolean;
};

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

function isPluginDenied(plugin: TenantPlugin | undefined): boolean {
  return plugin?.platform_status === "denied" || plugin?.unavailable_reason === "digest_mismatch";
}

function needsAttestation(
  wasDedicated: boolean,
  initial: GatewayProvider | null,
  v: {
    management_scope: string;
    inference_base_url: string;
    management_base_url: string;
  },
): boolean {
  return (
    v.management_scope === "dedicated" &&
    (!wasDedicated ||
      v.inference_base_url !== (initial?.inference_base_url ?? "") ||
      v.management_base_url !== (initial?.management_base_url ?? ""))
  );
}

function effectiveScope(pluginKey: ExternalPluginKey, scope: ManagementScope): ManagementScope {
  const compat = connectorCompat(pluginKey);
  if (scope === "self" && compat?.selfTier) return "self";
  if (scope === "dedicated" && compat?.dedicatedTier) return "dedicated";
  return "none";
}

function computeRebindFlags(
  editing: boolean,
  initial: GatewayProvider | null,
  hadManagement: boolean,
  next: {
    plugin_key: ExternalPluginKey;
    inference_base_url: string;
    management_base_url: string;
    management_scope: ManagementScope;
  },
) {
  const pluginChanged = editing && next.plugin_key !== initial?.plugin_key;
  const inferenceDestChanged =
    editing &&
    (pluginChanged || !sameDestination(initial?.inference_base_url ?? "", next.inference_base_url));
  const mgmtActive = effectiveScope(next.plugin_key, next.management_scope) !== "none";
  const effectiveMgmtUrl = mgmtActive ? next.management_base_url.trim() : "";
  const managementTargetChanged =
    editing &&
    effectiveMgmtUrl !== "" &&
    (!hadManagement ||
      pluginChanged ||
      !sameDestination(initial?.management_base_url ?? "", effectiveMgmtUrl));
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

function CreateConnectorTitle({ control }: { control: Control<ExternalConnectorValues> }) {
  const { t } = useTranslation("modelGateway");
  const watchedName = useWatch({ control, name: "name" });
  return (
    <SheetTitle className="truncate text-sm font-medium">
      {watchedName.trim() || t("providerEditor.externalCreateTitle")}
    </SheetTitle>
  );
}

const ExternalPluginStatusAndCompat = memo(function ExternalPluginStatusAndCompat({
  tenant,
  control,
  editing,
  initialPluginKey,
  pluginItems,
}: {
  tenant: string;
  control: Control<ExternalConnectorValues>;
  editing: boolean;
  initialPluginKey?: PluginKey;
  pluginItems: readonly TenantPlugin[] | undefined;
}) {
  const { t } = useTranslation("modelGateway");
  const pluginKey = useWatch({ control, name: "plugin_key" });
  const selectedPlugin = pluginItems?.find((p) => p.plugin_key === pluginKey);
  const pluginDenied = isPluginDenied(selectedPlugin);
  const pluginDisabledOnTenant =
    selectedPlugin !== undefined && selectedPlugin.status === "disabled";
  const pluginChanged = editing && pluginKey !== initialPluginKey;

  const enablePluginMutation = useApiMutation({
    mutationFn: (pluginId: string) =>
      api.modelGatewayPlugins.enable({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: pluginId },
      }),
    invalidate: [modelGatewayKeys.plugins(tenant), modelGatewayKeys.providers(tenant)],
    success: t("pluginCatalog.toast.enabled", {
      name: t(`plugins.${pluginKey}`),
    }),
    error: (err) => gatewayErrorMessage(err, "pluginToggle"),
  });

  return (
    <>
      {(!editing || pluginChanged) && pluginDenied ? (
        <Alert variant="destructive" data-testid="external-plugin-denied">
          <TriangleAlertIcon />
          <AlertTitle>{t("providerEditor.pluginDeniedTitle")}</AlertTitle>
          <AlertDescription>{t("providerEditor.pluginDeniedDescription")}</AlertDescription>
        </Alert>
      ) : (!editing || pluginChanged) && pluginDisabledOnTenant && selectedPlugin ? (
        <Alert data-testid="external-plugin-disabled">
          <TriangleAlertIcon className="text-warning-foreground" />
          <AlertTitle>{t("providerEditor.pluginDisabledTitle")}</AlertTitle>
          <AlertDescription className="flex flex-col gap-2">
            <span>{t("providerEditor.pluginDisabledDescription")}</span>
            <div>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={enablePluginMutation.isPending}
                onClick={() => enablePluginMutation.mutate(selectedPlugin.id)}
              >
                {enablePluginMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("providerEditor.enablePluginInline")}
              </Button>
            </div>
          </AlertDescription>
        </Alert>
      ) : null}

      <ConnectorCompatNotice tenant={tenant} pluginKey={pluginKey} />
    </>
  );
});

const EditInferenceApiKeyField = memo(function EditInferenceApiKeyField({
  control,
  register,
  initial,
  hadManagement,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
  initial: GatewayProvider;
  hadManagement: boolean;
}) {
  const { t } = useTranslation("modelGateway");
  const [pluginKey, watchedInference, watchedManagement, watchedScope] = useWatch({
    control,
    name: ["plugin_key", "inference_base_url", "management_base_url", "management_scope"],
  });
  const { errors } = useFormState({ control, name: "inference_api_key" });
  const { inferenceDestChanged, newApiCrossUse } = computeRebindFlags(
    true,
    initial,
    hadManagement,
    {
      plugin_key: pluginKey,
      inference_base_url: watchedInference,
      management_base_url: watchedManagement,
      management_scope: watchedScope,
    },
  );
  const placeholder =
    inferenceDestChanged || newApiCrossUse
      ? initial.inference_key_last4
        ? t("providerEditor.rebindInlineKeyPlaceholder", { last4: initial.inference_key_last4 })
        : t("keyPlaceholder")
      : initial.inference_key_last4
        ? t("keepKey", { last4: initial.inference_key_last4 })
        : t("keyPlaceholder");

  return (
    <Field data-invalid={Boolean(errors.inference_api_key)}>
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor="mgw-inference-key">{t("providers.fields.inferenceKey")}</FieldLabel>
        <HelpTip content={t("writeOnlyHelp")} />
      </div>
      <Input
        id="mgw-inference-key"
        type="password"
        autoComplete="off"
        placeholder={placeholder}
        aria-invalid={Boolean(errors.inference_api_key)}
        {...register("inference_api_key")}
      />
      {inferenceDestChanged || newApiCrossUse ? (
        <FieldDescription>
          {newApiCrossUse && !inferenceDestChanged
            ? t("providerEditor.rebindNewApiInferenceHint")
            : t("providerEditor.rebindInferenceHint")}
        </FieldDescription>
      ) : null}
      <FieldError errors={[errors.inference_api_key]} />
    </Field>
  );
});

const CreateInferenceApiKeyField = memo(function CreateInferenceApiKeyField({
  control,
  register,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
}) {
  const { t } = useTranslation("modelGateway");
  const { errors } = useFormState({ control, name: "inference_api_key" });
  return (
    <Field data-invalid={Boolean(errors.inference_api_key)}>
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor="mgw-inference-key">{t("providers.fields.inferenceKey")}</FieldLabel>
        <HelpTip content={t("writeOnlyHelp")} />
      </div>
      <Input
        id="mgw-inference-key"
        type="password"
        autoComplete="off"
        aria-invalid={Boolean(errors.inference_api_key)}
        {...register("inference_api_key")}
      />
      <FieldError errors={[errors.inference_api_key]} />
    </Field>
  );
});

const EditManagementApiKeyField = memo(function EditManagementApiKeyField({
  control,
  register,
  initial,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
  initial: GatewayProvider;
}) {
  const { t } = useTranslation("modelGateway");
  const [pluginKey, watchedInference, watchedManagement, watchedScope] = useWatch({
    control,
    name: ["plugin_key", "inference_base_url", "management_base_url", "management_scope"],
  });
  const { errors } = useFormState({ control, name: "management_api_key" });
  const { managementDestChanged } = computeRebindFlags(true, initial, true, {
    plugin_key: pluginKey,
    inference_base_url: watchedInference,
    management_base_url: watchedManagement,
    management_scope: watchedScope,
  });
  const placeholder = managementDestChanged
    ? initial.management_key_last4
      ? t("providerEditor.rebindInlineKeyPlaceholder", { last4: initial.management_key_last4 })
      : t("keyPlaceholder")
    : initial.management_key_last4
      ? t("keepKey", { last4: initial.management_key_last4 })
      : t("keyPlaceholder");

  return (
    <Field data-invalid={Boolean(errors.management_api_key)}>
      <FieldLabel htmlFor="mgw-management-key">{t("providers.fields.managementKey")}</FieldLabel>
      <Input
        id="mgw-management-key"
        type="password"
        autoComplete="off"
        placeholder={placeholder}
        aria-invalid={Boolean(errors.management_api_key)}
        {...register("management_api_key")}
      />
      {managementDestChanged ? (
        <FieldDescription>{t("providerEditor.rebindManagementHint")}</FieldDescription>
      ) : null}
      <FieldError errors={[errors.management_api_key]} />
    </Field>
  );
});

const PlainManagementApiKeyField = memo(function PlainManagementApiKeyField({
  control,
  register,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
}) {
  const { t } = useTranslation("modelGateway");
  const { errors } = useFormState({ control, name: "management_api_key" });
  return (
    <Field data-invalid={Boolean(errors.management_api_key)}>
      <FieldLabel htmlFor="mgw-management-key">{t("providers.fields.managementKey")}</FieldLabel>
      <Input
        id="mgw-management-key"
        type="password"
        autoComplete="off"
        aria-invalid={Boolean(errors.management_api_key)}
        {...register("management_api_key")}
      />
      <FieldError errors={[errors.management_api_key]} />
    </Field>
  );
});

const MemoProjectScopePicker = memo(ProjectScopePicker);
const MemoEffortRoundingField = memo(EffortRoundingField);

const DedicatedAttestationFieldInner = memo(function DedicatedAttestationFieldInner({
  control,
  register,
  initial,
  wasDedicated,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
  initial: GatewayProvider | null;
  wasDedicated: boolean;
}) {
  const { t } = useTranslation("modelGateway");
  const [watchedInference, watchedManagement, watchedName, watchedAttestation] = useWatch({
    control,
    name: ["inference_base_url", "management_base_url", "name", "dedicated_attestation"],
  });
  const { errors } = useFormState({ control, name: "dedicated_attestation" });
  const mustAttest = needsAttestation(wasDedicated, initial, {
    management_scope: "dedicated",
    inference_base_url: watchedInference.trim(),
    management_base_url: watchedManagement.trim(),
  });
  if (!mustAttest) return null;
  const trimmedName = watchedName.trim();
  const liveMismatch = watchedAttestation.length > 0 && watchedAttestation.trim() !== trimmedName;
  const attestationError =
    errors.dedicated_attestation ??
    (liveMismatch
      ? {
          type: "validate",
          message: trimmedName
            ? t("validation.attestationMismatch", { name: trimmedName })
            : t("validation.attestation"),
        }
      : undefined);
  return (
    <Field data-invalid={Boolean(attestationError)}>
      <FieldLabel htmlFor="mgw-attestation">{t("managementScope.attestationLabel")}</FieldLabel>
      <Input
        id="mgw-attestation"
        autoComplete="off"
        placeholder={watchedName}
        aria-invalid={Boolean(attestationError)}
        {...register("dedicated_attestation")}
      />
      <FieldDescription>
        {t("managementScope.attestationHelp", {
          name: watchedName,
        })}
      </FieldDescription>
      <FieldError errors={[attestationError]} />
    </Field>
  );
});

const DedicatedAttestationField = memo(function DedicatedAttestationField({
  control,
  register,
  initial,
  wasDedicated,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
  initial: GatewayProvider | null;
  wasDedicated: boolean;
}) {
  const managementScope = useWatch({ control, name: "management_scope" });
  if (managementScope !== "dedicated") return null;
  return (
    <DedicatedAttestationFieldInner
      control={control}
      register={register}
      initial={initial}
      wasDedicated={wasDedicated}
    />
  );
});

const ManagementScopeControls = memo(function ManagementScopeControls({
  control,
  selfTier,
  dedicatedTier,
  canDedicate,
}: {
  control: Control<ExternalConnectorValues>;
  selfTier: boolean;
  dedicatedTier: boolean;
  canDedicate: boolean;
}) {
  const { t } = useTranslation("modelGateway");
  const managementScope = useWatch({ control, name: "management_scope" });
  const dedicated = managementScope === "dedicated" && dedicatedTier;

  return (
    <>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("providers.fields.managementScope")}</FieldLabel>
          <HelpTip
            content={
              managementScope === "self"
                ? t("managementScope.selfHelp")
                : managementScope === "dedicated"
                  ? t("managementScope.dedicatedHelp")
                  : t("managementScope.help")
            }
          />
        </div>
        <Controller
          control={control}
          name="management_scope"
          render={({ field }) => (
            <OptionSelect
              label={t("providers.fields.managementScope")}
              value={field.value}
              options={MANAGEMENT_SCOPES.filter(
                (k) =>
                  k === "none" ||
                  (k === "self" && selfTier) ||
                  (k === "dedicated" && dedicatedTier),
              ).map((k) => ({
                value: k,
                label: t(`managementScope.scopes.${k}`),
                disabled: k === "dedicated" && !canDedicate,
              }))}
              onChange={(k) => field.onChange(k)}
            />
          )}
        />
        {dedicatedTier && !canDedicate ? (
          <FieldDescription data-testid="dedicated-not-allowed">
            {t("managementScope.dedicatedNotAllowed")}
          </FieldDescription>
        ) : null}
      </Field>
      {dedicated ? (
        <Alert variant="destructive" data-testid="dedicated-warning">
          <TriangleAlertIcon />
          <AlertTitle>{t("managementScope.dedicatedWarningTitle")}</AlertTitle>
          <AlertDescription>{t("managementScope.dedicatedWarning")}</AlertDescription>
        </Alert>
      ) : null}
    </>
  );
});

const ManagementSection = memo(function ManagementSection({
  control,
  register,
  initial,
  hadManagement,
  wasDedicated,
  pluginItems,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
  initial: GatewayProvider | null;
  hadManagement: boolean;
  wasDedicated: boolean;
  pluginItems: readonly TenantPlugin[] | undefined;
}) {
  const { t } = useTranslation("modelGateway");
  const [pluginKey, managementScope] = useWatch({
    control,
    name: ["plugin_key", "management_scope"],
  });
  const { errors } = useFormState({ control, name: "management_base_url" });
  const compat = connectorCompat(pluginKey);
  const selfTier = compat?.selfTier ?? false;
  const dedicatedTier = compat?.dedicatedTier ?? false;
  const canDedicate =
    dedicatedTier &&
    pluginItems?.find((p) => p.plugin_key === pluginKey)?.allow_dedicated_management === true;
  const scopeActive = effectiveScope(pluginKey, managementScope) !== "none";

  if (!selfTier && !dedicatedTier) {
    return (
      <FieldDescription data-testid="management-not-offered">
        {t("managementScope.notOffered")}
      </FieldDescription>
    );
  }

  return (
    <FieldSet>
      <FieldLegend variant="label">{t("providers.managementLegend")}</FieldLegend>
      <FieldDescription>{t("providers.managementHelp")}</FieldDescription>
      <ManagementScopeControls
        control={control}
        selfTier={selfTier}
        dedicatedTier={dedicatedTier}
        canDedicate={canDedicate}
      />
      {scopeActive ? (
        <>
          <Field data-invalid={Boolean(errors.management_base_url)}>
            <FieldLabel htmlFor="mgw-management-url">
              {t("providers.fields.managementUrl")}
            </FieldLabel>
            <Input
              id="mgw-management-url"
              className="font-mono"
              placeholder="https://"
              aria-invalid={Boolean(errors.management_base_url)}
              {...register("management_base_url")}
            />
            <FieldError errors={[errors.management_base_url]} />
          </Field>
          {initial && hadManagement ? (
            <EditManagementApiKeyField control={control} register={register} initial={initial} />
          ) : (
            <PlainManagementApiKeyField control={control} register={register} />
          )}
          <ScopeRefField control={control} register={register} />
          {dedicatedTier ? (
            <DedicatedAttestationField
              control={control}
              register={register}
              initial={initial}
              wasDedicated={wasDedicated}
            />
          ) : null}
        </>
      ) : null}
    </FieldSet>
  );
});

const ScopeRefField = memo(function ScopeRefField({
  control,
  register,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
}) {
  const { t } = useTranslation("modelGateway");
  const [pluginKey, managementScope] = useWatch({
    control,
    name: ["plugin_key", "management_scope"],
  });
  const { errors } = useFormState({ control, name: "external_scope_ref" });
  const dedicatedTier = connectorCompat(pluginKey)?.dedicatedTier ?? false;
  const dedicated = managementScope === "dedicated" && dedicatedTier;

  return (
    <Field data-invalid={Boolean(errors.external_scope_ref)}>
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor="mgw-scope">{t("providers.fields.scopeRef")}</FieldLabel>
        <HelpTip
          content={
            dedicated && pluginKey === "sub2api"
              ? t("providers.scopeRefGroupHelp")
              : t("providers.scopeRefHelp")
          }
        />
      </div>
      <Input
        id="mgw-scope"
        className="font-mono"
        aria-invalid={Boolean(errors.external_scope_ref)}
        {...register("external_scope_ref")}
      />
      <FieldError errors={[errors.external_scope_ref]} />
    </Field>
  );
});

const SingleAccountSection = memo(function SingleAccountSection({
  control,
}: {
  control: Control<ExternalConnectorValues>;
}) {
  const pluginKey = useWatch({ control, name: "plugin_key" });
  if (!SINGLE_ACCOUNT_PLUGINS.includes(pluginKey)) return null;
  return (
    <Controller
      control={control}
      name="single_upstream_account"
      render={({ field }) => (
        <SingleUpstreamAccountField checked={field.value} onChange={field.onChange} />
      )}
    />
  );
});

const PriceRateField = memo(function PriceRateField({
  control,
  register,
}: {
  control: Control<ExternalConnectorValues>;
  register: UseFormRegister<ExternalConnectorValues>;
}) {
  const { t } = useTranslation("modelGateway");
  const countFree = useWatch({ control, name: "count_free" });
  const { errors } = useFormState({ control, name: "price_rate" });

  return (
    <Field data-invalid={Boolean(errors.price_rate)}>
      <FieldLabel htmlFor="mgw-ext-price-rate">{t("providerEditor.priceRateLabel")}</FieldLabel>
      <Input
        id="mgw-ext-price-rate"
        type="number"
        step="0.05"
        min={0}
        max={100}
        className="w-36 tabular-nums"
        disabled={countFree}
        aria-invalid={Boolean(errors.price_rate)}
        {...register("price_rate")}
      />
      <FieldDescription>{t("providerEditor.priceRateHint")}</FieldDescription>
      <FieldError errors={[errors.price_rate]} />
    </Field>
  );
});

const DedicatedConnectorSaveButton = memo(function DedicatedConnectorSaveButton({
  control,
  initial,
  wasDedicated,
  baseDisabled,
  isPending,
}: {
  control: Control<ExternalConnectorValues>;
  initial: GatewayProvider | null;
  wasDedicated: boolean;
  baseDisabled: boolean;
  isPending: boolean;
}) {
  const { t } = useTranslation("common");
  const [watchedInference, watchedManagement, watchedName, attestation] = useWatch({
    control,
    name: ["inference_base_url", "management_base_url", "name", "dedicated_attestation"],
  });
  const mustAttest = needsAttestation(wasDedicated, initial, {
    management_scope: "dedicated",
    inference_base_url: watchedInference.trim(),
    management_base_url: watchedManagement.trim(),
  });
  const attested = !mustAttest || attestation.trim() === watchedName.trim();
  return (
    <Button type="submit" disabled={baseDisabled || !attested}>
      {isPending ? <Spinner data-icon="inline-start" /> : null}
      {t("actions.save")}
    </Button>
  );
});

const ExternalConnectorSaveButton = memo(function ExternalConnectorSaveButton({
  control,
  editing,
  initial,
  wasDedicated,
  pluginItems,
  scopeValid,
  isPending,
}: {
  control: Control<ExternalConnectorValues>;
  editing: boolean;
  initial: GatewayProvider | null;
  wasDedicated: boolean;
  pluginItems: readonly TenantPlugin[] | undefined;
  scopeValid: boolean;
  isPending: boolean;
}) {
  const { t } = useTranslation("common");
  const [pluginKey, managementScope] = useWatch({
    control,
    name: ["plugin_key", "management_scope"],
  });
  const selectedPlugin = pluginItems?.find((p) => p.plugin_key === pluginKey);
  const pluginChanged = editing && pluginKey !== initial?.plugin_key;
  const pluginBlocked =
    (!editing || pluginChanged) &&
    (isPluginDenied(selectedPlugin) ||
      (selectedPlugin !== undefined && selectedPlugin.status === "disabled"));
  const dedicatedTier = connectorCompat(pluginKey)?.dedicatedTier ?? false;
  const baseDisabled = !scopeValid || isPending || pluginBlocked;

  if (managementScope === "dedicated" && dedicatedTier) {
    return (
      <DedicatedConnectorSaveButton
        control={control}
        initial={initial}
        wasDedicated={wasDedicated}
        baseDisabled={baseDisabled}
        isPending={isPending}
      />
    );
  }

  return (
    <Button type="submit" disabled={baseDisabled}>
      {isPending ? <Spinner data-icon="inline-start" /> : null}
      {t("actions.save")}
    </Button>
  );
});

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

  const pluginItems = plugins.data?.items;
  const pluginByKey = new Map((pluginItems ?? []).map((p) => [p.plugin_key, p]));
  const firstEnabledExternal = (pluginItems ?? []).find(
    (p) =>
      isExternalPluginKey(p.plugin_key) &&
      p.status === "enabled" &&
      p.platform_status !== "denied" &&
      p.unavailable_reason !== "digest_mismatch",
  )?.plugin_key as ExternalPluginKey | undefined;

  const defaultPluginKey: ExternalPluginKey = isExternalPluginKey(initial?.plugin_key)
    ? initial.plugin_key
    : (initialPluginKey ?? firstEnabledExternal ?? "cliproxyapi");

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
      const scopeOf = effectiveScope(v.plugin_key, v.management_scope);
      const mgmtActive = scopeOf !== "none";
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
      if (scopeOf === "dedicated") {
        if (v.management_base_url === "") {
          issue("management_base_url", t("modelGateway:validation.managementForDedicated"));
        } else if (v.management_api_key === "" && !hadManagement) {
          issue("management_api_key", t("modelGateway:validation.managementForDedicated"));
        }
        if (v.plugin_key === "sub2api" && !GROUP_ID_RE.test(v.external_scope_ref)) {
          issue("external_scope_ref", t("modelGateway:validation.scopeRefGroup"));
        }
        if (
          needsAttestation(wasDedicated, initial, v) &&
          v.dedicated_attestation.trim() !== v.name
        ) {
          issue("dedicated_attestation", t("modelGateway:validation.attestation"));
        }
      }
      if (scopeOf === "self") {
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

  const form = useForm<ExternalConnectorValues>({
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
    if (!form.getFieldState("plugin_key").isDirty) {
      form.setValue("plugin_key", firstEnabledExternal);
    }
  }, [editing, firstEnabledExternal, form, initialPluginKey]);

  const [scopeValid, setScopeValid] = useState(true);

  const save = useApiMutation({
    mutationFn: (v: ExternalConnectorValues) => {
      const priceRate = Number(v.price_rate.trim() || "1");
      const singleAccountOffered = SINGLE_ACCOUNT_PLUGINS.includes(v.plugin_key);
      const scopeOf = effectiveScope(v.plugin_key, v.management_scope);
      const mgmtActive = scopeOf !== "none";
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
        const nextManagementScope =
          scopeOf !== (initial.management_scope ?? "none") ? scopeOf : undefined;
        const nextDedicatedAttestation =
          scopeOf === "dedicated" && needsAttestation(wasDedicated, initial, v)
            ? v.dedicated_attestation.trim()
            : undefined;
        const nextSingleAccount =
          singleAccountOffered &&
          v.single_upstream_account !== (initial.single_upstream_account ?? false)
            ? v.single_upstream_account
            : undefined;
        const nextManagementUrl = mgmtActive
          ? hadManagement && v.management_base_url === ""
            ? ""
            : changed("management_base_url")
          : hadManagement && v.plugin_key !== initial.plugin_key
            ? ""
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
            effort_rounding: nextEffortRounding,
            price_rate: nextPriceRate,
            count_free: nextCountFree,
            inference_base_url: changed("inference_base_url"),
            inference_api_key: v.inference_api_key || undefined,
            management_base_url: nextManagementUrl,
            management_api_key: mgmtActive ? v.management_api_key || undefined : undefined,
            backend_version: changed("backend_version"),
            external_scope_ref: mgmtActive ? changed("external_scope_ref") : undefined,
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
          disable_on_empty_list: false,
          notify_email: false,
          effort_rounding: v.effort_rounding === "inherit" ? undefined : v.effort_rounding,
          ...(priceRate !== 1 ? { price_rate: Number(v.price_rate.trim() || "1") } : {}),
          ...(v.count_free ? { count_free: true } : {}),
          inference_base_url: v.inference_base_url,
          inference_api_key: v.inference_api_key,
          management_base_url: mgmtActive ? v.management_base_url || undefined : undefined,
          management_api_key: mgmtActive ? v.management_api_key || undefined : undefined,
          backend_version: v.backend_version || undefined,
          external_scope_ref: mgmtActive ? v.external_scope_ref || undefined : undefined,
          management_scope: scopeOf === "none" ? undefined : scopeOf,
          dedicated_attestation:
            scopeOf === "dedicated" ? v.dedicated_attestation.trim() : undefined,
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

  const { isDirty, errors } = useFormState({ control: form.control });
  const closeGuard = useDirtyGuard({ dirty: isDirty, onClose, blocked: save.isPending });
  const switchGuard = useDirtyGuard({
    dirty: isDirty,
    onClose: () => onSwitchToNative?.(),
    blocked: save.isPending,
  });

  const pluginOptions = EXTERNAL_PLUGIN_KEYS.map((k) => {
    const info = pluginByKey.get(k);
    const denied = isPluginDenied(info);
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
  });

  const conversionOptions = [
    { value: "opengent", label: t("modelGateway:conversion.opengent") },
    { value: "backend", label: t("modelGateway:conversion.backend") },
  ];

  const hasNonDefaultAdvanced = Boolean(
    (initial?.conversion && initial.conversion !== "opengent") ||
    (initial?.backend_version && initial.backend_version !== "") ||
    initial?.single_upstream_account ||
    (initial?.allowed_project_ids && initial.allowed_project_ids.length > 0) ||
    (initial?.effort_rounding && initial.effort_rounding !== "inherit") ||
    (initial?.price_rate !== undefined && initial.price_rate !== 1) ||
    initial?.count_free ||
    initial?.model_sync === "on" ||
    initial?.auto_disable_missing,
  );
  const hasAdvancedError = Boolean(errors.backend_version || errors.price_rate);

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
              {initial ? (
                <SheetTitle className="truncate text-sm font-medium">
                  {t("modelGateway:providers.edit", { name: initial.name })}
                </SheetTitle>
              ) : (
                <CreateConnectorTitle control={form.control} />
              )}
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
                      options={pluginOptions}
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
                          form.setValue("external_scope_ref", "");
                          form.setValue("management_scope", "none");
                          form.setValue("dedicated_attestation", "");
                          form.clearErrors([
                            "management_base_url",
                            "management_api_key",
                            "external_scope_ref",
                            "management_scope",
                            "dedicated_attestation",
                          ]);
                        } else {
                          const curScope = form.getValues("management_scope");
                          if (
                            (curScope === "self" && !nextCompat.selfTier) ||
                            (curScope === "dedicated" && !nextCompat.dedicatedTier)
                          ) {
                            form.setValue("management_scope", "none");
                            form.setValue("dedicated_attestation", "");
                            form.clearErrors(["management_scope", "dedicated_attestation"]);
                          }
                        }
                      }}
                    />
                  )}
                />
              </Field>

              <ExternalPluginStatusAndCompat
                tenant={tenant}
                control={form.control}
                editing={editing}
                initialPluginKey={initial?.plugin_key}
                pluginItems={pluginItems}
              />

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

              {initial ? (
                <EditInferenceApiKeyField
                  control={form.control}
                  register={form.register}
                  initial={initial}
                  hadManagement={hadManagement}
                />
              ) : (
                <CreateInferenceApiKeyField control={form.control} register={form.register} />
              )}

              <FieldSeparator />

              <ManagementSection
                control={form.control}
                register={form.register}
                initial={initial}
                hadManagement={hadManagement}
                wasDedicated={wasDedicated}
                pluginItems={pluginItems}
              />

              <AdvancedSection
                title={t("modelGateway:providerEditor.advanced")}
                defaultOpen={hasNonDefaultAdvanced}
                forceOpen={hasAdvancedError}
                testId="external-connector-advanced"
              >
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
                        options={conversionOptions}
                        onChange={(v) => field.onChange(v)}
                      />
                    )}
                  />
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

                <SingleAccountSection control={form.control} />

                <Field>
                  <FieldLabel>{t("modelGateway:providers.fields.projects")}</FieldLabel>
                  <Controller
                    control={form.control}
                    name="allowed_project_ids"
                    render={({ field }) => (
                      <MemoProjectScopePicker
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
                    <MemoEffortRoundingField value={field.value} onChange={field.onChange} />
                  )}
                />

                <PriceRateField control={form.control} register={form.register} />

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
                </FieldSet>
              </AdvancedSection>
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
            <ExternalConnectorSaveButton
              control={form.control}
              editing={editing}
              initial={initial}
              wasDedicated={wasDedicated}
              pluginItems={pluginItems}
              scopeValid={scopeValid}
              isPending={save.isPending}
            />
          </SheetFooter>
        </form>
      </SheetContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
      <ConfirmDialog {...switchGuard.confirmProps} />
    </Sheet>
  );
}
