import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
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
    toastError: false,
  });

  const handleReset = () => {
    setAutoVerify(settings.auto_verify_on_register);
    setAutoPromote(settings.auto_promote);
    setRequireGateB(initialRequireGateB);
    save.reset();
  };

  return (
    <>
      <SettingsCardForm
        canSave={dirty}
        canReset={dirty}
        saving={save.isPending}
        error={confirmDisableGateB ? null : save.error}
        onSave={() => {
          if (disablingGateB) {
            save.reset();
            setConfirmDisableGateB(true);
            return;
          }
          save.mutate();
        }}
        onReset={handleReset}
      >
        <p className="text-xs text-muted-foreground">
          {t("platform:runtimes.registrationSettings.description")}
        </p>
        <FieldGroup>
          <Field orientation="horizontal">
            <Switch
              id="runtime-registration-auto-verify"
              checked={autoVerify}
              disabled={save.isPending}
              onCheckedChange={setAutoVerify}
            />
            <FieldContent>
              <FieldLabel htmlFor="runtime-registration-auto-verify">
                {t("platform:runtimes.registrationSettings.autoVerify")}
              </FieldLabel>
              <FieldDescription>
                {t("platform:runtimes.registrationSettings.autoVerifyHelp")}
              </FieldDescription>
            </FieldContent>
          </Field>

          <Field orientation="horizontal">
            <Switch
              id="runtime-registration-auto-promote"
              checked={autoPromote === "on_verified"}
              disabled={save.isPending}
              onCheckedChange={(on) => setAutoPromote(on ? "on_verified" : "manual")}
            />
            <FieldContent>
              <FieldLabel htmlFor="runtime-registration-auto-promote">
                {t("platform:runtimes.registrationSettings.autoPromoteSwitch")}
              </FieldLabel>
              <FieldDescription>
                {t(`platform:runtimes.registrationSettings.promoteHelp.${autoPromote}`)}
              </FieldDescription>
            </FieldContent>
          </Field>

          {!autoVerify && autoPromote === "on_verified" ? (
            <Alert data-testid="runtime-auto-promote-without-verify-warning">
              <TriangleAlertIcon />
              <AlertDescription className="text-xs">
                {t("platform:runtimes.registrationSettings.autoPromoteWithoutVerifyWarning")}
              </AlertDescription>
            </Alert>
          ) : null}

          <AdvancedSection
            title={t("platform:runtimes.registrationSettings.advancedVerificationTitle")}
            description={t("platform:runtimes.registrationSettings.advancedVerificationHelp")}
            defaultOpen={!initialRequireGateB}
            forceOpen={!requireGateB}
            testId="runtime-registration-advanced"
          >
            <Field orientation="horizontal">
              <Switch
                id="runtime-registration-require-gate-b"
                checked={requireGateB}
                disabled={save.isPending}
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
          </AdvancedSection>
        </FieldGroup>
      </SettingsCardForm>
      <ConfirmDialog
        open={confirmDisableGateB}
        onOpenChange={(open) => {
          setConfirmDisableGateB(open);
          if (!open) save.reset();
        }}
        title={t("platform:runtimes.registrationSettings.requireGateBDowngradeTitle")}
        description={t("platform:runtimes.registrationSettings.requireGateBDowngradeWarning")}
        error={save.error ? <ErrorAlert error={save.error} /> : null}
        confirmLabel={t("platform:runtimes.registrationSettings.confirmDisableGateB")}
        destructive
        onConfirm={() => save.mutateAsync()}
      />
    </>
  );
}
