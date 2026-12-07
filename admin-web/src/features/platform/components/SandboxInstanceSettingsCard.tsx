import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { platformKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxInstanceSettings"];
type SandboxInstanceFormProps = { settings: Settings };

export const sandboxInstanceSettingsKey = () =>
  [...platformKeys.all, "sandbox-instance-settings"] as const;

export const sandboxInstanceSettingsQuery = () =>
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
    <Card>
      <CardHeader>
        <CardTitle>{t("settings.title")}</CardTitle>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-24" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} />
        </CardContent>
      ) : (
        <SandboxInstanceForm key={JSON.stringify(query.data)} settings={query.data} />
      )}
    </Card>
  );
}

function SandboxInstanceForm({ settings }: SandboxInstanceFormProps) {
  const { t } = useTranslation(["sandboxSwitches", "common", "settings"]);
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
    <>
      <CardContent>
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
          <Field orientation="horizontal">
            <Switch id="sandbox-reapply-startup" checked={reapply} onCheckedChange={setReapply} />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-reapply-startup">
                {t("sandboxSwitches:settings.reapplyOnStartup")}
              </FieldLabel>
              <HelpTip content={t("sandboxSwitches:settings.reapplyOnStartupHelp")} />
            </div>
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button disabled={!dirty || !valid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
