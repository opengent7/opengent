import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { platformKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxDriverSettings"];
type HiddenDriver = Settings["hidden_drivers"][number];

const KNOWN_DRIVERS = [
  "opensandbox",
  "e2b",
  "vercel",
  "daytona",
] as const satisfies readonly HiddenDriver[];

/** 只在替身上验证过、真实一致性测试待运行的驱动（第 119、126 项）。 */
const UNVERIFIED_DRIVERS: ReadonlySet<HiddenDriver> = new Set(["vercel", "daytona"]);

export const sandboxDriverSettingsKey = () =>
  [...platformKeys.all, "sandbox-driver-settings"] as const;

export const sandboxDriverSettingsQuery = () =>
  queryOptions({
    queryKey: sandboxDriverSettingsKey(),
    queryFn: () => api.platform.getSandboxDriverSettings(),
  });

function isKnown(d: string): d is HiddenDriver {
  return (KNOWN_DRIVERS as readonly string[]).includes(d);
}

/**
 * 平台提供的沙箱驱动（D-083；用户待确认第 119、126 项）：超级管理员关闭的驱动不能用于新的沙箱目标，已有目标照常工作。默认提供
 * 全部已注册的驱动。
 */
export function SandboxDriverSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(sandboxDriverSettingsQuery());
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("sandboxDrivers.title")}</CardTitle>
        <CardDescription>{t("sandboxDrivers.description")}</CardDescription>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-12" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} />
        </CardContent>
      ) : (
        <SandboxDriverSettingsForm key={JSON.stringify(query.data)} settings={query.data} />
      )}
    </Card>
  );
}

type SandboxDriverSettingsFormProps = { settings: Settings };

export function SandboxDriverSettingsForm({ settings }: SandboxDriverSettingsFormProps) {
  const { t } = useTranslation(["platform", "machines", "common", "settings"]);
  const [hidden, setHidden] = useState<HiddenDriver[]>(settings.hidden_drivers);
  const registered = (settings.registered_drivers ?? []).filter(isKnown);
  const dirty = [...hidden].sort().join(",") !== [...settings.hidden_drivers].sort().join(",");
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSandboxDriverSettings({ body: { hidden_drivers: hidden } }),
    invalidate: [sandboxDriverSettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <>
      <CardContent>
        <FieldGroup>
          {registered.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("platform:sandboxDrivers.empty")}</p>
          ) : null}
          {registered.map((driver) => {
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
          })}
          <p className="text-xs text-muted-foreground">{t("platform:sandboxDrivers.effect")}</p>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button disabled={!dirty || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
