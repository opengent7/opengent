import type { components } from "@opengent/sdk";
import { RefreshCwIcon, ShieldAlertIcon, TriangleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

const EGRESS_REASONS = ["tighten_timeout", "minimal_policy_failed"] as const;

type InstanceEgressWarningAlertProps = { instance: Instance };

export function InstanceEgressWarningAlert({ instance }: InstanceEgressWarningAlertProps) {
  const { t } = useTranslation("sandboxSwitches");
  const { formatDateTime } = useTimeZoneFormats();
  const w = instance.egress_warning;
  if (!w) return null;
  const reason = (EGRESS_REASONS as readonly string[]).includes(w.reason)
    ? t(`egressWarning.reasons.${w.reason as (typeof EGRESS_REASONS)[number]}`)
    : w.reason || "—";
  return (
    <Alert variant={w.code === "egress_policy_unenforced" ? "destructive" : "default"}>
      <ShieldAlertIcon />
      <AlertTitle>{t(`egressWarning.${w.code}.title`)}</AlertTitle>
      <AlertDescription>
        {t(`egressWarning.${w.code}.description`, { reason, when: formatDateTime(w.occurred_at) })}
      </AlertDescription>
    </Alert>
  );
}

type InstanceRebuildWarningAlertProps = {
  instance: Instance;
  onConfirmFallback?: (snapshotId?: string) => void;
};

export function InstanceRebuildWarningAlert({
  instance,
  onConfirmFallback,
}: InstanceRebuildWarningAlertProps) {
  const { t } = useTranslation("instances");
  const { formatDateTime } = useTimeZoneFormats();
  const w = instance.rebuild_warning;
  if (!w) return null;
  const when = formatDateTime(w.occurred_at);
  const message =
    w.reason === "confirmation_required"
      ? w.snapshot_completed_at
        ? t("rebuildWarning.confirmationRequired", {
            when,
            snapshot: w.snapshot_id ?? "—",
            completedAt: formatDateTime(w.snapshot_completed_at),
          })
        : t("rebuildWarning.confirmationRequiredNoTime", {
            when,
            snapshot: w.snapshot_id ?? "—",
          })
      : w.reason === "no_snapshot"
        ? t("rebuildWarning.noSnapshot", { when })
        : w.reason === "volumes_not_retained"
          ? t("rebuildWarning.volumesNotRetained", { when })
          : t("rebuildWarning.generic", { reason: w.reason || "—", when });

  return (
    <Alert variant={w.reason === "confirmation_required" ? "default" : "destructive"}>
      <TriangleAlertIcon />
      <AlertTitle>{t("rebuildWarning.title")}</AlertTitle>
      <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
        <span>{message}</span>
        {w.reason === "confirmation_required" && onConfirmFallback ? (
          <Button size="sm" variant="outline" onClick={() => onConfirmFallback(w.snapshot_id)}>
            {t("rebuildWarning.confirmFallback")}
          </Button>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}

type SandboxUpgradePendingAlertProps = {
  instance: Instance;
  runtimeVersion: (id: string) => string;
};

export function SandboxUpgradePendingAlert({
  instance,
  runtimeVersion,
}: SandboxUpgradePendingAlertProps) {
  const { t } = useTranslation("sandboxSwitches");
  const u = instance.sandbox?.upgrade_pending;
  if (!u) return null;
  const version = u.sandbox_runtime_version_id
    ? runtimeVersion(u.sandbox_runtime_version_id)
    : t("upgradePending.unknownVersion");
  return (
    <Alert>
      <RefreshCwIcon />
      <AlertTitle>{t("upgradePending.title")}</AlertTitle>
      <AlertDescription>
        {u.apply === "auto_rebuild"
          ? t("upgradePending.autoRebuild", { version })
          : t("upgradePending.onRebuild", { version })}
      </AlertDescription>
    </Alert>
  );
}
