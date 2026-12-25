import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["InstanceLogSettings"];
type InstanceLogFormProps = { settings: Settings };

const instanceLogSettingsKey = () => [...platformKeys.all, "instance-log-settings"] as const;

const instanceLogSettingsQuery = () =>
  queryOptions({
    queryKey: instanceLogSettingsKey(),
    queryFn: ({ signal }) => api.platform.getInstanceLogSettings({ signal }),
  });

export function InstanceLogSettingsCard() {
  const { t } = useTranslation("visibilitySwitches");
  const query = useQuery(instanceLogSettingsQuery());
  return (
    <QuerySettingsCard title={t("instanceLogs.title")} query={query}>
      {(settings) => <InstanceLogForm key={String(settings.redact_secrets)} settings={settings} />}
    </QuerySettingsCard>
  );
}

function InstanceLogForm({ settings }: InstanceLogFormProps) {
  const { t } = useTranslation(["visibilitySwitches", "settings"]);
  const [redact, setRedact] = useState(settings.redact_secrets);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateInstanceLogSettings({ body: { redact_secrets: redact } }),
    invalidate: [instanceLogSettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <SettingsCardForm
      canSave={redact !== settings.redact_secrets}
      saving={save.isPending}
      onSave={() => save.mutate()}
    >
      <FieldGroup>
        <p className="text-xs text-muted-foreground">
          {t("visibilitySwitches:instanceLogs.description")}
        </p>
        <Field orientation="horizontal">
          <Switch id="instance-log-redact" checked={redact} onCheckedChange={setRedact} />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="instance-log-redact">
              {t("visibilitySwitches:instanceLogs.redactSecrets")}
            </FieldLabel>
            <HelpTip content={t("visibilitySwitches:instanceLogs.redactSecretsHelp")} />
          </div>
        </Field>
      </FieldGroup>
    </SettingsCardForm>
  );
}
