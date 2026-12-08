import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { HelpTip } from "~/components/HelpTip";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxInstanceSettings"];
type SandboxInstanceFormProps = { settings: Settings };

const sandboxInstanceSettingsKey = () =>
  [...platformKeys.all, "sandbox-instance-settings"] as const;

const sandboxInstanceSettingsQuery = () =>
  queryOptions({
    queryKey: sandboxInstanceSettingsKey(),
    queryFn: () => api.platform.getSandboxInstanceSettings(),
  });

export function warningMinutesValid(v: string): boolean {
  return /^\d+$/.test(v) && Number(v) <= 240;
}

export function SandboxInstanceSettingsCard() {
  const { t } = useTranslation("sandboxSwitches");
  const query = useQuery(sandboxInstanceSettingsQuery());
  return (
    <QuerySettingsCard
      title={t("settings.title")}
      description={t("settings.description")}
      query={query}
      skeletonClassName="h-24"
    >
      {(settings) => <SandboxInstanceForm key={JSON.stringify(settings)} settings={settings} />}
    </QuerySettingsCard>
  );
}

function SandboxInstanceForm({ settings }: SandboxInstanceFormProps) {
  const { t } = useTranslation(["sandboxSwitches", "settings"]);
  const [notify, setNotify] = useState(settings.session_restart_notify_tenant_admins);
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
  });
  return (
    <SettingsCardForm canSave={dirty && valid} saving={save.isPending} onSave={() => save.mutate()}>
      <FieldGroup>
        <Field orientation="horizontal">
          <Switch id="sandbox-notify-admins" checked={notify} onCheckedChange={setNotify} />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-notify-admins">
              {t("sandboxSwitches:settings.notifyAdmins")}
            </FieldLabel>
            <HelpTip content={t("sandboxSwitches:settings.notifyAdminsHelp")} />
          </div>
        </Field>
        <Field data-invalid={!valid || undefined}>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-warning-minutes">
              {t("sandboxSwitches:settings.warningMinutes")}
            </FieldLabel>
            <HelpTip content={t("sandboxSwitches:settings.warningMinutesHelp")} />
          </div>
          <Input
            id="sandbox-warning-minutes"
            className="w-32 tabular-nums"
            inputMode="numeric"
            value={minutes}
            aria-invalid={!valid || undefined}
            onChange={(e) => setMinutes(e.target.value.trim())}
          />
          {!valid ? (
            <FieldError>{t("sandboxSwitches:settings.warningMinutesInvalid")}</FieldError>
          ) : null}
        </Field>
        <AdvancedSection
          title={t("sandboxSwitches:settings.advancedOps")}
          description={t("sandboxSwitches:settings.advancedOpsDescription")}
          defaultOpen={settings.egress_reapply_on_startup}
          testId="sandbox-instance-advanced"
        >
          <Field orientation="horizontal">
            <Switch id="sandbox-reapply-startup" checked={reapply} onCheckedChange={setReapply} />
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
