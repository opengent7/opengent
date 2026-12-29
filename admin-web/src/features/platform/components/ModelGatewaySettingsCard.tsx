import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["ModelGatewaySettings"];
type BoolKey =
  | "new_tenant_allow_model_virtual_keys"
  | "personal_tokens_manage_model_keys"
  | "audit_virtual_key_requests";
type D129BoolKey =
  | "allow_body_capture"
  | "allow_otlp_body_export"
  | "allow_pii_audit_records"
  | "allow_upstream_error_echo"
  | "allow_policy_system_prompt"
  | "allow_policy_regex"
  | "allow_provider_plugins"
  | "allow_tenant_subscription_plugin_approval"
  | "allow_subscription_providers";

export const modelGatewaySettingsKey = () =>
  [...platformKeys.all, "model-gateway-settings"] as const;

export const modelGatewaySettingsQuery = () =>
  queryOptions({
    queryKey: modelGatewaySettingsKey(),
    queryFn: ({ signal }) => api.platform.getModelGatewaySettings({ signal }),
  });

const SWITCHES = [
  { key: "new_tenant_allow_model_virtual_keys", label: "newTenantVirtualKeys" },
  { key: "personal_tokens_manage_model_keys", label: "personalTokens" },
  { key: "audit_virtual_key_requests", label: "auditRequests" },
] as const satisfies readonly { key: BoolKey; label: string }[];

const D129_SWITCHES = [
  { key: "allow_body_capture", label: "allowBodyCapture" },
  { key: "allow_otlp_body_export", label: "allowOtlpBodyExport" },
  { key: "allow_pii_audit_records", label: "allowPiiAuditRecords" },
  { key: "allow_upstream_error_echo", label: "allowUpstreamErrorEcho" },
  { key: "allow_policy_system_prompt", label: "allowPolicySystemPrompt" },
  { key: "allow_policy_regex", label: "allowPolicyRegex" },
  { key: "allow_provider_plugins", label: "allowProviderPlugins" },
  {
    key: "allow_tenant_subscription_plugin_approval",
    label: "allowTenantSubscriptionPluginApproval",
  },
  { key: "allow_subscription_providers", label: "allowSubscriptionProviders" },
] as const satisfies readonly { key: D129BoolKey; label: string }[];

const MAX_ALLOWED_PLUGIN_SPECS = 128;
const PLUGIN_ALLOWLIST_ENTRY_RE =
  /^(?:\*|@[a-z0-9][a-z0-9._-]*\/\*|github:[A-Za-z0-9_.-]+\/\*|(?:@[a-z0-9][a-z0-9._-]*\/)?[a-z0-9][a-z0-9._-]*(?:@[0-9A-Za-z._+-]+)?|github:[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+(?:#[0-9A-Za-z._/-]+)?)$/;

function parseAllowedSpecs(raw: string): string[] {
  return raw
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function allowedSpecsValid(specs: readonly string[]): boolean {
  if (specs.length > MAX_ALLOWED_PLUGIN_SPECS) return false;
  return specs.every((s) => s.length <= 256 && PLUGIN_ALLOWLIST_ENTRY_RE.test(s));
}

export function ModelGatewaySettingsCard() {
  const { t } = useTranslation("gatewaySwitches");
  const query = useQuery(modelGatewaySettingsQuery());
  return (
    <QuerySettingsCard
      title={t("platformSettings.title")}
      query={query}
      skeletonClassName="h-24"
      testId="model-gateway-settings"
    >
      {(settings) => <SettingsForm key={JSON.stringify(settings)} settings={settings} />}
    </QuerySettingsCard>
  );
}

function SettingsForm({ settings }: { settings: Settings }) {
  const { t } = useTranslation(["gatewaySwitches", "settings"]);
  const [value, setValue] = useState<Settings>(settings);
  const [confirmDisableSubs, setConfirmDisableSubs] = useState(false);
  const initialSpecs = settings.provider_plugin_allowed_specs ?? [];
  const [allowedSpecsText, setAllowedSpecsText] = useState(initialSpecs.join("\n"));
  const [maxBytesText, setMaxBytesText] = useState(
    String(settings.body_capture_max_bytes ?? 16384),
  );
  const [retentionDaysText, setRetentionDaysText] = useState(
    String(settings.body_capture_retention_days ?? 7),
  );
  const bodyCaptureOn = Boolean(value.allow_body_capture);
  const parsedMaxBytes = /^\d+$/.test(maxBytesText.trim())
    ? Number.parseInt(maxBytesText.trim(), 10)
    : Number.NaN;
  const maxBytesValid =
    !bodyCaptureOn ||
    (Number.isInteger(parsedMaxBytes) && parsedMaxBytes >= 1024 && parsedMaxBytes <= 65536);
  const parsedRetentionDays = /^\d+$/.test(retentionDaysText.trim())
    ? Number.parseInt(retentionDaysText.trim(), 10)
    : Number.NaN;
  const retentionDaysValid =
    !bodyCaptureOn ||
    (Number.isInteger(parsedRetentionDays) &&
      parsedRetentionDays >= 1 &&
      parsedRetentionDays <= 30);
  const parsedSpecs = parseAllowedSpecs(allowedSpecsText);
  const specsValid = allowedSpecsValid(parsedSpecs);
  const specsChanged = JSON.stringify(parsedSpecs) !== JSON.stringify(initialSpecs);
  const maxBytesChanged =
    bodyCaptureOn && maxBytesValid && parsedMaxBytes !== (settings.body_capture_max_bytes ?? 16384);
  const retentionDaysChanged =
    bodyCaptureOn &&
    retentionDaysValid &&
    parsedRetentionDays !== (settings.body_capture_retention_days ?? 7);
  const { provider_plugin_allowed_specs: _unchangedSpecs, ...basePayload } = value;
  const nextPayload: Settings = {
    ...basePayload,
    ...(specsChanged ? { provider_plugin_allowed_specs: parsedSpecs } : {}),
    ...(maxBytesChanged ? { body_capture_max_bytes: parsedMaxBytes } : {}),
    ...(retentionDaysChanged ? { body_capture_retention_days: parsedRetentionDays } : {}),
  };
  const dirty =
    specsChanged ||
    maxBytesChanged ||
    retentionDaysChanged ||
    JSON.stringify(value) !== JSON.stringify(settings);
  const disablingSubscriptionProviders =
    Boolean(settings.allow_subscription_providers) && !value.allow_subscription_providers;
  const save = useApiMutation({
    mutationFn: () => api.platform.updateModelGatewaySettings({ body: nextPayload }),
    invalidate: [modelGatewaySettingsKey()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) =>
          queryKey[2] === "detail" ||
          queryKey[2] === "model-gateway" ||
          queryKey[2] === "model-virtual-keys",
      },
    ],
    success: t("settings:saved"),
    toastError: false,
  });
  return (
    <>
      <SettingsCardForm
        canSave={dirty && maxBytesValid && retentionDaysValid && (!specsChanged || specsValid)}
        saving={save.isPending}
        error={confirmDisableSubs ? null : save.error}
        onSave={() => {
          if (disablingSubscriptionProviders) {
            save.reset();
            setConfirmDisableSubs(true);
            return;
          }
          save.mutate();
        }}
      >
        <FieldGroup>
          {SWITCHES.map((s) => {
            const id = `mgw-setting-${s.key}`;
            return (
              <Field key={s.key} orientation="horizontal">
                <Switch
                  id={id}
                  checked={value[s.key]}
                  onCheckedChange={(c) => setValue({ ...value, [s.key]: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor={id}>
                    {t(`gatewaySwitches:platformSettings.${s.label}`)}
                  </FieldLabel>
                  <HelpTip content={t(`gatewaySwitches:platformSettings.${s.label}Help`)} />
                </div>
              </Field>
            );
          })}
          {value.new_tenant_allow_model_virtual_keys ? (
            <Alert data-testid="platform-virtual-keys-relay-warning">
              <AlertDescription className="text-xs">
                {t("settings:security.modelVirtualKeysLocalRelayWarning")}
              </AlertDescription>
            </Alert>
          ) : null}
          <Field>
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("gatewaySwitches:platformSettings.effortRounding")}</FieldLabel>
              <HelpTip content={t("gatewaySwitches:platformSettings.effortRoundingHelp")} />
            </div>
            <OptionSelect
              label={t("gatewaySwitches:platformSettings.effortRounding")}
              value={value.effort_rounding}
              options={[
                { value: "up", label: t("gatewaySwitches:platformSettings.effortUp") },
                { value: "down", label: t("gatewaySwitches:platformSettings.effortDown") },
              ]}
              onChange={(v) => {
                if (v === "up" || v === "down") setValue({ ...value, effort_rounding: v });
              }}
            />
          </Field>
          <div
            role="group"
            aria-label={t("gatewaySwitches:platformSettings.d129Heading")}
            className="mt-2 flex flex-col gap-3 rounded-lg border bg-muted/20 p-3.5"
          >
            <p className="text-xs text-muted-foreground">
              {t("gatewaySwitches:platformSettings.d129Hint")}
            </p>
            {D129_SWITCHES.map((s) => {
              const id = `mgw-d129-${s.key}`;
              return (
                <Field key={s.key} orientation="horizontal">
                  <Switch
                    id={id}
                    checked={Boolean(value[s.key])}
                    onCheckedChange={(c) => setValue({ ...value, [s.key]: c })}
                  />
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor={id}>
                      {t(`gatewaySwitches:platformSettings.${s.label}`)}
                    </FieldLabel>
                    <HelpTip content={t(`gatewaySwitches:platformSettings.${s.label}Help`)} />
                  </div>
                </Field>
              );
            })}
            {Boolean(settings.allow_subscription_providers) &&
            !value.allow_subscription_providers ? (
              <Alert variant="destructive" data-testid="disable-subscription-providers-warning">
                <AlertDescription className="text-xs">
                  {t("gatewaySwitches:platformSettings.disableSubscriptionProvidersWarning")}
                </AlertDescription>
              </Alert>
            ) : null}
            <div className="grid gap-3 pt-1 sm:grid-cols-2">
              <Field data-invalid={!maxBytesValid}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-max-bytes">
                    {t("gatewaySwitches:platformSettings.bodyCaptureMaxBytes")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.bodyCaptureMaxBytesHelp")}
                  />
                </div>
                <Input
                  id="mgw-d129-max-bytes"
                  type="number"
                  min={1024}
                  max={65536}
                  disabled={!value.allow_body_capture}
                  aria-invalid={!maxBytesValid}
                  className="tabular-nums"
                  value={maxBytesText}
                  onChange={(e) => setMaxBytesText(e.target.value)}
                />
                {!maxBytesValid ? (
                  <FieldError>
                    {t("gatewaySwitches:platformSettings.bodyCaptureMaxBytesInvalid")}
                  </FieldError>
                ) : null}
              </Field>
              <Field data-invalid={!retentionDaysValid}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-retention-days">
                    {t("gatewaySwitches:platformSettings.bodyCaptureRetentionDays")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.bodyCaptureRetentionDaysHelp")}
                  />
                </div>
                <Input
                  id="mgw-d129-retention-days"
                  type="number"
                  min={1}
                  max={30}
                  disabled={!value.allow_body_capture}
                  aria-invalid={!retentionDaysValid}
                  className="tabular-nums"
                  value={retentionDaysText}
                  onChange={(e) => setRetentionDaysText(e.target.value)}
                />
                {!retentionDaysValid ? (
                  <FieldError>
                    {t("gatewaySwitches:platformSettings.bodyCaptureRetentionDaysInvalid")}
                  </FieldError>
                ) : null}
              </Field>
            </div>
            {!value.allow_body_capture ? (
              <p className="text-xs text-muted-foreground">
                {t("gatewaySwitches:platformSettings.bodyCaptureOffHint")}
              </p>
            ) : null}
            <Field className="pt-1" data-invalid={specsChanged && !specsValid}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="mgw-d129-plugin-allowlist">
                  {t("gatewaySwitches:platformSettings.providerPluginAllowedSpecs")}
                </FieldLabel>
                <HelpTip
                  content={t("gatewaySwitches:platformSettings.providerPluginAllowedSpecsHelp")}
                />
              </div>
              <Textarea
                id="mgw-d129-plugin-allowlist"
                rows={3}
                className="font-mono text-xs"
                aria-invalid={specsChanged && !specsValid}
                placeholder={t(
                  "gatewaySwitches:platformSettings.providerPluginAllowedSpecsPlaceholder",
                )}
                value={allowedSpecsText}
                onChange={(e) => setAllowedSpecsText(e.target.value)}
              />
              {specsChanged && !specsValid ? (
                <FieldError>
                  {t("gatewaySwitches:platformSettings.providerPluginAllowedSpecsInvalid")}
                </FieldError>
              ) : (
                <FieldDescription>
                  {t("gatewaySwitches:platformSettings.providerPluginAllowedSpecsHint")}
                </FieldDescription>
              )}
            </Field>
          </div>
        </FieldGroup>
      </SettingsCardForm>
      <ConfirmDialog
        open={confirmDisableSubs}
        onOpenChange={(open) => {
          setConfirmDisableSubs(open);
          if (!open) save.reset();
        }}
        title={t("gatewaySwitches:platformSettings.disableSubscriptionProvidersTitle")}
        description={t("gatewaySwitches:platformSettings.disableSubscriptionProvidersWarning")}
        error={save.error ? <ErrorAlert error={save.error} /> : null}
        confirmLabel={t("gatewaySwitches:platformSettings.confirmDisableSubscriptionProviders")}
        destructive
        onConfirm={() => save.mutateAsync()}
      />
    </>
  );
}
