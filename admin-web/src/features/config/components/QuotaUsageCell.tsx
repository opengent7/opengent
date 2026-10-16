import { useTranslation } from "react-i18next";

import { ratio } from "~/features/config/quota";
import { formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type QuotaUsageCellProps = { usage: number; limit: number | undefined };

/** 用量 / 上限与进度条；超过 85% 用警告色，满额用错误色（颜色之外还有数值）。 */
export function QuotaUsageCell({ usage, limit }: QuotaUsageCellProps) {
  const { t } = useTranslation("config");
  const r = ratio(usage, limit);
  return (
    <div className="flex min-w-24 flex-col gap-1">
      <span className="tabular-nums">
        {formatNumber(Math.round(usage * 10) / 10)} /{" "}
        {limit === undefined ? t("quotas.unlimited") : formatNumber(limit)}
      </span>
      {r !== null ? (
        <div
          className="h-1 w-full overflow-hidden rounded-full bg-muted"
          role="progressbar"
          aria-valuenow={Math.round(r * 100)}
          aria-valuemin={0}
          aria-valuemax={100}
        >
          <div
            className={cn(
              "h-full rounded-full bg-primary",
              r >= 0.85 && "bg-warning",
              r >= 1 && "bg-error",
            )}
            style={{ width: `${Math.round(r * 100)}%` }}
          />
        </div>
      ) : null}
    </div>
  );
}
