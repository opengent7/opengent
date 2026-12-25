import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import { configKeys, projectQuotaQuery } from "~/features/config/api";
import { LimitsDialog } from "~/features/config/components/LimitsDialog";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import { PROJECT_QUOTA_KEYS, usageOf } from "~/features/config/quota";

type ProjectQuotaTabProps = {
  tenant: string;
  project: components["schemas"]["Project"];
};

export function ProjectQuotaTab({ tenant, project }: ProjectQuotaTabProps) {
  const { t } = useTranslation(["config", "common"]);
  const admin = useCan("config.view");
  const query = useQuery(projectQuotaQuery(tenant, project.id));
  const [editing, setEditing] = useState(false);
  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between gap-4">
        <CardTitle>{t("config:quotas.projectsTitle")}</CardTitle>
        {admin ? (
          <Button size="sm" variant="outline" onClick={() => setEditing(true)}>
            {t("common:actions.edit")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <Skeleton className="h-32" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : (
          <dl className="grid grid-cols-[8rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
            {PROJECT_QUOTA_KEYS.map((k) => (
              <div key={k} className="contents">
                <dt className="text-muted-foreground">{t(`config:quotas.keys.${k}`)}</dt>
                <dd>
                  <QuotaUsageCell
                    usage={usageOf(query.data.usage, k)}
                    limit={query.data.limits[k]}
                  />
                </dd>
              </div>
            ))}
          </dl>
        )}
      </CardContent>
      {editing && query.data ? (
        <LimitsDialog
          title={t("config:quotas.editProject", { name: project.name })}
          initial={query.data.limits}
          save={(v) =>
            api.quotas.setProject({
              headers: { "X-OpenGent-Tenant": tenant },
              path: { project: project.id },
              body: v,
            })
          }
          invalidate={configKeys.projectQuota(tenant, project.id)}
          onClose={() => setEditing(false)}
          keys={PROJECT_QUOTA_KEYS}
        />
      ) : null}
    </Card>
  );
}
