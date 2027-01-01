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

type Settings = components["schemas"]["SecretEnvSettings"];
type SecretEnvFormProps = { settings: Settings };

export const secretEnvSettingsKey = () => [...platformKeys.all, "secret-env-settings"] as const;

export const secretEnvSettingsQuery = () =>
  queryOptions({
    queryKey: secretEnvSettingsKey(),
    queryFn: ({ signal }) => api.platform.getSecretEnvSettings({ signal }),
  });

export function SecretEnvSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(secretEnvSettingsQuery());
  return (
    <QuerySettingsCard title={t("secretEnv.title")} query={query}>
      {(settings) => (
        <SecretEnvForm key={settings.bindable_t3code_env_names.join(",")} settings={settings} />
      )}
    </QuerySettingsCard>
  );
}

function SecretEnvForm({ settings }: SecretEnvFormProps) {
  const { t } = useTranslation(["platform", "settings"]);
  const [allowed, setAllowed] = useState<string[]>(settings.bindable_t3code_env_names);
  const dirty =
    [...allowed].sort().join(",") !== [...settings.bindable_t3code_env_names].sort().join(",");
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSecretEnvSettings({ body: { bindable_t3code_env_names: allowed } }),
    invalidate: [secretEnvSettingsKey()],
    success: t("settings:saved"),
    toastError: false,
  });
  return (
    <SettingsCardForm
      canSave={dirty}
      canReset={dirty}
      saving={save.isPending}
      error={save.error}
      onSave={() => save.mutate()}
      onReset={() => {
        setAllowed(settings.bindable_t3code_env_names);
        save.reset();
      }}
    >
      <FieldGroup>
        <p className="text-xs text-muted-foreground">{t("platform:secretEnv.description")}</p>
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
    </SettingsCardForm>
  );
}
