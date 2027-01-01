import { useQuery } from "@tanstack/react-query";
import { BlocksIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export function PlatformModelGatewayPluginsSection() {
  const { t } = useTranslation("modelGateway");
  const query = useQuery(platformGatewayPluginsQuery());
  if (query.isPending) {
    return (
      <div className="flex flex-col gap-4" aria-busy="true" data-testid="plugins-loading">
        {[0, 1].map((i) => (
          <Skeleton key={i} className="h-48" />
        ))}
      </div>
    );
  }
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  if (query.data.items.length === 0) {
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
  return (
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
  );
}

function PlatformPluginCard({ plugin }: { plugin: PlatformPlugin }) {
  const { t } = useTranslation(["modelGateway", "gatewaySwitches"]);
  const [confirm, setConfirm] = useState<"allow" | "deny" | null>(null);
  const name = t(`modelGateway:plugins.${plugin.plugin_key}`);
  const denied = plugin.platform_status === "denied";
  const hasConnections = plugin.tenants_with_connections > 0;
  const set = useApiMutation({
    mutationFn: (action: "allow" | "deny") =>
      action === "allow"
        ? api.modelGatewayPlugins.allow({ path: { plugin: plugin.id } })
        : api.modelGatewayPlugins.deny({ path: { plugin: plugin.id } }),
    invalidate: [platformKeys.modelGatewayPlugins()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) => queryKey[2] === "model-gateway",
      },
    ],
    success: (_, action) =>
      t(
        action === "allow"
          ? "modelGateway:pluginCatalog.toast.allowed"
          : "modelGateway:pluginCatalog.toast.denied",
        { name },
      ),
    toastError: false,
  });
  const tenants = t("modelGateway:pluginCatalog.tenantCount", {
    count: plugin.tenants_with_connections,
  });
  return (
    <Card data-testid={`plugin-${plugin.plugin_key}`}>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2 text-sm">
          <span>{name}</span>
          <PluginKindBadge kind={plugin.manifest.plugin_kind} />
          <StatusBadge kind="gatewayPluginPlatform" status={plugin.platform_status} />
        </CardTitle>
        <CardDescription>{tenants}</CardDescription>
        <CardAction>
          {denied ? (
            <Button
              size="sm"
              onClick={() => {
                set.reset();
                setConfirm("allow");
              }}
            >
              {t("modelGateway:pluginCatalog.actions.allow")}
            </Button>
          ) : (
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                set.reset();
                setConfirm("deny");
              }}
            >
              {t("modelGateway:pluginCatalog.actions.deny")}
            </Button>
          )}
        </CardAction>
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
          compact
        />
      </CardContent>
      <ConfirmDialog
        open={confirm !== null}
        onOpenChange={(open) => {
          if (!open) {
            setConfirm(null);
            set.reset();
          }
        }}
        title={t(
          confirm === "deny"
            ? "modelGateway:pluginCatalog.confirm.denyTitle"
            : "modelGateway:pluginCatalog.confirm.allowTitle",
          { name },
        )}
        description={
          confirm === "deny"
            ? hasConnections
              ? t("modelGateway:pluginCatalog.confirm.denyDescription", { name, tenants })
              : t("gatewaySwitches:pluginDeny.descriptionNoConnections", { name })
            : t("modelGateway:pluginCatalog.confirm.allowDescription", { name })
        }
        error={set.error ? <ErrorAlert error={set.error} /> : null}
        confirmLabel={t(
          confirm === "deny"
            ? "modelGateway:pluginCatalog.actions.deny"
            : "modelGateway:pluginCatalog.actions.allow",
        )}
        destructive={confirm === "deny"}
        typeToConfirm={confirm === "deny" && hasConnections ? plugin.plugin_key : undefined}
        onConfirm={() => set.mutateAsync(confirm ?? "allow")}
      />
    </Card>
  );
}
