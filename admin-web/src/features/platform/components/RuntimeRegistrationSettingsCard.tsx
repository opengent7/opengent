import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys, runtimeRegistrationSettingsQuery } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["RuntimeRegistrationSettings"];
type AutoPromote = Settings["auto_promote"];
type RuntimeRegistrationSettingsFormProps = { settings: Settings };

export function RuntimeRegistrationSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(runtimeRegistrationSettingsQuery());
  return (
    <QuerySettingsCard
      title={t("runtimes.registrationSettings.title")}
      query={query}
      testId="runtime-registration-settings-card"
    >
      {(settings) => (
        <RuntimeRegistrationSettingsForm
          key={`${settings.auto_verify_on_register}:${settings.auto_promote}`}
          settings={settings}
        />
      )}
    </QuerySettingsCard>
  );
}

export function RuntimeRegistrationSettingsForm({
  settings,
}: RuntimeRegistrationSettingsFormProps) {
  const { t } = useTranslation(["platform", "settings"]);
  const [autoVerify, setAutoVerify] = useState(settings.auto_verify_on_register);
  const [autoPromote, setAutoPromote] = useState<AutoPromote>(settings.auto_promote);
  const dirty =
    autoVerify !== settings.auto_verify_on_register || autoPromote !== settings.auto_promote;
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateRuntimeRegistrationSettings({
        body: { auto_verify_on_register: autoVerify, auto_promote: autoPromote },
      }),
    invalidate: [platformKeys.runtimeRegistrationSettings()],
    success: t("settings:saved"),
  });
  return (
    <SettingsCardForm canSave={dirty} saving={save.isPending} onSave={() => save.mutate()}>
      <p className="mb-4 text-xs text-muted-foreground">
        {t("platform:runtimes.registrationSettings.description")}
      </p>
      <FieldGroup>
        <Field orientation="horizontal">
          <Switch
            id="runtime-registration-auto-verify"
            checked={autoVerify}
            onCheckedChange={setAutoVerify}
          />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="runtime-registration-auto-verify">
              {t("platform:runtimes.registrationSettings.autoVerify")}
            </FieldLabel>
            <HelpTip content={t("platform:runtimes.registrationSettings.autoVerifyHelp")} />
          </div>
        </Field>
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("platform:runtimes.registrationSettings.autoPromote")}</FieldLabel>
            <HelpTip
              content={t(`platform:runtimes.registrationSettings.promoteHelp.${autoPromote}`)}
            />
          </div>
          <OptionSelect
            label={t("platform:runtimes.registrationSettings.autoPromote")}
            className="w-80"
            value={autoPromote}
            options={(["manual", "on_verified"] as const).map((mode) => ({
              value: mode,
              label: t(`platform:runtimes.registrationSettings.promoteModes.${mode}`),
            }))}
            onChange={(value) => setAutoPromote(value === "on_verified" ? "on_verified" : "manual")}
          />
        </Field>
      </FieldGroup>
    </SettingsCardForm>
  );
}
