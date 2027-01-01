import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { formatNumber } from "~/lib/format";

export type BackendCostSyncResult = components["schemas"]["ModelGatewayBackendCostSync"];

type BackendCostSyncStatusProps = {
  tenant: string;
  recording: boolean;
  recordingLoaded: boolean;
  error: unknown;
  result: BackendCostSyncResult | null;
};

export function BackendCostSyncStatus({
  tenant,
  recording,
  recordingLoaded,
  error,
  result,
}: BackendCostSyncStatusProps) {
  const { t, i18n } = useTranslation("modelGateway");
  const locale = i18n.language;

  return (
    <div className="flex flex-col gap-2">
      {recordingLoaded && !recording ? (
        <div
          data-testid="backend-cost-sync-off"
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-muted/30 px-3 py-2 text-xs text-muted-foreground"
        >
          <span>{t("backendCostSync.off")}</span>
          <GatewaySettingsButton
            tenant={tenant}
            focusSection="runtime"
            label={t("policyOffNotice.action")}
            variant="outline"
            size="sm"
          />
        </div>
      ) : null}
      {error ? <ErrorAlert error={error} /> : null}
      {result ? (
        result.ok ? (
          <p role="status" className="text-xs" data-testid="backend-cost-sync-result">
            {t("backendCostSync.result", {
              recorded: formatNumber(result.recorded, locale),
              unmatched: formatNumber(result.unmatched, locale),
              records: formatNumber(result.backend_records, locale),
              unit: result.unit ? t(`external.units.${result.unit}`) : "",
            })}
            {result.backend_truncated ? ` ${t("backendCostSync.truncated")}` : ""}
          </p>
        ) : (
          <p className="text-xs text-destructive" role="status">
            {t(`external.classes.${result.error_class ?? "internal"}`)}
          </p>
        )
      ) : null}
    </div>
  );
}
