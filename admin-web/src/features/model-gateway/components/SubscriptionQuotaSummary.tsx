import { AlertTriangleIcon, InfinityIcon, SparklesIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import type { GatewayAccount, SubscriptionQuotaWindow } from "~/features/model-gateway/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { cn } from "~/lib/utils";

function barColor(percent: number): string {
  if (percent >= 95) return "bg-destructive";
  if (percent >= 75) return "bg-warning";
  return "bg-primary";
}

function formatWindowName(w: SubscriptionQuotaWindow): string {
  if (w.name === "premium_interactions") return "Premium";
  return w.name;
}

export function SubscriptionQuotaSummary({
  account,
  compact = false,
}: {
  account: GatewayAccount;
  compact?: boolean;
}) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const snap = account.quota_snapshot;
  const windows = snap?.windows ?? [];
  const plan = account.plan_type || snap?.plan_type || "";

  return (
    <div className={cn("flex flex-col gap-1.5", compact ? "text-[11px]" : "text-xs")}>
      <div className="flex flex-wrap items-center gap-1.5">
        {plan ? (
          <Badge variant="secondary" className="px-1.5 py-0 text-[10px] uppercase">
            {plan}
          </Badge>
        ) : null}
        {snap?.has_credits ? (
          <Badge variant="outline" className="gap-1 px-1.5 py-0 text-[10px]">
            <SparklesIcon className="size-2.5" />
            {t("accounts.quotaCredits")}
          </Badge>
        ) : null}
        {account.last_error_code ? (
          <Badge variant="destructive" className="gap-1 px-1.5 py-0 text-[10px]">
            <AlertTriangleIcon className="size-2.5" />
            {account.last_error_code === "UPSTREAM_ACCOUNT_REVOKED"
              ? t("accounts.revokedHint")
              : account.last_error_code}
          </Badge>
        ) : null}
      </div>

      {windows.length > 0 ? (
        <div className="flex flex-col gap-1.5">
          {windows.map((w) => {
            const pct = Math.max(0, Math.min(100, Math.round(w.used_percent)));
            return (
              <div key={w.name} className="flex flex-col gap-0.5">
                <div className="flex items-center justify-between gap-2 tabular-nums">
                  <span className="font-medium text-foreground">{formatWindowName(w)}</span>
                  {w.unlimited ? (
                    <span className="inline-flex items-center gap-1 text-muted-foreground">
                      <InfinityIcon className="size-3" />
                      {t("accounts.quotaUnlimited")}
                    </span>
                  ) : (
                    <span className="text-muted-foreground">
                      {t("accounts.quotaUsed", { percent: pct })}
                      {w.remaining !== undefined && w.entitlement !== undefined && w.entitlement > 0
                        ? ` (${w.remaining}/${w.entitlement})`
                        : ""}
                    </span>
                  )}
                </div>
                {!w.unlimited ? (
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                    <div
                      className={cn("h-full transition-all", barColor(pct))}
                      style={{ width: `${pct}%` }}
                    />
                  </div>
                ) : null}
                {w.resets_at && !compact ? (
                  <span className="text-[10px] text-muted-foreground tabular-nums">
                    {t("accounts.quotaResetAt", { time: formatDateTime(w.resets_at) })}
                  </span>
                ) : null}
              </div>
            );
          })}
        </div>
      ) : !account.last_error_code ? (
        <span className="text-muted-foreground">{t("accounts.quotaNoData")}</span>
      ) : null}

      {account.token_expires_at && !compact ? (
        <span className="text-[10px] text-muted-foreground tabular-nums">
          {t("accounts.tokenExpires", { time: formatDateTime(account.token_expires_at) })}
        </span>
      ) : null}
    </div>
  );
}
