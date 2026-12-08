import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["ModelGatewaySettings"];
type BoolKey =
  | "new_tenant_allow_model_virtual_keys"
  | "personal_tokens_manage_model_keys"
  | "audit_virtual_key_requests";

const modelGatewaySettingsKey = () => [...platformKeys.all, "model-gateway-settings"] as const;

const modelGatewaySettingsQuery = () =>
  queryOptions({
    queryKey: modelGatewaySettingsKey(),
    queryFn: () => api.platform.getModelGatewaySettings(),
  });

const SWITCHES = [
  { key: "new_tenant_allow_model_virtual_keys", label: "newTenantVirtualKeys" },
  { key: "personal_tokens_manage_model_keys", label: "personalTokens" },
  { key: "audit_virtual_key_requests", label: "auditRequests" },
] as const satisfies readonly { key: BoolKey; label: string }[];

export function ModelGatewaySettingsCard() {
  const { t } = useTranslation("gatewaySwitches");
  const query = useQuery(modelGatewaySettingsQuery());
  return (
    <QuerySettingsCard
      title={t("platformSettings.title")}
      description={t("platformSettings.description")}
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
  const dirty = JSON.stringify(value) !== JSON.stringify(settings);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateModelGatewaySettings({ body: value }),
    invalidate: [modelGatewaySettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <SettingsCardForm canSave={dirty} saving={save.isPending} onSave={() => save.mutate()}>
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
      </FieldGroup>
    </SettingsCardForm>
  );
}
