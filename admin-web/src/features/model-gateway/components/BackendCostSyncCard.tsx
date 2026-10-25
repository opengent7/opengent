import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RefreshCwIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { type GatewayProvider, providerCapabilitiesQuery } from "~/features/model-gateway/api";
import { tenantQuery } from "~/features/tenants/api";
import { llmUsageKeys } from "~/features/usage/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatNumber } from "~/lib/format";

type SyncResult = components["schemas"]["ModelGatewayBackendCostSync"];

/** 与服务端 domain.ReconcileDayRange 一致：最多 7 天，起始日期不早于今天之前 29 天（UTC）。 */
const MAX_DAYS = 7;
const RETENTION_DAYS = 30;
const DAY_MS = 86_400_000;
const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

function todayUTC(): string {
  return new Date().toISOString().slice(0, 10);
}

function addDays(date: string, days: number): string {
  return new Date(Date.parse(date) + days * DAY_MS).toISOString().slice(0, 10);
}

function rangeValid(from: string, to: string, today: string): boolean {
  return (
    DATE_RE.test(from) &&
    DATE_RE.test(to) &&
    to <= today &&
    from <= to &&
    from >= addDays(today, -(RETENTION_DAYS - 1)) &&
    Date.parse(to) - Date.parse(from) <= (MAX_DAYS - 1) * DAY_MS
  );
}

type BackendCostSyncCardProps = { tenant: string; provider: GatewayProvider };

/**
 * 同步外部后端上报的实际费用（第 202 项）：只在租户安全策略开启“记录后端实际费用”时可用，按后端请求 ID 把后端的逐条费用记成单独的口径
 * （“模型用量 → 后端实际费用”只对租户管理员显示），不改变账本与成员看到的数字。只在点击时读取后端（不轮询；周期同步由部署配置决定）。
 */
export function BackendCostSyncCard({ tenant, provider }: BackendCostSyncCardProps) {
  const { t, i18n } = useTranslation("modelGateway");
  const locale = i18n.language;
  const tenantView = useQuery(tenantQuery(tenant));
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const supported =
    caps.data?.items.find((c) => c.capability === "usage.reconcile")?.status === "supported";
  const recording = tenantView.data?.security_policy.record_backend_cost === true;
  const today = todayUTC();
  const [range, setRange] = useState({ from: today, to: today });
  const [result, setResult] = useState<SyncResult | null>(null);
  const valid = rangeValid(range.from, range.to, today);
  const sync = useApiMutation({
    mutationFn: () =>
      api.modelGateway.syncProviderBackendCosts({
        path: { provider: provider.id },
        body: { from: range.from, to: range.to },
      }),
    invalidate: tenantView.data ? [llmUsageKeys.all(tenantView.data.id)] : [],
    onSuccess: (res) => setResult(res),
  });

  return (
    <Card data-testid="backend-cost-sync-card">
      <CardHeader>
        <CardTitle>{t("backendCostSync.title")}</CardTitle>
        <CardDescription>{t("backendCostSync.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 text-sm">
        {tenantView.isPending || caps.isPending ? (
          <Skeleton className="h-9 w-96" aria-busy="true" />
        ) : !recording ? (
          <p className="text-muted-foreground" data-testid="backend-cost-sync-off">
            {t("backendCostSync.off")}
          </p>
        ) : !supported ? (
          <p className="text-muted-foreground" data-testid="backend-cost-sync-unavailable">
            {t("backendCostSync.unavailable")}
          </p>
        ) : (
          <>
            <form
              className="flex flex-wrap items-start gap-3"
              noValidate
              onSubmit={(e) => {
                e.preventDefault();
                if (valid) sync.mutate();
              }}
            >
              {(["from", "to"] as const).map((field) => (
                <Field key={field} className="w-44" data-invalid={!valid || undefined}>
                  <FieldLabel htmlFor={`backend-cost-${field}`}>
                    {t(`backendCostSync.${field}`)}
                  </FieldLabel>
                  <Input
                    id={`backend-cost-${field}`}
                    type="date"
                    value={range[field]}
                    aria-invalid={!valid || undefined}
                    onChange={(e) => setRange({ ...range, [field]: e.target.value })}
                  />
                </Field>
              ))}
              <Button type="submit" className="mt-6" disabled={!valid || sync.isPending}>
                {sync.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <RefreshCwIcon data-icon="inline-start" />
                )}
                {t("backendCostSync.sync")}
              </Button>
            </form>
            {!valid ? (
              <FieldError>
                {t("backendCostSync.invalidRange", { days: MAX_DAYS, retention: RETENTION_DAYS })}
              </FieldError>
            ) : null}
            {result ? (
              result.ok ? (
                <p role="status" data-testid="backend-cost-sync-result">
                  {t("backendCostSync.result", {
                    recorded: formatNumber(result.recorded, locale),
                    unmatched: formatNumber(result.unmatched, locale),
                    records: formatNumber(result.backend_records, locale),
                    unit: result.unit ? t(`external.units.${result.unit}`) : "",
                  })}
                  {result.backend_truncated ? ` ${t("backendCostSync.truncated")}` : ""}
                </p>
              ) : (
                <p className="text-destructive" role="status">
                  {t(`external.classes.${result.error_class ?? "internal"}`)}
                </p>
              )
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  );
}
