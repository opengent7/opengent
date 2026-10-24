import type { components } from "@opengent/sdk";
import { RefreshCwIcon, ShieldAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

const EGRESS_REASONS = ["tighten_timeout", "minimal_policy_failed"] as const;

type InstanceEgressWarningAlertProps = { instance: Instance };

/**
 * 保存在实例上的出站策略警告（D-084，确认事项 117）：egress=platform 的沙箱目标上收紧后的策略没能下发（只放行平台地址），
 * 或连最小策略也没能下发（实例已停止）。策略重新下发成功后服务端清除，提示随之消失。
 */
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
  /** Runtime 版本 ID → 版本号；读不到时显示 ID。 */
  runtimeVersion: (id: string) => string;
};

/**
 * 沙箱目标上的升级待重建后生效（D-084，确认事项 145）：沙箱只在创建时确定镜像，:upgrade 换的版本或镜像在重建后才实际运行。
 * 租户策略为自动重建时说明下一次启动会自动重建。
 */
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
