import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import type { PluginKey } from "~/features/model-gateway/api";
import { connectorCompat } from "~/features/model-gateway/connectorCompat";

type ConnectorCompatNoticeProps = { pluginKey: PluginKey };

/** 外部连接的兼容版本、不支持的管理能力与 BLOCKED（未放行成员流量）提示；自有内核不显示。 */
export function ConnectorCompatNotice({ pluginKey }: ConnectorCompatNoticeProps) {
  const { t } = useTranslation("modelGateway");
  const compat = connectorCompat(pluginKey);
  if (!compat || pluginKey === "opengent") return null;
  return (
    <Alert data-testid="connector-compat">
      <TriangleAlertIcon aria-hidden />
      <AlertTitle>
        {compat.blocked ? t("compat.blockedTitle") : t("compat.supportedTitle")}
      </AlertTitle>
      <AlertDescription>
        <p>{t("compat.version", { version: compat.version })}</p>
        {compat.blocked ? <p>{t(`compat.reasons.${pluginKey}`)}</p> : null}
        <p>{t("compat.unsupported")}</p>
      </AlertDescription>
    </Alert>
  );
}
