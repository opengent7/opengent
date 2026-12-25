import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { Button } from "~/components/ui/button";
import { Badge } from "~/components/ui/badge";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";
import { isBuiltinDriver } from "~/features/machines/api";
import { platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxDriverSettings"];

const sandboxDriverSettingsKey = () => [...platformKeys.all, "sandbox-driver-settings"] as const;

const sandboxDriverSettingsQuery = () =>
  queryOptions({
    queryKey: sandboxDriverSettingsKey(),
    queryFn: ({ signal }) => api.platform.getSandboxDriverSettings({ signal }),
  });

export function SandboxDriverSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(sandboxDriverSettingsQuery());
  return (
    <QuerySettingsCard title={t("sandboxDrivers.title")} query={query}>
      {(settings) => (
        <SandboxDriverSettingsForm
          key={JSON.stringify(settings)}
          onReload={() => void query.refetch()}
          settings={settings}
        />
      )}
    </QuerySettingsCard>
  );
}

type SandboxDriverSettingsFormProps = { settings: Settings; onReload?: () => void };

export function SandboxDriverSettingsForm({ settings, onReload }: SandboxDriverSettingsFormProps) {
  const { t, i18n } = useTranslation(["platform", "machines", "settings"]);
  const extensions = (settings.extension_drivers ?? []).filter((d) => !isBuiltinDriver(d.key));
  const [hidden, setHidden] = useState<string[]>(settings.hidden_drivers);
  const [extensionHidden, setExtensionHidden] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(extensions.map((driver) => [driver.key, driver.hidden])),
  );
  const registered = [
    ...new Set([...(settings.registered_drivers ?? []), ...extensions.map((driver) => driver.key)]),
  ];
  const revisionValid = Number.isSafeInteger(settings.revision) && (settings.revision ?? -1) >= 0;
  const incompatible =
    settings.hidden_drivers.some((key) => !isBuiltinDriver(key)) ||
    (settings.revision !== undefined && !revisionValid);
  const dirty =
    [...hidden].sort().join(",") !== [...settings.hidden_drivers].sort().join(",") ||
    extensions.some((driver) => Boolean(extensionHidden[driver.key]) !== driver.hidden);
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSandboxDriverSettings({
        body: {
          hidden_drivers: hidden.filter(isBuiltinDriver),
          ...(settings.revision === undefined
            ? {}
            : {
                if_revision: settings.revision,
                extension_changes: Object.fromEntries(
                  extensions
                    .filter((driver) => Boolean(extensionHidden[driver.key]) !== driver.hidden)
                    .map((driver) => [driver.key, Boolean(extensionHidden[driver.key])]),
                ),
              }),
        },
      }),
    invalidate: [sandboxDriverSettingsKey(), tenantKeys.root],
    success: t("settings:saved"),
    toastError: false,
  });
  const conflict = isApiError(save.error) && save.error.status === 409;
  const driverLabel = (driver: string) => {
    const key = `machines:sandbox.drivers.${driver}`;
    return i18n.exists(key) ? t(key as never) : driver;
  };
  return (
    <SettingsCardForm
      canSave={dirty && !conflict && !incompatible}
      error={conflict ? undefined : save.error}
      saving={save.isPending}
      onSave={() => save.mutate()}
    >
      <FieldGroup>
        {conflict ? (
          <div role="alert">
            {t("machines:sandbox.stale")}{" "}
            <Button type="button" variant="outline" size="sm" onClick={onReload}>
              {t("machines:sandbox.reload")}
            </Button>
          </div>
        ) : null}
        {registered.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("platform:sandboxDrivers.empty")}</p>
        ) : null}
        {registered.map((driver) => {
          const id = "sandbox-driver-" + driver;
          const label = driverLabel(driver);
          const extension = extensions.find((item) => item.key === driver);
          const isHidden = extension ? Boolean(extensionHidden[driver]) : hidden.includes(driver);
          const unavailable =
            incompatible ||
            (!isBuiltinDriver(driver) && (!extension?.registered || !revisionValid));
          return (
            <Field key={driver} orientation="horizontal">
              <Switch
                id={id}
                checked={!isHidden}
                disabled={conflict || unavailable || save.isPending}
                onCheckedChange={(on) =>
                  extension
                    ? setExtensionHidden((prev) => ({ ...prev, [driver]: !on }))
                    : setHidden(on ? hidden.filter((d) => d !== driver) : [...hidden, driver])
                }
              />
              <div className="flex items-center gap-2">
                <FieldLabel htmlFor={id}>{label}</FieldLabel>
                {unavailable ? (
                  <span className="text-xs">
                    {t(
                      extension?.registered === false
                        ? "machines:sandbox.unregistered"
                        : "machines:sandbox.unsupported",
                    )}
                  </span>
                ) : null}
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
