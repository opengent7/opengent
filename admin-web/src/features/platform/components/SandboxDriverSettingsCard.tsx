import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { HelpTip } from "~/components/HelpTip";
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

const KNOWN_DRIVERS = [
  "opensandbox",
  "e2b",
  "cubesandbox",
  "space",
  "vercel",
  "daytona",
] as const satisfies readonly HiddenDriver[];

const UNVERIFIED_DRIVERS: ReadonlySet<HiddenDriver> = new Set(["vercel", "daytona"]);

const sandboxDriverSettingsKey = () => [...platformKeys.all, "sandbox-driver-settings"] as const;

const sandboxDriverSettingsQuery = () =>
  queryOptions({
    queryKey: sandboxDriverSettingsKey(),
    queryFn: () => api.platform.getSandboxDriverSettings(),
  });

function isKnown(d: string): d is HiddenDriver {
  return (KNOWN_DRIVERS as readonly string[]).includes(d);
}

export function SandboxDriverSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(sandboxDriverSettingsQuery());
  return (
    <QuerySettingsCard
      title={t("sandboxDrivers.title")}
      description={t("sandboxDrivers.description")}
      query={query}
    >
      {(settings) => <SandboxDriverSettingsForm settings={settings} />}
    </QuerySettingsCard>
  );
}

type SandboxDriverSettingsFormProps = { settings: Settings };

export function SandboxDriverSettingsForm({ settings }: SandboxDriverSettingsFormProps) {
  const { t } = useTranslation(["platform", "machines", "settings"]);
  const serverHiddenKey = [...settings.hidden_drivers].sort().join(",");
  const [prevServerHiddenKey, setPrevServerHiddenKey] = useState(serverHiddenKey);
  const [hidden, setHidden] = useState<HiddenDriver[]>(settings.hidden_drivers);
  if (serverHiddenKey !== prevServerHiddenKey) {
    setPrevServerHiddenKey(serverHiddenKey);
    setHidden(settings.hidden_drivers);
  }
  const registered = (settings.registered_drivers ?? []).filter(isKnown);
  const verified = registered.filter((d) => !UNVERIFIED_DRIVERS.has(d));
  const experimental = registered.filter((d) => UNVERIFIED_DRIVERS.has(d));
  const anyExperimentalEnabled = experimental.some((d) => !settings.hidden_drivers.includes(d));
  const dirty = [...hidden].sort().join(",") !== [...settings.hidden_drivers].sort().join(",");
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSandboxDriverSettings({ body: { hidden_drivers: hidden } }),
    invalidate: [sandboxDriverSettingsKey(), tenantKeys.root],
    success: t("settings:saved"),
  });
  const renderDriver = (driver: HiddenDriver) => {
    const id = `sandbox-driver-${driver}`;
    return (
      <Field key={driver} orientation="horizontal">
        <Switch
          id={id}
          checked={!hidden.includes(driver)}
          onCheckedChange={(on) =>
            setHidden(on ? hidden.filter((d) => d !== driver) : [...hidden, driver])
          }
        />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor={id}>{t(`machines:sandbox.drivers.${driver}`)}</FieldLabel>
          <HelpTip
            content={
              UNVERIFIED_DRIVERS.has(driver)
                ? t("platform:sandboxDrivers.unverifiedHelp")
                : t("platform:sandboxDrivers.verifiedHelp")
            }
          />
        </div>
      </Field>
    );
  };
  return (
    <SettingsCardForm canSave={dirty} saving={save.isPending} onSave={() => save.mutate()}>
      <FieldGroup>
        {registered.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("platform:sandboxDrivers.empty")}</p>
        ) : null}
        {verified.map(renderDriver)}
        {experimental.length > 0 ? (
          <AdvancedSection
            title={t("platform:sandboxDrivers.experimentalTitle")}
            description={t("platform:sandboxDrivers.experimentalDescription")}
            defaultOpen={anyExperimentalEnabled}
            forceOpen={anyExperimentalEnabled}
            testId="experimental-sandbox-drivers"
          >
            <FieldGroup>{experimental.map(renderDriver)}</FieldGroup>
          </AdvancedSection>
        ) : null}
        <p className="text-xs text-muted-foreground">{t("platform:sandboxDrivers.effect")}</p>
      </FieldGroup>
    </SettingsCardForm>
  );
}
