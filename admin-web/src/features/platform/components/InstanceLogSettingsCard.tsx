import type { components } from "@opengent/sdk";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { getSessionEpoch } from "~/features/auth/session";
import { platformKeys } from "~/features/platform/api";
import {
  secretEnvSettingsKey,
  secretEnvSettingsQuery,
} from "~/features/platform/components/SecretEnvSettingsCard";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["InstanceLogSettings"];
type SecretEnvSettings = components["schemas"]["SecretEnvSettings"];
type InstanceLogFormProps = { settings: Settings };

export const instanceLogSettingsKey = () => [...platformKeys.all, "instance-log-settings"] as const;

export const instanceLogSettingsQuery = () =>
  queryOptions({
    queryKey: instanceLogSettingsKey(),
    queryFn: ({ signal }) => api.platform.getInstanceLogSettings({ signal }),
  });

export function PlatformSecurityOptionsCard() {
  const { t } = useTranslation("platform");
  const logQuery = useQuery(instanceLogSettingsQuery());
  const secretQuery = useQuery(secretEnvSettingsQuery());

  return (
    <Card data-testid="platform-security-options-card">
      <CardHeader>
        <CardTitle>{t("securityOptions.title")}</CardTitle>
      </CardHeader>
      {logQuery.isPending || secretQuery.isPending ? (
        <CardContent>
          <Skeleton className="h-32" />
        </CardContent>
      ) : logQuery.isError ? (
        <CardContent>
          <ErrorAlert error={logQuery.error} onRetry={() => void logQuery.refetch()} />
        </CardContent>
      ) : secretQuery.isError ? (
        <CardContent>
          <ErrorAlert error={secretQuery.error} onRetry={() => void secretQuery.refetch()} />
        </CardContent>
      ) : (
        <PlatformSecurityOptionsForm
          logSettings={logQuery.data}
          secretEnvSettings={secretQuery.data}
        />
      )}
    </Card>
  );
}

function PlatformSecurityOptionsForm({
  logSettings,
  secretEnvSettings,
}: {
  logSettings: Settings;
  secretEnvSettings: SecretEnvSettings;
}) {
  const { t } = useTranslation(["visibilitySwitches", "platform", "settings"]);
  const queryClient = useQueryClient();
  const [redactDraft, setRedactDraft] = useState<boolean | null>(null);
  const [allowedDraft, setAllowedDraft] = useState<string[] | null>(null);

  const redact = redactDraft ?? logSettings.redact_secrets;
  const allowed = allowedDraft ?? secretEnvSettings.bindable_t3code_env_names;

  const logDirty = redact !== logSettings.redact_secrets;
  const secretDirty =
    [...allowed].sort().join(",") !==
    [...secretEnvSettings.bindable_t3code_env_names].sort().join(",");
  const dirty = logDirty || secretDirty;

  const save = useApiMutation({
    mutationFn: async () => {
      const epoch = getSessionEpoch();
      if (logDirty) {
        const updatedLog = await api.platform.updateInstanceLogSettings({
          body: { redact_secrets: redact },
        });
        if (getSessionEpoch() !== epoch) return;
        queryClient.setQueryData(instanceLogSettingsKey(), updatedLog);
        setRedactDraft(null);
      }
      if (secretDirty) {
        if (getSessionEpoch() !== epoch) return;
        const updatedSecret = await api.platform.updateSecretEnvSettings({
          body: { bindable_t3code_env_names: allowed },
        });
        if (getSessionEpoch() !== epoch) return;
        queryClient.setQueryData(secretEnvSettingsKey(), updatedSecret);
        setAllowedDraft(null);
      }
    },
    success: t("settings:saved"),
    toastError: false,
  });

  const handleReset = () => {
    setRedactDraft(null);
    setAllowedDraft(null);
    save.reset();
  };

  return (
    <SettingsCardForm
      canSave={dirty}
      canReset={dirty}
      saving={save.isPending}
      error={save.error}
      onSave={() => save.mutate()}
      onReset={handleReset}
    >
      <FieldGroup>
        <div className="flex flex-col gap-3">
          <div className="flex flex-col gap-0.5">
            <span className="text-xs font-medium text-foreground">
              {t("visibilitySwitches:instanceLogs.title")}
            </span>
            <p className="text-xs text-muted-foreground">
              {t("visibilitySwitches:instanceLogs.description")}
            </p>
          </div>
          <Field orientation="horizontal">
            <Switch
              id="instance-log-redact"
              checked={redact}
              disabled={save.isPending}
              onCheckedChange={setRedactDraft}
            />
            <FieldContent>
              <FieldLabel htmlFor="instance-log-redact">
                {t("visibilitySwitches:instanceLogs.redactSecrets")}
              </FieldLabel>
              <FieldDescription>
                {t("visibilitySwitches:instanceLogs.redactSecretsHelp")}
              </FieldDescription>
            </FieldContent>
          </Field>
        </div>

        <div className="flex flex-col gap-3 border-t pt-4">
          <div className="flex flex-col gap-0.5">
            <span className="text-xs font-medium text-foreground">
              {t("platform:secretEnv.title")}
            </span>
            <p className="text-xs text-muted-foreground">{t("platform:secretEnv.description")}</p>
          </div>
          {secretEnvSettings.candidates.length === 0 ? (
            <p className="text-xs text-muted-foreground">{t("platform:secretEnv.empty")}</p>
          ) : (
            secretEnvSettings.candidates.map((name) => {
              const id = `secret-env-${name}`;
              return (
                <Field key={name} orientation="horizontal">
                  <Switch
                    id={id}
                    checked={allowed.includes(name)}
                    disabled={save.isPending}
                    onCheckedChange={(c) =>
                      setAllowedDraft(c ? [...allowed, name] : allowed.filter((x) => x !== name))
                    }
                  />
                  <FieldContent>
                    <FieldLabel htmlFor={id} className="font-mono">
                      {name}
                    </FieldLabel>
                    <FieldDescription>
                      {name === "T3CODE_CODEX_LAUNCH_ARGS"
                        ? t("platform:secretEnv.codexLaunchArgsHelp")
                        : t("platform:secretEnv.genericHelp")}
                    </FieldDescription>
                  </FieldContent>
                </Field>
              );
            })
          )}
        </div>
      </FieldGroup>
    </SettingsCardForm>
  );
}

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
  const dirty = redact !== settings.redact_secrets;
  const save = useApiMutation({
    mutationFn: () => api.platform.updateInstanceLogSettings({ body: { redact_secrets: redact } }),
    invalidate: [instanceLogSettingsKey()],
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
        setRedact(settings.redact_secrets);
        save.reset();
      }}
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
