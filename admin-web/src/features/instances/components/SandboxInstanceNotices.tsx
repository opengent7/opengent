import type { components } from "@opengent/sdk";
import { RefreshCwIcon, ShieldAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
