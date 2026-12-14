import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
          key={`${settings.auto_verify_on_register}:${settings.auto_promote}:${(settings.promotion_requires ?? []).join(",")}`}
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
  const hasExplicitGates = settings.promotion_requires !== undefined;
  const initialRequireGateB = hasExplicitGates
    ? settings.promotion_requires!.includes("gate_b")
    : true;
  const [autoVerify, setAutoVerify] = useState(settings.auto_verify_on_register);
  const [autoPromote, setAutoPromote] = useState<AutoPromote>(settings.auto_promote);
  const [requireGateB, setRequireGateB] = useState(initialRequireGateB);
  const [confirmDisableGateB, setConfirmDisableGateB] = useState(false);
  const gatesChanged = requireGateB !== initialRequireGateB;
  const disablingGateB = initialRequireGateB && !requireGateB;
  const dirty =
    autoVerify !== settings.auto_verify_on_register ||
    autoPromote !== settings.auto_promote ||
    gatesChanged;
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateRuntimeRegistrationSettings({
        body: {
          auto_verify_on_register: autoVerify,
          auto_promote: autoPromote,
          ...(hasExplicitGates || gatesChanged
            ? { promotion_requires: requireGateB ? ["selfcheck", "gate_b"] : ["selfcheck"] }
            : {}),
        },
      }),
    invalidate: [platformKeys.runtimeRegistrationSettings()],
    success: t("settings:saved"),
  });
  return (
    <>
      <SettingsCardForm
        canSave={dirty}
        saving={save.isPending}
        onSave={() => {
          if (disablingGateB) {
            setConfirmDisableGateB(true);
            return;
          }
          save.mutate();
        }}
      >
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
          <Field orientation="horizontal">
            <Switch
              id="runtime-registration-require-gate-b"
              checked={requireGateB}
              onCheckedChange={setRequireGateB}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="runtime-registration-require-gate-b">
                {t("platform:runtimes.registrationSettings.requireGateB")}
              </FieldLabel>
              <HelpTip content={t("platform:runtimes.registrationSettings.requireGateBHelp")} />
            </div>
          </Field>
          {initialRequireGateB && !requireGateB ? (
            <Alert variant="destructive" data-testid="runtime-gate-b-downgrade-warning">
              <AlertDescription className="text-xs">
                {t("platform:runtimes.registrationSettings.requireGateBDowngradeWarning")}
              </AlertDescription>
            </Alert>
          ) : null}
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
              onChange={(value) =>
                setAutoPromote(value === "on_verified" ? "on_verified" : "manual")
              }
            />
          </Field>
        </FieldGroup>
      </SettingsCardForm>
      <ConfirmDialog
        open={confirmDisableGateB}
        onOpenChange={setConfirmDisableGateB}
        title={t("platform:runtimes.registrationSettings.requireGateBDowngradeTitle")}
        description={t("platform:runtimes.registrationSettings.requireGateBDowngradeWarning")}
        confirmLabel={t("platform:runtimes.registrationSettings.confirmDisableGateB")}
        destructive
        typeToConfirm="gate_b"
        onConfirm={() => save.mutateAsync()}
      />
    </>
  );
}
