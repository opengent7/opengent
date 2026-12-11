import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { tenantQuotaQuery } from "~/features/config/api";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import { formatBytes, formatDate } from "~/lib/format";

type ImageQuotaCardProps = { tenant: string };

const GiB = 1024 ** 3;

export function ImageQuotaCard({ tenant }: ImageQuotaCardProps) {
  const { t } = useTranslation(["customImages", "config"]);
  const query = useQuery(tenantQuotaQuery(tenant));
  const img = query.data?.images;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("customImages:quota.title")}</CardTitle>
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <Skeleton className="h-24" aria-busy="true" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : img ? (
          <>
            <dl className="grid grid-cols-[10rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
              <dt className="text-muted-foreground">{t("customImages:quota.customImages")}</dt>
              <dd>
                <QuotaUsageCell usage={img.custom_images} limit={img.custom_images_limit} />
              </dd>
              <dt className="text-muted-foreground">{t("customImages:quota.storage")}</dt>
              <dd className="flex flex-col gap-1">
                <QuotaUsageCell usage={img.storage_bytes / GiB} limit={img.storage_limit_gib} />
                <span className="text-muted-foreground tabular-nums">
                  {formatBytes(img.storage_bytes)}
                </span>
              </dd>
              <dt className="text-muted-foreground">{t("customImages:quota.buildMinutes")}</dt>
              <dd>
                <QuotaUsageCell usage={img.build_seconds / 60} limit={img.build_minutes_limit} />
              </dd>
            </dl>
            <p className="pt-3 text-xs text-muted-foreground">
              {t("customImages:quota.period", {
                date: formatDate(img.build_period_start, undefined, "UTC"),
              })}
            </p>
          </>
        ) : null}
      </CardContent>
    </Card>
  );
}
