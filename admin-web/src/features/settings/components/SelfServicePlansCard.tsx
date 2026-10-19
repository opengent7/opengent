import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import { availablePlansQuery, useChangeTenantPlan } from "~/features/settings/api";

type SelfServicePlansCardProps = { tenant: components["schemas"]["Tenant"] };

export function SelfServicePlansCard({ tenant }: SelfServicePlansCardProps) {
  const { t } = useTranslation("settings");
  const allowed = useCan("settings.view");
  const query = useQuery({ ...availablePlansQuery(tenant.id), enabled: allowed });
  const [selected, setSelected] = useState<components["schemas"]["Plan"] | null>(null);
  const change = useChangeTenantPlan(tenant, t("selfService.changed"));
  if (!allowed) return null;
  if (query.isPending) return <Skeleton className="h-32 max-w-2xl" />;
  if (query.isError) return <ErrorAlert error={query.error} />;
  if (query.data.items.length === 0) return null;
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("selfService.title")}</CardTitle>
        <CardDescription>{t("selfService.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {query.data.items.map((plan) => (
          <div key={plan.id} className="flex items-center justify-between gap-3">
            <span className="font-medium">{plan.name}</span>
            <Button
              variant="outline"
              disabled={plan.id === tenant.plan_id || change.isPending}
              onClick={() => setSelected(plan)}
            >
              {t(plan.id === tenant.plan_id ? "selfService.current" : "selfService.switch")}
            </Button>
          </div>
        ))}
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
