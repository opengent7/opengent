import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Badge } from "~/components/ui/badge";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxDriverSettings"];
type HiddenDriver = Settings["hidden_drivers"][number];

const sandboxDriverSettingsKey = () => [...platformKeys.all, "sandbox-driver-settings"] as const;

const sandboxDriverSettingsQuery = () =>
  queryOptions({
    queryKey: sandboxDriverSettingsKey(),
    queryFn: () => api.platform.getSandboxDriverSettings(),
  });

export function SandboxDriverSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(sandboxDriverSettingsQuery());
  return (
    <QuerySettingsCard title={t("sandboxDrivers.title")} query={query}>
      {(settings) => <SandboxDriverSettingsForm settings={settings} />}
    </QuerySettingsCard>
  );
}

type SandboxDriverSettingsFormProps = { settings: Settings };

export function SandboxDriverSettingsForm({ settings }: SandboxDriverSettingsFormProps) {
  const { t, i18n } = useTranslation(["platform", "machines", "settings"]);
  const serverHiddenKey = [...settings.hidden_drivers].sort().join(",");
  const [prevServerHiddenKey, setPrevServerHiddenKey] = useState(serverHiddenKey);
  const [hidden, setHidden] = useState<string[]>(settings.hidden_drivers);
  if (serverHiddenKey !== prevServerHiddenKey) {
    setPrevServerHiddenKey(serverHiddenKey);
    setHidden(settings.hidden_drivers);
  }
  const registered = [...new Set(settings.registered_drivers ?? [])];
  const dirty = [...hidden].sort().join(",") !== [...settings.hidden_drivers].sort().join(",");
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSandboxDriverSettings({
        body: { hidden_drivers: hidden as HiddenDriver[] },
      }),
    invalidate: [sandboxDriverSettingsKey(), tenantKeys.root],
    success: t("settings:saved"),
  });
  const driverLabel = (driver: string) => {
    const key = `machines:sandbox.drivers.${driver}`;
    return i18n.exists(key) ? t(key as never) : driver;
  };
  return (
    <SettingsCardForm canSave={dirty} saving={save.isPending} onSave={() => save.mutate()}>
      <FieldGroup>
        {registered.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("platform:sandboxDrivers.empty")}</p>
        ) : null}
        {registered.map((driver) => {
          const id = `sandbox-driver-${driver}`;
          const label = driverLabel(driver);
          return (
            <Field key={driver} orientation="horizontal">
              <Switch
                id={id}
                checked={!hidden.includes(driver)}
                onCheckedChange={(on) =>
                  setHidden(on ? hidden.filter((d) => d !== driver) : [...hidden, driver])
                }
              />
              <div className="flex items-center gap-2">
                <FieldLabel htmlFor={id}>{label}</FieldLabel>
                {label !== driver ? (
                  <Badge variant="outline" className="font-mono text-xs font-normal">
                    {driver}
                  </Badge>
                ) : null}
              </div>
            </Field>
          );
        })}
        <p className="text-xs text-muted-foreground">{t("platform:sandboxDrivers.effect")}</p>
      </FieldGroup>
    </SettingsCardForm>
  );
}
