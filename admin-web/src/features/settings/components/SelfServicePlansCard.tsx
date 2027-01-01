import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import { availablePlansQuery, useChangeTenantPlan } from "~/features/settings/api";
import { formatNumber } from "~/lib/format";

type Plan = components["schemas"]["Plan"];
type SelfServicePlansCardProps = { tenant: components["schemas"]["Tenant"] };

export function SelfServicePlansCard({ tenant }: SelfServicePlansCardProps) {
  const { t } = useTranslation("settings");
  const allowed = useCan("settings.view");
  const query = useQuery({ ...availablePlansQuery(tenant.id), enabled: allowed });
  const [selected, setSelected] = useState<Plan | null>(null);
  const change = useChangeTenantPlan(tenant, t("selfService.changed"));
  if (!allowed) return null;
  if (query.isPending) return <Skeleton className="h-32" />;
  if (query.isError) return <ErrorAlert error={query.error} />;
  if (query.data.items.length === 0) return null;

  const formatQuotaValue = (value: number | undefined, suffix?: string) => {
    if (value === undefined || value <= 0) return t("selfService.quotas.unlimited");
    return suffix ? `${formatNumber(value)} ${suffix}` : formatNumber(value);
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("selfService.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {query.data.items.map((plan) => {
          const isCurrent = plan.id === tenant.plan_id;
          const quotas = plan.default_quotas ?? {};
          return (
            <div
              key={plan.id}
              data-testid={`self-service-plan-${plan.id}`}
              className="flex flex-wrap items-start justify-between gap-3 rounded-lg bg-muted/30 p-3.5"
            >
              <div className="flex min-w-0 flex-1 flex-col gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium text-foreground">{plan.name}</span>
                  {isCurrent ? <Badge variant="secondary">{t("selfService.current")}</Badge> : null}
                  {plan.allow_saas_sandbox ? (
                    <Badge variant="outline">{t("selfService.features.saasSandbox")}</Badge>
                  ) : null}
                  {plan.allow_relay ? (
                    <Badge variant="outline">{t("selfService.features.relay")}</Badge>
                  ) : null}
                </div>
                <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground tabular-nums">
                  <span>
                    {t("selfService.quotas.instances", {
                      value: formatQuotaValue(quotas.instances),
                    })}
                  </span>
                  <span>
                    {t("selfService.quotas.cpu", {
                      value: formatQuotaValue(quotas.cpu_cores, "vCPU"),
                    })}
                  </span>
                  <span>
                    {t("selfService.quotas.memory", {
                      value: formatQuotaValue(quotas.memory_gib, "GiB"),
                    })}
                  </span>
                  <span>
                    {t("selfService.quotas.storage", {
                      value: formatQuotaValue(quotas.storage_gib, "GiB"),
                    })}
                  </span>
                  <span>
                    {t("selfService.quotas.projects", {
                      value: formatQuotaValue(plan.max_projects),
                    })}
                  </span>
                </div>
              </div>
              <Button
                variant="outline"
                size="sm"
                disabled={isCurrent || change.isPending}
                onClick={() => setSelected(plan)}
              >
                {t(isCurrent ? "selfService.current" : "selfService.switch")}
              </Button>
            </div>
          );
        })}
        {selected ? (
          <ConfirmDialog
            open
            onOpenChange={(open) => !open && setSelected(null)}
            title={t("selfService.switch")}
            description={t("selfService.confirm", { plan: selected.name })}
            confirmLabel={t("selfService.switch")}
            onConfirm={() => change.mutateAsync(selected.id)}
          />
        ) : null}
      </CardContent>
    </Card>
  );
}
