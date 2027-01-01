import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import { ratio } from "~/features/config/quota";
import { formatBytes, formatDate, formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type ImageQuotaUsage = NonNullable<components["schemas"]["TenantQuota"]["images"]>;

type ImageQuotaSectionProps = {
  images: ImageQuotaUsage;
};

const GiB = 1024 ** 3;

export function ImageQuotaSection({ images }: ImageQuotaSectionProps) {
  const { t } = useTranslation(["customImages", "config"]);
  const storageRatio = ratio(images.storage_bytes / GiB, images.storage_limit_gib);
  const storageLimitLabel =
    images.storage_limit_gib === undefined
      ? t("config:quotas.unlimited")
      : `${formatNumber(images.storage_limit_gib)} GiB`;

  return (
    <div className="flex flex-col gap-3 border-t pt-4" data-testid="tenant-image-quota-section">
      <span className="text-xs font-medium text-foreground">
        {t("customImages:quota.subsectionTitle")}
      </span>
      <dl className="grid grid-cols-[10rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
        <dt className="text-muted-foreground">{t("customImages:quota.customImages")}</dt>
        <dd>
          <QuotaUsageCell usage={images.custom_images} limit={images.custom_images_limit} />
        </dd>
        <dt className="text-muted-foreground">{t("customImages:quota.storage")}</dt>
        <dd>
          <div className="flex min-w-24 flex-col gap-1">
            <span className="tabular-nums">
              {formatBytes(images.storage_bytes)} / {storageLimitLabel}
            </span>
            {storageRatio !== null ? (
              <div
                className="h-1 w-full overflow-hidden rounded-full bg-muted"
                role="progressbar"
                aria-valuenow={Math.round(storageRatio * 100)}
                aria-valuemin={0}
                aria-valuemax={100}
              >
                <div
                  className={cn(
                    "h-full rounded-full bg-primary",
                    storageRatio >= 0.85 && "bg-warning",
                    storageRatio >= 1 && "bg-error",
                  )}
                  style={{ width: `${Math.round(storageRatio * 100)}%` }}
                />
              </div>
            ) : null}
          </div>
        </dd>
        <dt className="text-muted-foreground">{t("customImages:quota.buildMinutes")}</dt>
        <dd>
          <QuotaUsageCell usage={images.build_seconds / 60} limit={images.build_minutes_limit} />
        </dd>
      </dl>
      <p className="text-xs text-muted-foreground">
        {t("customImages:quota.period", {
          date: formatDate(images.build_period_start, undefined, "UTC"),
        })}
      </p>
    </div>
  );
}
