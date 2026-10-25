import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["AgentPackageSettings"];
type SettingsBody = Pick<Settings, "cli_source" | "auto_fetch_on_publish">;
type AgentPackageSettingsFormProps = { settings: Settings };

export const agentPackageSettingsKey = () =>
  [...platformKeys.all, "agent-package-settings"] as const;

export const agentPackageSettingsQuery = () =>
  queryOptions({
    queryKey: agentPackageSettingsKey(),
    queryFn: () => api.platform.getAgentPackageSettings(),
  });

/**
 * Agent CLI 来源（需求文档 §9.7，plan-execution-runtime.md 6.1，待确认第 243、252 项）：image（默认）使用 Runtime 镜像预装的
 * CLI；package 在实例启动、唤醒、重启时挂载按版本解析出的制品，失败时退回镜像 CLI。部署没有对象存储时不能改为 package
 * （OBJECT_STORAGE_NOT_CONFIGURED），已经是 package 的设置标明不生效（effective=false，待确认第 276 项）。
 */
export function AgentPackageSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(agentPackageSettingsQuery());
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("agentPackages.title")}</CardTitle>
        <CardDescription>{t("agentPackages.description")}</CardDescription>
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
        <AgentPackageSettingsForm
          key={`${query.data.cli_source}-${query.data.auto_fetch_on_publish}`}
          settings={query.data}
        />
      )}
    </Card>
  );
}

export function AgentPackageSettingsForm({ settings }: AgentPackageSettingsFormProps) {
  const { t } = useTranslation(["platform", "common", "settings"]);
  const [form, setForm] = useState<SettingsBody>({
    cli_source: settings.cli_source,
    auto_fetch_on_publish: settings.auto_fetch_on_publish,
  });
  const dirty =
    form.cli_source !== settings.cli_source ||
    form.auto_fetch_on_publish !== settings.auto_fetch_on_publish;
  const save = useApiMutation({
    mutationFn: () => api.platform.updateAgentPackageSettings({ body: form }),
    invalidate: [agentPackageSettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <>
      <CardContent>
        {settings.effective === false ? (
          <Alert className="mb-4" data-testid="agent-packages-ineffective">
            <TriangleAlertIcon />
            <AlertTitle>{t("platform:agentPackages.ineffective.title")}</AlertTitle>
            <AlertDescription>
              {t(
                `platform:agentPackages.ineffective.${settings.ineffective_reason ?? "object_storage_not_configured"}`,
              )}
            </AlertDescription>
          </Alert>
        ) : null}
        <FieldGroup>
          <Field>
            <FieldLabel>{t("platform:agentPackages.cliSource")}</FieldLabel>
            <OptionSelect
              label={t("platform:agentPackages.cliSource")}
              className="w-72"
              value={form.cli_source}
              options={[
                { value: "image", label: t("platform:agentPackages.sources.image") },
                { value: "package", label: t("platform:agentPackages.sources.package") },
              ]}
              onChange={(v) =>
                setForm({ ...form, cli_source: v === "package" ? "package" : "image" })
              }
            />
            <FieldDescription>
              {t(`platform:agentPackages.sourceHelp.${form.cli_source}`)}
            </FieldDescription>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="agent-packages-auto-fetch"
              checked={form.auto_fetch_on_publish}
              onCheckedChange={(c) => setForm({ ...form, auto_fetch_on_publish: c })}
            />
            <FieldContent>
              <FieldLabel htmlFor="agent-packages-auto-fetch">
                {t("platform:agentPackages.autoFetch")}
              </FieldLabel>
              <FieldDescription>{t("platform:agentPackages.autoFetchHelp")}</FieldDescription>
            </FieldContent>
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button disabled={!dirty || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
