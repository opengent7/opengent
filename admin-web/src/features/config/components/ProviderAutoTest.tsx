import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { api } from "~/api/client";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldContent, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { configKeys, providerSettingsQuery } from "~/features/config/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Provider = components["schemas"]["ModelProvider"];
type ErrorClass = NonNullable<
  components["schemas"]["ModelGatewayConnectionTestResult"]["error_class"]
>;

/** 保存的失败分类与连接测试相同；不认识的取 internal。 */
const ERROR_CLASSES: readonly string[] = [
  "auth",
  "rate_limited",
  "upstream_http",
  "upstream_unreachable",
  "timeout",
  "bad_request",
  "unsupported",
  "unhealthy",
  "disabled",
  "no_credential",
  "no_address",
  "plugin_unavailable",
  "internal",
] satisfies ErrorClass[];

function errorClass(raw: string | undefined): ErrorClass {
  return raw && ERROR_CLASSES.includes(raw) ? (raw as ErrorClass) : "internal";
}
type Settings = components["schemas"]["ModelProviderSettings"];
type ProviderAutoTestCardProps = { tenant: string };
type AutoTestFormProps = { tenant: string; settings: Settings };
type ProviderStatusProps = { provider: Provider };

/**
 * 模型供应商的连通性状态（第 233 项）：默认测试结果只在提示中显示；租户管理员开启后保存最近一次结果、在列表中显示，并定期
 * 经 Gateway 自动测试。
 */
export function ProviderAutoTestCard({ tenant }: ProviderAutoTestCardProps) {
  const { t } = useTranslation("visibilitySwitches");
  const query = useQuery(providerSettingsQuery(tenant));
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("providerTests.title")}</CardTitle>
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
        <AutoTestForm key={String(query.data.auto_test)} tenant={tenant} settings={query.data} />
      )}
    </Card>
  );
}

function AutoTestForm({ tenant, settings }: AutoTestFormProps) {
  const { t } = useTranslation(["visibilitySwitches", "common", "settings"]);
  const [on, setOn] = useState(settings.auto_test);
  const save = useApiMutation({
    mutationFn: () => api.modelProviders.updateSettings({ body: { auto_test: on } }),
    invalidate: [configKeys.providerSettings(tenant), configKeys.providers(tenant)],
    success: t("settings:saved"),
  });
  const minutes = settings.auto_test_interval_minutes;
  const interval =
    minutes % 60 === 0
      ? t("visibilitySwitches:providerTests.intervalHours", { count: minutes / 60 })
      : t("visibilitySwitches:providerTests.intervalMinutes", { count: minutes });
  return (
    <>
      <CardContent>
        <Field orientation="horizontal">
          <Switch id="provider-auto-test" checked={on} onCheckedChange={setOn} />
          <FieldContent>
            <FieldLabel htmlFor="provider-auto-test">
              {t("visibilitySwitches:providerTests.autoTest")}
            </FieldLabel>
            <FieldDescription>
              {t("visibilitySwitches:providerTests.autoTestHelp", { interval })}
            </FieldDescription>
          </FieldContent>
        </Field>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button
          disabled={on === settings.auto_test || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}

/** 列表中的状态：最近一次测试的结果、时间与耗时；失败时显示原因（分类文案与模型网关连接测试共用）。 */
export function ProviderStatus({ provider }: ProviderStatusProps) {
  const { t } = useTranslation(["visibilitySwitches", "modelGateway"]);
  const { formatDateTime } = useTimeZoneFormats();
  const last = provider.last_test;
  if (!last) {
    return (
      <span className="text-muted-foreground">{t("visibilitySwitches:providerTests.never")}</span>
    );
  }
  return (
    <div className="flex flex-col gap-0.5">
      <div className="flex items-center gap-1">
        <Badge variant={last.ok ? "secondary" : "destructive"}>
          {t(
            last.ok
              ? "visibilitySwitches:providerTests.ok"
              : "visibilitySwitches:providerTests.failed",
          )}
        </Badge>
        {last.ok ? null : (
          <span className="text-muted-foreground">
            {t(`modelGateway:connectionTest.classes.${errorClass(last.error_class)}`)}
          </span>
        )}
      </div>
      <span
        className="text-xs text-muted-foreground tabular-nums"
        title={t(
          last.automatic
            ? "visibilitySwitches:providerTests.automatic"
            : "visibilitySwitches:providerTests.manual",
        )}
      >
        {t("visibilitySwitches:providerTests.checked", {
          time: formatDateTime(last.checked_at),
          ms: last.latency_ms,
        })}
      </span>
    </div>
  );
}
