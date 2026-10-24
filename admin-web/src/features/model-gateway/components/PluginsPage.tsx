import { useQuery } from "@tanstack/react-query";
import { BlocksIcon, CircleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import {
  gatewayPluginsQuery,
  modelGatewayKeys,
  type TenantPlugin,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { PluginDetails, PluginKindBadge } from "~/features/model-gateway/components/PluginDetails";
import { useApiMutation } from "~/hooks/useApiMutation";

type PluginsPageProps = { tenant: string };

/**
 * 模型网关插件（plan-model-gateway-plugins.md §8）：平台注册的插件目录、本租户的启用状态与有效能力。启用 / 停用需要二次确认；
 * 平台禁止的插件不能启用。真正的鉴权在后端（租户管理员）。
 */
export function PluginsPage({ tenant }: PluginsPageProps) {
  const { t } = useTranslation(["nav", "modelGateway"]);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.modelGatewayPlugins")}
        description={t("modelGateway:pluginCatalog.description")}
      />
      <ModelGatewayGate>
        <PluginList tenant={tenant} />
      </ModelGatewayGate>
    </div>
  );
}

function PluginList({ tenant }: PluginsPageProps) {
  const { t } = useTranslation("modelGateway");
  const query = useQuery(gatewayPluginsQuery(tenant));
  if (query.isPending) {
    return (
      <div className="flex flex-col gap-4" aria-busy="true" data-testid="plugins-loading">
        {[0, 1].map((i) => (
          <Skeleton key={i} className="h-48" />
        ))}
      </div>
    );
  }
  if (query.isError) return <ErrorAlert error={query.error} />;
  const items = query.data.items;
  if (items.length === 0) {
    return (
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <BlocksIcon />
          </EmptyMedia>
          <EmptyTitle>{t("pluginCatalog.empty.title")}</EmptyTitle>
          <EmptyDescription>{t("pluginCatalog.empty.description")}</EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  }
  // 一方内置在前，外部服务按插件标识排序（服务端已按 plugin_key 排序）。
  const sorted = [...items].sort(
    (a, b) =>
      Number(a.manifest.plugin_kind !== "native") - Number(b.manifest.plugin_kind !== "native"),
  );
  return (
    <div className="flex flex-col gap-4">
      {sorted.map((p) => (
        <PluginCard key={p.id} tenant={tenant} plugin={p} />
      ))}
    </div>
  );
}

type PluginCardProps = { tenant: string; plugin: TenantPlugin };

function PluginCard({ tenant, plugin }: PluginCardProps) {
  const { t } = useTranslation("modelGateway");
  const canManage = useCan("model_gateway.manage");
  const [confirm, setConfirm] = useState<"enable" | "disable" | null>(null);
  const name = t(`plugins.${plugin.plugin_key}`);
  const toggle = useApiMutation({
    mutationFn: (action: "enable" | "disable") =>
      action === "enable"
        ? api.modelGatewayPlugins.enable({ path: { plugin: plugin.id } })
        : api.modelGatewayPlugins.disable({ path: { plugin: plugin.id } }),
    // 连接列表的错误提示与路由组都依赖插件状态，一并失效。
    invalidate: [modelGatewayKeys.plugins(tenant), modelGatewayKeys.providers(tenant)],
    success: (_, action) =>
      t(action === "enable" ? "pluginCatalog.toast.enabled" : "pluginCatalog.toast.disabled", {
        name,
      }),
    error: (err) => gatewayErrorMessage(err, "pluginToggle"),
  });
  const denied = plugin.platform_status === "denied";
  const enabled = plugin.status === "enabled";
  return (
    <Card data-testid={`plugin-${plugin.plugin_key}`}>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1.5">
          <div className="flex flex-wrap items-center gap-2">
            <CardTitle className="text-base">{name}</CardTitle>
            <PluginKindBadge kind={plugin.manifest.plugin_kind} />
            <StatusBadge kind="gatewayPlugin" status={plugin.status} />
            {plugin.status_source === "default" ? (
              <span className="text-xs text-muted-foreground">
                {t("pluginCatalog.defaultStatus")}
              </span>
            ) : null}
            {denied ? <StatusBadge kind="gatewayPluginPlatform" status="denied" /> : null}
          </div>
          <CardDescription>
            {t(`pluginCatalog.kindHelp.${plugin.manifest.plugin_kind}`)}
            {t("listSeparator")}
            {t("pluginCatalog.connectionCount", { count: plugin.connection_count })}
          </CardDescription>
        </div>
        {canManage ? (
          enabled ? (
            <Button variant="outline" size="sm" onClick={() => setConfirm("disable")}>
              {t("pluginCatalog.actions.disable")}
            </Button>
          ) : (
            <Button
              size="sm"
              disabled={denied || plugin.unavailable_reason === "digest_mismatch"}
              onClick={() => setConfirm("enable")}
            >
              {t("pluginCatalog.actions.enable")}
            </Button>
          )
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {!plugin.available && plugin.unavailable_reason ? (
          <Alert
            variant={
              denied || plugin.unavailable_reason === "digest_mismatch" ? "destructive" : "default"
            }
          >
            <CircleAlertIcon />
            <AlertDescription>
              {t(`pluginCatalog.unavailable.${plugin.unavailable_reason}`)}
            </AlertDescription>
          </Alert>
        ) : null}
        <PluginDetails
          pluginKey={plugin.plugin_key}
          manifest={plugin.manifest}
          compatibility={plugin.compatibility}
          capabilities={plugin.capabilities}
        />
      </CardContent>
      <ConfirmDialog
        open={confirm !== null}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={t(
          confirm === "disable"
            ? "pluginCatalog.confirm.disableTitle"
            : "pluginCatalog.confirm.enableTitle",
          { name },
        )}
        description={
          confirm === "disable"
            ? t("pluginCatalog.confirm.disableDescription", {
                name,
                connections: t("pluginCatalog.connectionCount", { count: plugin.connection_count }),
              })
            : t("pluginCatalog.confirm.enableDescription", { name })
        }
        confirmLabel={t(
          confirm === "disable" ? "pluginCatalog.actions.disable" : "pluginCatalog.actions.enable",
        )}
        destructive={confirm === "disable"}
        onConfirm={() => toggle.mutateAsync(confirm ?? "enable")}
      />
    </Card>
  );
}
