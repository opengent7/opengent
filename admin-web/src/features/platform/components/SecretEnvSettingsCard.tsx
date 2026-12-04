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

type Settings = components["schemas"]["SecretEnvSettings"];
type SecretEnvFormProps = { settings: Settings };

/** 平台放行的 T3CODE_ 密钥变量名（不属于任何租户）。 */
export const secretEnvSettingsKey = () => [...platformKeys.all, "secret-env-settings"] as const;

export const secretEnvSettingsQuery = () =>
  queryOptions({
    queryKey: secretEnvSettingsKey(),
    queryFn: () => api.platform.getSecretEnvSettings(),
  });

/**
 * 密钥环境变量（待确认第 46 项）：超级管理员决定成员的 env 密钥能否使用某个 T3CODE_ 变量名。只能从服务端给出的候选列表中
 * 放行，默认都不放行。
 */
export function SecretEnvSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(secretEnvSettingsQuery());
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("secretEnv.title")}</CardTitle>
        <CardDescription>{t("secretEnv.description")}</CardDescription>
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
        <SecretEnvForm key={query.data.bindable_t3code_env_names.join(",")} settings={query.data} />
      )}
    </Card>
  );
}

function SecretEnvForm({ settings }: SecretEnvFormProps) {
  const { t } = useTranslation(["platform", "common", "settings"]);
  const [allowed, setAllowed] = useState<string[]>(settings.bindable_t3code_env_names);
  const dirty =
    [...allowed].sort().join(",") !== [...settings.bindable_t3code_env_names].sort().join(",");
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSecretEnvSettings({ body: { bindable_t3code_env_names: allowed } }),
    invalidate: [secretEnvSettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <>
      <CardContent>
        <FieldGroup>
          {settings.candidates.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("platform:secretEnv.empty")}</p>
          ) : null}
          {settings.candidates.map((name) => {
            const id = `secret-env-${name}`;
            return (
              <Field key={name} orientation="horizontal">
                <Switch
                  id={id}
                  checked={allowed.includes(name)}
                  onCheckedChange={(c) =>
                    setAllowed(c ? [...allowed, name] : allowed.filter((x) => x !== name))
                  }
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor={id} className="font-mono">
                    {name}
                  </FieldLabel>
                  <HelpTip
                    content={
                      name === "T3CODE_CODEX_LAUNCH_ARGS"
                        ? t("platform:secretEnv.codexLaunchArgsHelp")
                        : t("platform:secretEnv.genericHelp")
                    }
                  />
                </div>
              </Field>
            );
          })}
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
