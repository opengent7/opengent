import { InfoIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import type { PluginKey } from "~/features/model-gateway/api";
import { connectorCompat } from "~/features/model-gateway/connectorCompat";

type ConnectorCompatNoticeProps = { pluginKey: PluginKey };

/** 外部连接的兼容版本、已知情况（后端日志中的上游错误文本）与不支持的管理能力；自有内核不显示。 */
export function ConnectorCompatNotice({ pluginKey }: ConnectorCompatNoticeProps) {
  const { t } = useTranslation("modelGateway");
  if (pluginKey === "opengent") return null;
  const compat = connectorCompat(pluginKey);
  if (!compat) return null;
  return (
    <Alert data-testid="connector-compat">
      <InfoIcon aria-hidden />
      <AlertTitle>{t("compat.supportedTitle")}</AlertTitle>
      <AlertDescription>
        <p>{t("compat.version", { version: compat.version })}</p>
        <p>{t(`compat.known.${pluginKey}`)}</p>
        <p>{t("compat.unsupported")}</p>
      </AlertDescription>
    </Alert>
  );
}
