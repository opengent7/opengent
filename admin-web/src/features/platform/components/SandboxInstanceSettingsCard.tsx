import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { HelpTip } from "~/components/HelpTip";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxInstanceSettings"];
type SandboxInstanceFormProps = { settings: Settings };

const WARNING_PRESET_VALUES = ["0", "5", "15", "30", "60"] as const;
type WarningPresetOption = (typeof WARNING_PRESET_VALUES)[number] | "custom";

function initialPresetFor(minutes: number): WarningPresetOption {
  const s = String(minutes);
  return (WARNING_PRESET_VALUES as readonly string[]).includes(s)
    ? (s as (typeof WARNING_PRESET_VALUES)[number])
    : "custom";
}

const sandboxInstanceSettingsKey = () =>
  [...platformKeys.all, "sandbox-instance-settings"] as const;

const sandboxInstanceSettingsQuery = () =>
  queryOptions({
    queryKey: sandboxInstanceSettingsKey(),
    queryFn: ({ signal }) => api.platform.getSandboxInstanceSettings({ signal }),
  });

export function warningMinutesValid(v: string): boolean {
  return /^\d+$/.test(v) && Number(v) <= 240;
}

export function SandboxInstanceSettingsCard() {
  const { t } = useTranslation("sandboxSwitches");
  const query = useQuery(sandboxInstanceSettingsQuery());
  return (
    <QuerySettingsCard title={t("settings.title")} query={query} skeletonClassName="h-24">
      {(settings) => <SandboxInstanceForm key={JSON.stringify(settings)} settings={settings} />}
    </QuerySettingsCard>
  );
}

function SandboxInstanceForm({ settings }: SandboxInstanceFormProps) {
  const { t } = useTranslation(["sandboxSwitches", "settings"]);
  const [notify, setNotify] = useState(settings.session_restart_notify_tenant_admins);
  const [preset, setPreset] = useState<WarningPresetOption>(() =>
    initialPresetFor(settings.session_restart_warning_minutes),
  );
  const [minutes, setMinutes] = useState(String(settings.session_restart_warning_minutes));
  const [reapply, setReapply] = useState(settings.egress_reapply_on_startup);
  const valid = warningMinutesValid(minutes);
  const dirty =
    notify !== settings.session_restart_notify_tenant_admins ||
    minutes !== String(settings.session_restart_warning_minutes) ||
    reapply !== settings.egress_reapply_on_startup;
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSandboxInstanceSettings({
        body: {
          session_restart_notify_tenant_admins: notify,
          session_restart_warning_minutes: Number(minutes),
          egress_reapply_on_startup: reapply,
        },
      }),
    invalidate: [sandboxInstanceSettingsKey()],
    success: t("settings:saved"),
    toastError: false,
  });

  const handleReset = () => {
    setNotify(settings.session_restart_notify_tenant_admins);
    setPreset(initialPresetFor(settings.session_restart_warning_minutes));
    setMinutes(String(settings.session_restart_warning_minutes));
    setReapply(settings.egress_reapply_on_startup);
    save.reset();
  };

  return (
    <SettingsCardForm
      canSave={dirty && valid}
      canReset={dirty}
      saving={save.isPending}
      error={save.error}
      onSave={() => save.mutate()}
      onReset={handleReset}
    >
      <FieldGroup>
        <Field orientation="horizontal">
          <Switch
            id="sandbox-notify-admins"
            checked={notify}
            disabled={save.isPending}
            onCheckedChange={setNotify}
          />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-notify-admins">
              {t("sandboxSwitches:settings.notifyAdmins")}
            </FieldLabel>
            <HelpTip content={t("sandboxSwitches:settings.notifyAdminsHelp")} />
          </div>
        </Field>
        <Field data-invalid={!valid || undefined}>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("sandboxSwitches:settings.warningMinutes")}</FieldLabel>
            <HelpTip content={t("sandboxSwitches:settings.warningMinutesHelp")} />
          </div>
          <ToggleGroup
            variant="outline"
            size="sm"
            className="flex-wrap"
            aria-label={t("sandboxSwitches:settings.warningMinutes")}
            value={[preset]}
            onValueChange={(nextValues) => {
              const next = nextValues[0] as WarningPresetOption | undefined;
              if (!next) return;
              setPreset(next);
              if (next !== "custom") {
                setMinutes(next);
              }
            }}
          >
            {([...WARNING_PRESET_VALUES, "custom"] as const).map((option) => (
              <ToggleGroupItem key={option} value={option} disabled={save.isPending}>
                {t(`sandboxSwitches:settings.warningPresets.${option}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          {preset === "custom" ? (
            <div className="flex flex-col gap-1.5 pt-1">
              <FieldLabel htmlFor="sandbox-warning-minutes" className="sr-only">
                {t("sandboxSwitches:settings.warningCustomLabel")}
              </FieldLabel>
              <Input
                id="sandbox-warning-minutes"
                className="w-32 tabular-nums"
                inputMode="numeric"
                disabled={save.isPending}
                value={minutes}
                aria-invalid={!valid || undefined}
                onChange={(e) => setMinutes(e.target.value.trim())}
              />
              {!valid ? (
                <FieldError>{t("sandboxSwitches:settings.warningMinutesInvalid")}</FieldError>
              ) : (
                <FieldDescription>
                  {t("sandboxSwitches:settings.warningRangeHint")}
                </FieldDescription>
              )}
            </div>
          ) : null}
        </Field>
        <AdvancedSection
          title={t("sandboxSwitches:settings.advancedOps")}
          description={t("sandboxSwitches:settings.advancedOpsDescription")}
          defaultOpen={settings.egress_reapply_on_startup}
          testId="sandbox-instance-advanced"
        >
          <Field orientation="horizontal">
            <Switch
              id="sandbox-reapply-startup"
              checked={reapply}
              disabled={save.isPending}
              onCheckedChange={setReapply}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-reapply-startup">
                {t("sandboxSwitches:settings.reapplyOnStartup")}
              </FieldLabel>
              <HelpTip content={t("sandboxSwitches:settings.reapplyOnStartupHelp")} />
            </div>
          </Field>
        </AdvancedSection>
      </FieldGroup>
    </SettingsCardForm>
  );
}
