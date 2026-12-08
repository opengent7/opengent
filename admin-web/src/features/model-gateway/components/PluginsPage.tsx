import { useQuery } from "@tanstack/react-query";
import { ArrowRightIcon, BlocksIcon, CircleAlertIcon } from "lucide-react";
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
import {
  EXTERNAL_PLUGIN_KEYS,
  type ExternalPluginKey,
} from "~/features/model-gateway/components/ExternalConnectorEditor";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { PluginDetails, PluginKindBadge } from "~/features/model-gateway/components/PluginDetails";
import { useApiMutation } from "~/hooks/useApiMutation";

type PluginsPageProps = { tenant: string };

export function PluginsPage({ tenant }: PluginsPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.modelGatewayPlugins")} />
      <ModelGatewayGate>
        <GatewayDisabledNotice tenant={tenant} />
        <PluginList tenant={tenant} />
      </ModelGatewayGate>
    </div>
  );
}

export function PluginList({
  tenant,
  onAddConnector,
  compact = false,
}: PluginsPageProps & {
  onAddConnector?: (pluginKey: ExternalPluginKey) => void;
  compact?: boolean;
}) {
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
  const sorted = [...items].sort(
    (a, b) =>
      Number(a.manifest.plugin_kind !== "native") - Number(b.manifest.plugin_kind !== "native"),
  );
  return (
    <div className="flex flex-col gap-4">
      {sorted.map((p) => (
        <PluginCard
          key={p.id}
          tenant={tenant}
          plugin={p}
          onAddConnector={onAddConnector}
          compact={compact}
        />
      ))}
    </div>
  );
}

type PluginCardProps = {
  tenant: string;
  plugin: TenantPlugin;
  onAddConnector?: (pluginKey: ExternalPluginKey) => void;
  compact?: boolean;
};

function PluginCard({ tenant, plugin, onAddConnector, compact }: PluginCardProps) {
  const { t } = useTranslation("modelGateway");
  const canManage = useCan("model_gateway.manage");
  const [confirm, setConfirm] = useState<"enable" | "disable" | null>(null);
  const name = t(`plugins.${plugin.plugin_key}`);
  const toggle = useApiMutation({
    mutationFn: (action: "enable" | "disable") =>
      action === "enable"
        ? api.modelGatewayPlugins.enable({ path: { plugin: plugin.id } })
        : api.modelGatewayPlugins.disable({ path: { plugin: plugin.id } }),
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
            {t("pluginCatalog.connectionCount", { count: plugin.connection_count })}
          </CardDescription>
        </div>
        {canManage ? (
          <div className="flex flex-wrap items-center gap-2">
            {enabled &&
            onAddConnector &&
            (EXTERNAL_PLUGIN_KEYS as readonly string[]).includes(plugin.plugin_key) ? (
              <Button
                size="sm"
                variant="secondary"
                onClick={() => onAddConnector(plugin.plugin_key as ExternalPluginKey)}
              >
                {t("pluginCatalog.actions.addConnector")}
                <ArrowRightIcon data-icon="inline-end" />
              </Button>
            ) : null}
            {enabled ? (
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
            )}
          </div>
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
          compact={compact}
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
