import { useTranslation } from "react-i18next";

import type { ScanPolicy } from "~/features/custom-images/api";

export function PolicySummary({ policy }: { policy: ScanPolicy }) {
  const { t } = useTranslation(["customImages", "status"]);
  return (
    <span>
      {policy.block_severity === "NONE"
        ? t("customImages:policy.thresholdNone")
        : t("customImages:policy.thresholdAt", {
            severity: t(`status:vulnSeverity.${policy.block_severity}`),
          })}
      {" · "}
      {policy.block_unfixed
        ? t("customImages:policy.unfixedBlocked")
        : t("customImages:policy.unfixedAllowed")}
      {" · "}
      {policy.allow_waiver
        ? t("customImages:policy.waiverAllowed")
        : t("customImages:policy.waiverForbidden")}
    </span>
  );
}
