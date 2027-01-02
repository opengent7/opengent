import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RotateCcwIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchInput } from "~/components/SearchInput";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import { availablePlansQuery, useChangeTenantPlan } from "~/features/settings/api";
import { formatNumber } from "~/lib/format";

type Plan = components["schemas"]["Plan"];
type SelfServicePlansCardProps = { tenant: components["schemas"]["Tenant"] };

const SELF_SERVICE_CAP = 24;

export function SelfServicePlansCard({ tenant }: SelfServicePlansCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const allowed = useCan("settings.view");
  const query = useQuery({ ...availablePlansQuery(tenant.id), enabled: allowed });
  const [selected, setSelected] = useState<Plan | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const [visibleLimit, setVisibleLimit] = useState(SELF_SERVICE_CAP);
  const change = useChangeTenantPlan(tenant, t("settings:selfService.changed"));
  if (!allowed) return null;
  if (query.isPending) return <Skeleton className="h-32" />;
  if (query.isError) return <ErrorAlert error={query.error} />;
  const items = query.data.items;
  if (items.length === 0) return null;

  const largeList = items.length > SELF_SERVICE_CAP;
  const needle = deferredSearch.trim().toLowerCase();
  const ordered =
    largeList && !needle
      ? [
          ...items.filter((p) => p.id === tenant.plan_id),
          ...items.filter((p) => p.id !== tenant.plan_id),
        ]
      : items;
  const filteredPlans = needle
    ? ordered.filter(
        (p) => p.name.toLowerCase().includes(needle) || p.key.toLowerCase().includes(needle),
      )
    : ordered;
  const visiblePlans = largeList ? filteredPlans.slice(0, visibleLimit) : filteredPlans;
  const hasMore = largeList && visiblePlans.length < filteredPlans.length;

  const formatQuotaValue = (value: number | undefined, suffix?: string) => {
    if (value === undefined || value <= 0) return t("settings:selfService.quotas.unlimited");
    return suffix ? `${formatNumber(value)} ${suffix}` : formatNumber(value);
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:selfService.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {largeList ? (
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              value={searchText}
              onChange={(next) => {
                setSearchText(next);
                setVisibleLimit(SELF_SERVICE_CAP);
              }}
              placeholder={t("common:search.placeholderGeneric")}
            />
            {searchText.trim() ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => {
                  setSearchText("");
                  setVisibleLimit(SELF_SERVICE_CAP);
                }}
              >
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        ) : null}
        {visiblePlans.length === 0 ? (
          <p className="py-4 text-center text-xs text-muted-foreground">
            {t("common:table.noMatch")}
          </p>
        ) : (
          visiblePlans.map((plan) => {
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
                    {isCurrent ? (
                      <Badge variant="secondary">{t("settings:selfService.current")}</Badge>
                    ) : null}
                    {plan.allow_saas_sandbox ? (
                      <Badge variant="outline">
                        {t("settings:selfService.features.saasSandbox")}
                      </Badge>
                    ) : null}
                    {plan.allow_relay ? (
                      <Badge variant="outline">{t("settings:selfService.features.relay")}</Badge>
                    ) : null}
                  </div>
                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground tabular-nums">
                    <span>
                      {t("settings:selfService.quotas.instances", {
                        value: formatQuotaValue(quotas.instances),
                      })}
                    </span>
                    <span>
                      {t("settings:selfService.quotas.cpu", {
                        value: formatQuotaValue(quotas.cpu_cores, "vCPU"),
                      })}
                    </span>
                    <span>
                      {t("settings:selfService.quotas.memory", {
                        value: formatQuotaValue(quotas.memory_gib, "GiB"),
                      })}
                    </span>
                    <span>
                      {t("settings:selfService.quotas.storage", {
                        value: formatQuotaValue(quotas.storage_gib, "GiB"),
                      })}
                    </span>
                    <span>
                      {t("settings:selfService.quotas.projects", {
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
                  {t(isCurrent ? "settings:selfService.current" : "settings:selfService.switch")}
                </Button>
              </div>
            );
          })
        )}
        {hasMore ? (
          <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("common:table.showingOf", {
                shown: visiblePlans.length,
                total: filteredPlans.length,
              })}
            </span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setVisibleLimit((cur) => cur + SELF_SERVICE_CAP)}
            >
              {t("common:actions.showMore")}
            </Button>
          </div>
        ) : null}
        {selected ? (
          <ConfirmDialog
            open
            onOpenChange={(open) => !open && setSelected(null)}
            title={t("settings:selfService.switch")}
            description={t("settings:selfService.confirm", { plan: selected.name })}
            confirmLabel={t("settings:selfService.switch")}
            onConfirm={() => change.mutateAsync(selected.id)}
          />
        ) : null}
      </CardContent>
    </Card>
  );
}
