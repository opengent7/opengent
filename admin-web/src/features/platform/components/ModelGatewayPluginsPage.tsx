import { useQuery } from "@tanstack/react-query";
import { BlocksIcon, ChevronLeftIcon, ChevronRightIcon, RotateCcwIcon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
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

const PLUGIN_PAGINATION_THRESHOLD = 20;
const PLUGINS_PER_PAGE = 25;

const pluginHaystackCache = new WeakMap<PlatformPlugin, string>();

function getPluginBaseHaystack(plugin: PlatformPlugin): string {
  let hay = pluginHaystackCache.get(plugin);
  if (hay === undefined) {
    hay =
      `${plugin.plugin_key} ${plugin.manifest.plugin_kind} ${plugin.platform_status}`.toLowerCase();
    pluginHaystackCache.set(plugin, hay);
  }
  return hay;
}

export function PlatformModelGatewayPluginsSection() {
  const { t } = useTranslation(["modelGateway", "common"]);
  const query = useQuery(platformGatewayPluginsQuery());
  const searchInputRef = useRef<SearchInputHandle>(null);
  const [search, setSearch] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const [page, setPage] = useState(0);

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
          <EmptyTitle>{t("modelGateway:pluginCatalog.empty.title")}</EmptyTitle>
          <EmptyDescription>{t("modelGateway:pluginCatalog.empty.description")}</EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  }

  const sorted = [...query.data.items].sort(
    (a, b) =>
      Number(a.manifest.plugin_kind !== "native") - Number(b.manifest.plugin_kind !== "native"),
  );
  const paginate = sorted.length > PLUGIN_PAGINATION_THRESHOLD;
  const needle = (paginate ? (search ?? "") : "").trim().toLowerCase();
  const filtered = needle
    ? sorted.filter((p) => {
        if (getPluginBaseHaystack(p).includes(needle)) return true;
        return t(`modelGateway:plugins.${p.plugin_key}`).toLowerCase().includes(needle);
      })
    : sorted;

  const totalPages = Math.max(1, Math.ceil(filtered.length / PLUGINS_PER_PAGE));
  const safePage = paginate ? Math.min(page, totalPages - 1) : 0;
  const visible = paginate
    ? filtered.slice(safePage * PLUGINS_PER_PAGE, (safePage + 1) * PLUGINS_PER_PAGE)
    : filtered;

  const resetSearch = () => {
    searchInputRef.current?.clear();
    setSearch(undefined);
    setPage(0);
  };

  return (
    <div className="flex flex-col gap-4">
      {paginate ? (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <DebouncedSearchInput
              ref={searchInputRef}
              className="w-64"
              value={search}
              onCommit={(next) => {
                setSearch(next);
                setPage(0);
              }}
              onHasTextChange={setHasSearchText}
              placeholder={t("common:search.placeholderGeneric")}
              aria-label={t("common:search.placeholderGeneric")}
            />
            {hasSearchText || needle ? (
              <Button variant="ghost" size="sm" onClick={resetSearch}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("common:table.showingOf", { shown: visible.length, total: filtered.length })}
          </span>
        </div>
      ) : null}
      {visible.length === 0 ? (
        <div className="flex flex-col items-center gap-2 rounded-lg border py-8 text-center text-xs text-muted-foreground">
          <span>{t("common:table.noMatch")}</span>
          <Button variant="outline" size="sm" onClick={resetSearch}>
            {t("common:actions.resetFilters")}
          </Button>
        </div>
      ) : (
        visible.map((p) => <PlatformPluginCard key={p.id} plugin={p} />)
      )}
      {paginate && totalPages > 1 ? (
        <div className="flex items-center justify-end gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={safePage <= 0}
            onClick={() => setPage(Math.max(0, safePage - 1))}
          >
            <ChevronLeftIcon data-icon="inline-start" />
            {t("common:table.prev")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={safePage >= totalPages - 1}
            onClick={() => setPage(Math.min(totalPages - 1, safePage + 1))}
          >
            {t("common:table.next")}
            <ChevronRightIcon data-icon="inline-end" />
          </Button>
        </div>
      ) : null}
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
      {confirm ? (
        <ConfirmDialog
          open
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
          onConfirm={() => set.mutateAsync(confirm)}
        />
      ) : null}
    </Card>
  );
}
