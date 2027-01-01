import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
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

const DESTRUCTIVE_D129_KEYS = [
  "allow_body_capture",
  "allow_pii_audit_records",
  "allow_upstream_error_echo",
  "allow_tenant_subscription_plugin_approval",
  "allow_subscription_providers",
] as const;

type DestructiveD129Key = (typeof DESTRUCTIVE_D129_KEYS)[number];

export const modelGatewaySettingsKey = () =>
  [...platformKeys.all, "model-gateway-settings"] as const;

export const modelGatewaySettingsQuery = () =>
  queryOptions({
    queryKey: modelGatewaySettingsKey(),
    queryFn: ({ signal }) => api.platform.getModelGatewaySettings({ signal }),
  });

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

function bytesToKib(bytes: number | undefined): number {
  const raw = bytes ?? 16384;
  return Math.max(1, Math.min(64, Math.round(raw / 1024)));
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
  const [confirmDestructive, setConfirmDestructive] = useState(false);
  const initialSpecs = settings.provider_plugin_allowed_specs ?? [];
  const [allowedSpecsText, setAllowedSpecsText] = useState(initialSpecs.join("\n"));
  const initialMaxKib = bytesToKib(settings.body_capture_max_bytes);
  const [maxKibText, setMaxKibText] = useState(String(initialMaxKib));
  const [retentionDaysText, setRetentionDaysText] = useState(
    String(settings.body_capture_retention_days ?? 7),
  );

  const bodyCaptureOn = Boolean(value.allow_body_capture);
  const anyCaptureRetentionActive = Boolean(
    value.allow_body_capture || value.allow_pii_audit_records || value.allow_upstream_error_echo,
  );
  const showBodyCaptureChildren = bodyCaptureOn || Boolean(value.allow_otlp_body_export);
  const parsedSpecs = parseAllowedSpecs(allowedSpecsText);
  const specsValid = allowedSpecsValid(parsedSpecs);
  const specsChanged = JSON.stringify(parsedSpecs) !== JSON.stringify(initialSpecs);
  const showPluginChildren =
    Boolean(value.allow_provider_plugins) ||
    Boolean(value.allow_tenant_subscription_plugin_approval) ||
    specsChanged;

  const parsedMaxKib = /^\d+$/.test(maxKibText.trim())
    ? Number.parseInt(maxKibText.trim(), 10)
    : Number.NaN;
  const maxKibValid =
    !bodyCaptureOn || (Number.isInteger(parsedMaxKib) && parsedMaxKib >= 1 && parsedMaxKib <= 64);
  const parsedRetentionDays = /^\d+$/.test(retentionDaysText.trim())
    ? Number.parseInt(retentionDaysText.trim(), 10)
    : Number.NaN;
  const retentionDaysValid =
    !anyCaptureRetentionActive ||
    (Number.isInteger(parsedRetentionDays) &&
      parsedRetentionDays >= 1 &&
      parsedRetentionDays <= 30);

  const maxBytesChanged = bodyCaptureOn && maxKibValid && parsedMaxKib !== initialMaxKib;
  const retentionDaysChanged =
    anyCaptureRetentionActive &&
    retentionDaysValid &&
    parsedRetentionDays !== (settings.body_capture_retention_days ?? 7);

  const { provider_plugin_allowed_specs: _unchangedSpecs, ...basePayload } = value;
  const nextPayload: Settings = {
    ...basePayload,
    ...(specsChanged ? { provider_plugin_allowed_specs: parsedSpecs } : {}),
    ...(maxBytesChanged ? { body_capture_max_bytes: parsedMaxKib * 1024 } : {}),
    ...(retentionDaysChanged ? { body_capture_retention_days: parsedRetentionDays } : {}),
  };

  const dirty =
    specsChanged ||
    maxBytesChanged ||
    retentionDaysChanged ||
    JSON.stringify(value) !== JSON.stringify(settings);

  const disablingDestructiveKeys: DestructiveD129Key[] = DESTRUCTIVE_D129_KEYS.filter(
    (key) => Boolean(settings[key]) && !value[key],
  );
  const hasDestructiveDisable = disablingDestructiveKeys.length > 0;

  const advancedDefaultsModifiedCount =
    Number(value.personal_tokens_manage_model_keys) +
    Number(value.audit_virtual_key_requests) +
    Number(value.effort_rounding !== "up");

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

  const handleReset = () => {
    setValue(settings);
    setAllowedSpecsText(initialSpecs.join("\n"));
    setMaxKibText(String(initialMaxKib));
    setRetentionDaysText(String(settings.body_capture_retention_days ?? 7));
    save.reset();
  };

  return (
    <>
      <SettingsCardForm
        canSave={dirty && maxKibValid && retentionDaysValid && (!specsChanged || specsValid)}
        canReset={dirty}
        saving={save.isPending}
        error={confirmDestructive ? null : save.error}
        onSave={() => {
          if (hasDestructiveDisable) {
            save.reset();
            setConfirmDestructive(true);
            return;
          }
          save.mutate();
        }}
        onReset={handleReset}
      >
        <FieldGroup>
          <Field orientation="horizontal">
            <Switch
              id="mgw-setting-new_tenant_allow_model_virtual_keys"
              checked={value.new_tenant_allow_model_virtual_keys}
              disabled={save.isPending}
              onCheckedChange={(c) =>
                setValue({ ...value, new_tenant_allow_model_virtual_keys: c })
              }
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="mgw-setting-new_tenant_allow_model_virtual_keys">
                {t("gatewaySwitches:platformSettings.newTenantVirtualKeys")}
              </FieldLabel>
              <HelpTip content={t("gatewaySwitches:platformSettings.newTenantVirtualKeysHelp")} />
            </div>
          </Field>
          {value.new_tenant_allow_model_virtual_keys ? (
            <Alert data-testid="platform-virtual-keys-relay-warning">
              <AlertDescription className="text-xs">
                {t("settings:security.modelVirtualKeysLocalRelayWarning")}
              </AlertDescription>
            </Alert>
          ) : null}

          <AdvancedSection
            title={t("gatewaySwitches:platformSettings.baseDefaultsAdvanced")}
            description={t("gatewaySwitches:platformSettings.baseDefaultsAdvancedHelp")}
            badge={
              advancedDefaultsModifiedCount > 0
                ? t("gatewaySwitches:platformSettings.baseDefaultsModifiedBadge", {
                    count: advancedDefaultsModifiedCount,
                  })
                : undefined
            }
            testId="mgw-base-defaults-advanced"
          >
            <Field orientation="horizontal">
              <Switch
                id="mgw-setting-personal_tokens_manage_model_keys"
                checked={value.personal_tokens_manage_model_keys}
                disabled={save.isPending}
                onCheckedChange={(c) =>
                  setValue({ ...value, personal_tokens_manage_model_keys: c })
                }
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="mgw-setting-personal_tokens_manage_model_keys">
                  {t("gatewaySwitches:platformSettings.personalTokens")}
                </FieldLabel>
                <HelpTip content={t("gatewaySwitches:platformSettings.personalTokensHelp")} />
              </div>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="mgw-setting-audit_virtual_key_requests"
                checked={value.audit_virtual_key_requests}
                disabled={save.isPending}
                onCheckedChange={(c) => setValue({ ...value, audit_virtual_key_requests: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="mgw-setting-audit_virtual_key_requests">
                  {t("gatewaySwitches:platformSettings.auditRequests")}
                </FieldLabel>
                <HelpTip content={t("gatewaySwitches:platformSettings.auditRequestsHelp")} />
              </div>
            </Field>
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel>{t("gatewaySwitches:platformSettings.effortRounding")}</FieldLabel>
                <HelpTip content={t("gatewaySwitches:platformSettings.effortRoundingHelp")} />
              </div>
              <OptionSelect
                label={t("gatewaySwitches:platformSettings.effortRounding")}
                value={value.effort_rounding}
                disabled={save.isPending}
                options={[
                  { value: "up", label: t("gatewaySwitches:platformSettings.effortUp") },
                  { value: "down", label: t("gatewaySwitches:platformSettings.effortDown") },
                ]}
                onChange={(v) => {
                  if (v === "up" || v === "down") setValue({ ...value, effort_rounding: v });
                }}
              />
            </Field>
          </AdvancedSection>

          <div
            role="group"
            aria-label={t("gatewaySwitches:platformSettings.d129Heading")}
            className="flex flex-col gap-4 border-t pt-4"
          >
            <div className="flex flex-col gap-0.5">
              <span className="text-sm font-medium text-foreground">
                {t("gatewaySwitches:platformSettings.d129Heading")}
              </span>
              <p className="text-xs text-muted-foreground">
                {t("gatewaySwitches:platformSettings.d129Hint")}
              </p>
            </div>

            {hasDestructiveDisable ? (
              <Alert variant="destructive" data-testid="disable-d129-destructive-warning">
                <AlertDescription className="flex flex-col gap-1 text-xs">
                  <p>{t("gatewaySwitches:platformSettings.destructiveDisableLead")}</p>
                  <ul className="list-disc pl-4">
                    {disablingDestructiveKeys.map((key) => (
                      <li key={key}>
                        {t(`gatewaySwitches:platformSettings.destructiveItems.${key}`)}
                      </li>
                    ))}
                  </ul>
                </AlertDescription>
              </Alert>
            ) : null}

            <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3.5">
              <span className="text-xs font-medium text-foreground">
                {t("gatewaySwitches:platformSettings.sections.contentCapture")}
              </span>
              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_body_capture"
                  checked={Boolean(value.allow_body_capture)}
                  disabled={save.isPending}
                  onCheckedChange={(c) =>
                    setValue({
                      ...value,
                      allow_body_capture: c,
                      ...(c ? {} : { allow_otlp_body_export: false }),
                    })
                  }
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_body_capture">
                    {t("gatewaySwitches:platformSettings.allowBodyCapture")}
                  </FieldLabel>
                  <HelpTip content={t("gatewaySwitches:platformSettings.allowBodyCaptureHelp")} />
                </div>
              </Field>
              {showBodyCaptureChildren ? (
                <div className="flex flex-col gap-3 pl-6">
                  <Field orientation="horizontal">
                    <Switch
                      id="mgw-d129-allow_otlp_body_export"
                      checked={Boolean(value.allow_otlp_body_export)}
                      disabled={save.isPending || !bodyCaptureOn}
                      onCheckedChange={(c) => setValue({ ...value, allow_otlp_body_export: c })}
                    />
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="mgw-d129-allow_otlp_body_export">
                        {t("gatewaySwitches:platformSettings.allowOtlpBodyExport")}
                      </FieldLabel>
                      <HelpTip
                        content={t("gatewaySwitches:platformSettings.allowOtlpBodyExportHelp")}
                      />
                    </div>
                  </Field>
                  <div className="grid gap-4 sm:grid-cols-2">
                    <Field data-invalid={!maxKibValid}>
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
                        min={1}
                        max={64}
                        disabled={save.isPending || !bodyCaptureOn}
                        aria-invalid={!maxKibValid}
                        className="tabular-nums"
                        value={maxKibText}
                        onChange={(e) => setMaxKibText(e.target.value)}
                      />
                      {!maxKibValid ? (
                        <FieldError>
                          {t("gatewaySwitches:platformSettings.bodyCaptureMaxBytesInvalid")}
                        </FieldError>
                      ) : null}
                    </Field>
                  </div>
                </div>
              ) : null}

              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_pii_audit_records"
                  checked={Boolean(value.allow_pii_audit_records)}
                  disabled={save.isPending}
                  onCheckedChange={(c) => setValue({ ...value, allow_pii_audit_records: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_pii_audit_records">
                    {t("gatewaySwitches:platformSettings.allowPiiAuditRecords")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.allowPiiAuditRecordsHelp")}
                  />
                </div>
              </Field>

              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_upstream_error_echo"
                  checked={Boolean(value.allow_upstream_error_echo)}
                  disabled={save.isPending}
                  onCheckedChange={(c) => setValue({ ...value, allow_upstream_error_echo: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_upstream_error_echo">
                    {t("gatewaySwitches:platformSettings.allowUpstreamErrorEcho")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.allowUpstreamErrorEchoHelp")}
                  />
                </div>
              </Field>

              <div className="grid gap-4 pt-1 sm:grid-cols-2">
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
                    disabled={save.isPending || !anyCaptureRetentionActive}
                    aria-invalid={!retentionDaysValid}
                    className="tabular-nums"
                    value={retentionDaysText}
                    onChange={(e) => setRetentionDaysText(e.target.value)}
                  />
                  {!retentionDaysValid ? (
                    <FieldError>
                      {t("gatewaySwitches:platformSettings.bodyCaptureRetentionDaysInvalid")}
                    </FieldError>
                  ) : !anyCaptureRetentionActive ? (
                    <FieldDescription>
                      {t("gatewaySwitches:platformSettings.bodyCaptureOffHint")}
                    </FieldDescription>
                  ) : null}
                </Field>
              </div>
            </div>

            <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3.5">
              <span className="text-xs font-medium text-foreground">
                {t("gatewaySwitches:platformSettings.sections.guardrails")}
              </span>
              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_policy_system_prompt"
                  checked={Boolean(value.allow_policy_system_prompt)}
                  disabled={save.isPending}
                  onCheckedChange={(c) => setValue({ ...value, allow_policy_system_prompt: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_policy_system_prompt">
                    {t("gatewaySwitches:platformSettings.allowPolicySystemPrompt")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.allowPolicySystemPromptHelp")}
                  />
                </div>
              </Field>
              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_policy_regex"
                  checked={Boolean(value.allow_policy_regex)}
                  disabled={save.isPending}
                  onCheckedChange={(c) => setValue({ ...value, allow_policy_regex: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_policy_regex">
                    {t("gatewaySwitches:platformSettings.allowPolicyRegex")}
                  </FieldLabel>
                  <HelpTip content={t("gatewaySwitches:platformSettings.allowPolicyRegexHelp")} />
                </div>
              </Field>
            </div>

            <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3.5">
              <span className="text-xs font-medium text-foreground">
                {t("gatewaySwitches:platformSettings.sections.subscriptionsAndPlugins")}
              </span>
              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_subscription_providers"
                  checked={Boolean(value.allow_subscription_providers)}
                  disabled={save.isPending}
                  onCheckedChange={(c) => setValue({ ...value, allow_subscription_providers: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_subscription_providers">
                    {t("gatewaySwitches:platformSettings.allowSubscriptionProviders")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.allowSubscriptionProvidersHelp")}
                  />
                </div>
              </Field>
              <Field orientation="horizontal">
                <Switch
                  id="mgw-d129-allow_provider_plugins"
                  checked={Boolean(value.allow_provider_plugins)}
                  disabled={save.isPending}
                  onCheckedChange={(c) =>
                    setValue({
                      ...value,
                      allow_provider_plugins: c,
                      ...(c ? {} : { allow_tenant_subscription_plugin_approval: false }),
                    })
                  }
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgw-d129-allow_provider_plugins">
                    {t("gatewaySwitches:platformSettings.allowProviderPlugins")}
                  </FieldLabel>
                  <HelpTip
                    content={t("gatewaySwitches:platformSettings.allowProviderPluginsHelp")}
                  />
                </div>
              </Field>
              {showPluginChildren ? (
                <div className="flex flex-col gap-3 pl-6">
                  <Field data-invalid={specsChanged && !specsValid}>
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="mgw-d129-plugin-allowlist">
                        {t("gatewaySwitches:platformSettings.providerPluginAllowedSpecs")}
                      </FieldLabel>
                      <HelpTip
                        content={t(
                          "gatewaySwitches:platformSettings.providerPluginAllowedSpecsHelp",
                        )}
                      />
                    </div>
                    <Textarea
                      id="mgw-d129-plugin-allowlist"
                      rows={3}
                      className="font-mono text-xs"
                      disabled={save.isPending}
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
                  <Field orientation="horizontal">
                    <Switch
                      id="mgw-d129-allow_tenant_subscription_plugin_approval"
                      checked={Boolean(value.allow_tenant_subscription_plugin_approval)}
                      disabled={save.isPending || !value.allow_provider_plugins}
                      onCheckedChange={(c) =>
                        setValue({ ...value, allow_tenant_subscription_plugin_approval: c })
                      }
                    />
                    <div className="flex items-center gap-1.5">
                      <FieldLabel htmlFor="mgw-d129-allow_tenant_subscription_plugin_approval">
                        {t(
                          "gatewaySwitches:platformSettings.allowTenantSubscriptionPluginApproval",
                        )}
                      </FieldLabel>
                      <HelpTip
                        content={t(
                          "gatewaySwitches:platformSettings.allowTenantSubscriptionPluginApprovalHelp",
                        )}
                      />
                    </div>
                  </Field>
                </div>
              ) : null}
            </div>
          </div>
        </FieldGroup>
      </SettingsCardForm>
      <ConfirmDialog
        open={confirmDestructive}
        onOpenChange={(open) => {
          setConfirmDestructive(open);
          if (!open) save.reset();
        }}
        title={t("gatewaySwitches:platformSettings.destructiveDisableTitle")}
        description={t("gatewaySwitches:platformSettings.destructiveDisableLead")}
        error={save.error ? <ErrorAlert error={save.error} /> : null}
        confirmLabel={t("gatewaySwitches:platformSettings.confirmDestructiveDisable")}
        destructive
        onConfirm={() => save.mutateAsync()}
      >
        <ul className="list-disc pl-5 text-xs text-muted-foreground">
          {disablingDestructiveKeys.map((key) => (
            <li key={key}>{t(`gatewaySwitches:platformSettings.destructiveItems.${key}`)}</li>
          ))}
        </ul>
      </ConfirmDialog>
    </>
  );
}
