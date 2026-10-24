import { useQuery } from "@tanstack/react-query";
import { InfoIcon, TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Skeleton } from "~/components/ui/skeleton";
import { gatewayPluginsQuery, type PluginKey } from "~/features/model-gateway/api";
import { connectorCompat } from "~/features/model-gateway/connectorCompat";
import { useKnownIssueText } from "~/features/model-gateway/knownIssues";

type ConnectorCompatNoticeProps = { tenant: string; pluginKey: PluginKey };

/**
 * 外部连接的兼容版本、已知情况与部署条件（插件目录的兼容性记录，租户插件视图 `GET /model-gateway/plugins`）和管理能力说明；
 * 自有内核不显示。目录读不到时只显示静态的锁定版本。
 */
export function ConnectorCompatNotice({ tenant, pluginKey }: ConnectorCompatNoticeProps) {
  const { t } = useTranslation("modelGateway");
  const external = pluginKey !== "opengent";
  const plugins = useQuery({ ...gatewayPluginsQuery(tenant), enabled: external });
  const issueText = useKnownIssueText(pluginKey);
  const compat = connectorCompat(pluginKey);
  if (!external || !compat) return null;
  const record = plugins.data?.items.find((p) => p.plugin_key === pluginKey)?.compatibility;
  const version = record?.locked_versions[0]?.version ?? compat.version;
  const issues = record?.known_issues ?? [];
  return (
    <Alert data-testid="connector-compat">
      <InfoIcon aria-hidden />
      <AlertTitle>{t("compat.supportedTitle")}</AlertTitle>
      <AlertDescription>
        <p>{t("compat.version", { version })}</p>
        {plugins.isPending ? (
          <Skeleton className="h-4 w-2/3" />
        ) : plugins.isError ? (
          <p>{t("compat.knownUnavailable")}</p>
        ) : issues.length > 0 ? (
          <>
            <p>{t("compat.knownTitle")}</p>
            <ul className="flex flex-col gap-1" data-testid="connector-known-issues">
              {issues.map((k) => (
                <li key={k.code} className="flex items-start gap-1.5" data-issue={k.code}>
                  <TriangleAlertIcon
                    className="mt-0.5 size-3.5 shrink-0 text-warning-foreground"
                    aria-hidden
                  />
                  <span>{issueText(k.code, k.summary)}</span>
                </li>
              ))}
            </ul>
          </>
        ) : null}
        <p>{t("compat.unsupported")}</p>
      </AlertDescription>
    </Alert>
  );
}
