import { useQuery } from "@tanstack/react-query";
import { BlocksIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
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
import type { PlatformPlugin } from "~/features/model-gateway/api";
import {
  declaredCapabilities,
  PluginDetails,
  PluginKindBadge,
} from "~/features/model-gateway/components/PluginDetails";
import { platformGatewayPluginsQuery, platformKeys } from "~/features/platform/api";
import {
  PluginDedicatedManagementField,
  PluginIntegrityAlert,
  PluginTenantDefaultField,
} from "~/features/platform/components/PluginSwitches";
import { useApiMutation } from "~/hooks/useApiMutation";

/**
 * 平台区"模型网关插件"（超级管理员，plan-model-gateway-plugins.md §8）：插件目录、构建期摘要、锁定版本与已知情况，以及平台
 * 允许 / 禁止。禁止影响所有租户，要求输入插件标识确认（需求文档 §10.3）。
 */
export function ModelGatewayPluginsPage() {
  const { t } = useTranslation(["nav", "modelGateway"]);
  const query = useQuery(platformGatewayPluginsQuery());
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.platformModelGatewayPlugins")}
        description={t("modelGateway:pluginCatalog.platformDescription")}
      />
      {query.isPending ? (
        <div className="flex flex-col gap-4" aria-busy="true" data-testid="plugins-loading">
          {[0, 1].map((i) => (
            <Skeleton key={i} className="h-48" />
          ))}
        </div>
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : query.data.items.length === 0 ? (
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <BlocksIcon />
            </EmptyMedia>
            <EmptyTitle>{t("modelGateway:pluginCatalog.empty.title")}</EmptyTitle>
            <EmptyDescription>{t("modelGateway:pluginCatalog.empty.description")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <div className="flex flex-col gap-4">
          {[...query.data.items]
            .sort(
              (a, b) =>
                Number(a.manifest.plugin_kind !== "native") -
                Number(b.manifest.plugin_kind !== "native"),
            )
            .map((p) => (
              <PlatformPluginCard key={p.id} plugin={p} />
            ))}
        </div>
      )}
    </div>
  );
}

function PlatformPluginCard({ plugin }: { plugin: PlatformPlugin }) {
  const { t } = useTranslation("modelGateway");
  const [confirm, setConfirm] = useState<"allow" | "deny" | null>(null);
  const name = t(`plugins.${plugin.plugin_key}`);
  const denied = plugin.platform_status === "denied";
  const set = useApiMutation({
    mutationFn: (action: "allow" | "deny") =>
      action === "allow"
        ? api.modelGatewayPlugins.allow({ path: { plugin: plugin.id } })
        : api.modelGatewayPlugins.deny({ path: { plugin: plugin.id } }),
    invalidate: [platformKeys.modelGatewayPlugins()],
    success: (_, action) =>
      t(action === "allow" ? "pluginCatalog.toast.allowed" : "pluginCatalog.toast.denied", {
        name,
      }),
  });
  const tenants = t("pluginCatalog.tenantCount", { count: plugin.tenants_with_connections });
  return (
    <Card data-testid={`plugin-${plugin.plugin_key}`}>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1.5">
          <div className="flex flex-wrap items-center gap-2">
            <CardTitle className="text-base">{name}</CardTitle>
            <PluginKindBadge kind={plugin.manifest.plugin_kind} />
            <StatusBadge kind="gatewayPluginPlatform" status={plugin.platform_status} />
          </div>
          <CardDescription>
            {t(`pluginCatalog.kindHelp.${plugin.manifest.plugin_kind}`)}
            {t("listSeparator")}
            {tenants}
          </CardDescription>
        </div>
        {denied ? (
          <Button size="sm" onClick={() => setConfirm("allow")}>
            {t("pluginCatalog.actions.allow")}
          </Button>
        ) : (
          <Button variant="outline" size="sm" onClick={() => setConfirm("deny")}>
            {t("pluginCatalog.actions.deny")}
          </Button>
        )}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <PluginIntegrityAlert
          integrity={plugin.integrity}
          builtDigest={plugin.built_digest}
          name={name}
        />
        <PluginTenantDefaultField plugin={plugin} name={name} />
        <PluginDedicatedManagementField plugin={plugin} name={name} />
        <PluginDetails
          pluginKey={plugin.plugin_key}
          manifest={plugin.manifest}
          compatibility={plugin.compatibility}
          capabilities={declaredCapabilities(plugin.manifest, plugin.compatibility)}
        />
      </CardContent>
      <ConfirmDialog
        open={confirm !== null}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={t(
          confirm === "deny"
            ? "pluginCatalog.confirm.denyTitle"
            : "pluginCatalog.confirm.allowTitle",
          { name },
        )}
        description={
          confirm === "deny"
            ? t("pluginCatalog.confirm.denyDescription", { name, tenants })
            : t("pluginCatalog.confirm.allowDescription", { name })
        }
        confirmLabel={t(
          confirm === "deny" ? "pluginCatalog.actions.deny" : "pluginCatalog.actions.allow",
        )}
        destructive={confirm === "deny"}
        typeToConfirm={confirm === "deny" ? plugin.plugin_key : undefined}
        onConfirm={() => set.mutateAsync(confirm ?? "allow")}
      />
    </Card>
  );
}
