import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import { customImagesQuery } from "~/features/custom-images/api";
import { tenantQuery } from "~/features/tenants/api";
import { formatNumber } from "~/lib/format";

type ImageQuotaCardProps = { tenant: string };

/**
 * 自定义镜像的租户配额（plan-custom-images.md 第五节：镜像数、镜像存储、每月构建分钟，来自套餐与覆盖）。镜像数的用量取自
 * 镜像列表；镜像存储与本月构建分钟的当前用量接口未提供（用量计量只进入小时汇总，报表接口不含这两项），只显示上限。
 */
export function ImageQuotaCard({ tenant }: ImageQuotaCardProps) {
  const { t } = useTranslation(["customImages", "config"]);
  const tenantData = useQuery(tenantQuery(tenant));
  const images = useQuery(customImagesQuery(tenant));
  const quotas = tenantData.data?.quotas;
  const limit = (n: number | undefined) =>
    n === undefined ? t("config:quotas.unlimited") : formatNumber(n);
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("customImages:quota.title")}</CardTitle>
        <CardDescription>{t("customImages:quota.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        {tenantData.isPending ? (
          <Skeleton className="h-24" aria-busy="true" />
        ) : tenantData.isError ? (
          <ErrorAlert error={tenantData.error} />
        ) : (
          <dl className="grid grid-cols-[10rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
            <dt className="text-muted-foreground">{t("customImages:quota.customImages")}</dt>
            <dd>
              {images.data ? (
                <QuotaUsageCell usage={images.data.items.length} limit={quotas?.custom_images} />
              ) : images.isError ? (
                <span className="tabular-nums">{limit(quotas?.custom_images)}</span>
              ) : (
                <Skeleton className="h-4 w-16" />
              )}
            </dd>
            <dt className="text-muted-foreground">{t("customImages:quota.storage")}</dt>
            <dd className="tabular-nums">{limit(quotas?.image_storage_gib)}</dd>
            <dt className="text-muted-foreground">{t("customImages:quota.buildMinutes")}</dt>
            <dd className="tabular-nums">{limit(quotas?.image_build_minutes)}</dd>
          </dl>
        )}
        <p className="pt-3 text-xs text-muted-foreground">{t("customImages:quota.usageGap")}</p>
      </CardContent>
    </Card>
  );
}
