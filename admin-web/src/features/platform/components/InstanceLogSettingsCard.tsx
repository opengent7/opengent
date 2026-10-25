import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { platformKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["InstanceLogSettings"];
type InstanceLogFormProps = { settings: Settings };

export const instanceLogSettingsKey = () => [...platformKeys.all, "instance-log-settings"] as const;

export const instanceLogSettingsQuery = () =>
  queryOptions({
    queryKey: instanceLogSettingsKey(),
    queryFn: () => api.platform.getInstanceLogSettings(),
  });

/** 实例日志（第 228 项）：超级管理员决定返回实例日志前是否替换格式已知的 Key 与令牌，默认不替换。 */
export function InstanceLogSettingsCard() {
  const { t } = useTranslation("visibilitySwitches");
  const query = useQuery(instanceLogSettingsQuery());
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("instanceLogs.title")}</CardTitle>
        <CardDescription>{t("instanceLogs.description")}</CardDescription>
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
        <InstanceLogForm key={String(query.data.redact_secrets)} settings={query.data} />
      )}
    </Card>
  );
}

function InstanceLogForm({ settings }: InstanceLogFormProps) {
  const { t } = useTranslation(["visibilitySwitches", "common", "settings"]);
  const [redact, setRedact] = useState(settings.redact_secrets);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateInstanceLogSettings({ body: { redact_secrets: redact } }),
    invalidate: [instanceLogSettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <>
      <CardContent>
        <FieldGroup>
          <Field orientation="horizontal">
            <Switch id="instance-log-redact" checked={redact} onCheckedChange={setRedact} />
            <FieldContent>
              <FieldLabel htmlFor="instance-log-redact">
                {t("visibilitySwitches:instanceLogs.redactSecrets")}
              </FieldLabel>
              <FieldDescription>
                {t("visibilitySwitches:instanceLogs.redactSecretsHelp")}
              </FieldDescription>
            </FieldContent>
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button
          disabled={redact === settings.redact_secrets || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
