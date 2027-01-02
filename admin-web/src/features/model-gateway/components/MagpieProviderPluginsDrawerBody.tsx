import {
  type InvalidateQueryFilters,
  type QueryClient,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  BlocksIcon,
  CircleAlertIcon,
  DownloadIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  ShieldCheckIcon,
  ShieldOffIcon,
  StarIcon,
  Trash2Icon,
  XIcon,
} from "~/components/icons";
import { memo, type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { useCan } from "~/features/access/useCan";
import {
  catalogRouteFilters,
  type GatewayProvider,
  modelGatewayKeys,
  providerPluginCatalogQuery,
  providerPluginsQuery,
  type ProviderPlugin,
  type RouteGroup,
} from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { safeHttpsUrl } from "~/lib/safeUrl";

function pluginUninstallRouteFilters(
  client: QueryClient,
  tenant: string,
  pluginId: string,
): InvalidateQueryFilters[] {
  const matchedProviderIds = new Set<string>();
  let hasCompleteProviderList = false;

  const allProviders = client.getQueryData<readonly GatewayProvider[]>([
    ...modelGatewayKeys.providers(tenant),
    "all",
  ]);
  if (allProviders) {
    hasCompleteProviderList = true;
    for (const p of allProviders) {
      if (p.upstream_config?.plugin_id === pluginId) matchedProviderIds.add(p.id);
    }
  } else {
    const pageQueries = client.getQueriesData<{
      items?: readonly GatewayProvider[];
      next_page_token?: string;
    }>({ queryKey: [...modelGatewayKeys.providers(tenant), "page"] });
    for (const [key, data] of pageQueries) {
      if (!data?.items) continue;
      if (key[5] === "" && !data.next_page_token) hasCompleteProviderList = true;
      for (const p of data.items) {
        if (p.upstream_config?.plugin_id === pluginId) matchedProviderIds.add(p.id);
      }
    }
    const detailQueries = client.getQueriesData<GatewayProvider>({
      queryKey: [...modelGatewayKeys.all(tenant), "provider"],
    });
    for (const [key, data] of detailQueries) {
      if (key.length === 5 && data?.upstream_config?.plugin_id === pluginId) {
        matchedProviderIds.add(data.id);
      }
    }
  }

  if (hasCompleteProviderList && matchedProviderIds.size === 1) {
    const [singleProviderId] = matchedProviderIds;
    return catalogRouteFilters(client, tenant, singleProviderId!);
  }
  if (hasCompleteProviderList && matchedProviderIds.size === 0) {
    return catalogRouteFilters(client, tenant, "");
  }

  const affected = (id: string) => {
    if (!hasCompleteProviderList) return true;
    const group = client.getQueryData<RouteGroup>(modelGatewayKeys.routeGroup(tenant, id));
    return (
      !group ||
      group.managed_mode === "auto" ||
      group.members?.some((member) => matchedProviderIds.has(member.provider_id)) ||
      (group.content_routing?.decision_model?.provider_id
        ? matchedProviderIds.has(group.content_routing.decision_model.provider_id)
        : false)
    );
  };

  return [
    { queryKey: modelGatewayKeys.routeGroups(tenant) },
    { queryKey: modelGatewayKeys.globalHealth(tenant) },
    {
      queryKey: modelGatewayKeys.routeGroupDetails(tenant),
      predicate: ({ queryKey }) => affected(String(queryKey[4])),
    },
    {
      queryKey: modelGatewayKeys.allRevisions(tenant),
      predicate: ({ queryKey }) => queryKey[5] === "page" && affected(String(queryKey[4])),
    },
  ];
}

type ProviderPluginCatalogItem = Awaited<
  ReturnType<typeof api.modelGatewayPlugins.listModelGatewayProviderPluginCatalog>
>["items"][number];

const INSTALLED_PAGE_SIZE = 20;
const CATALOG_PAGE_SIZE = 20;

function pickLangValue(lang: string, fallback: string, map?: Record<string, string>): string {
  const base = lang.split("-")[0] ?? lang;
  return map?.[lang] ?? map?.[base] ?? fallback;
}

type InstalledPluginActions = {
  onToggleEnabled: (plugin: ProviderPlugin, checked: boolean) => void;
  onUpdateOption: (plugin: ProviderPlugin, optionKey: string, checked: boolean) => void;
  onRequestUninstall: (plugin: ProviderPlugin) => void;
  onRequestApproveEval: (plugin: ProviderPlugin) => void;
  onRequestRevokeEval: (plugin: ProviderPlugin) => void;
  onCreateProvider: (plugin: ProviderPlugin) => void;
  onOpenSignIn: (plugin: ProviderPlugin) => void;
  onSync: (plugin: ProviderPlugin) => void;
};

type InstalledPluginCardProps = {
  plugin: ProviderPlugin;
  canManage: boolean;
  d129Effective: boolean;
  updatePending: boolean;
  creatingThis: boolean;
  syncingThis: boolean;
  actionsRef: RefObject<InstalledPluginActions>;
};

const InstalledPluginCard = memo(function InstalledPluginCard({
  plugin,
  canManage,
  d129Effective,
  updatePending,
  creatingThis,
  syncingThis,
  actionsRef,
}: InstalledPluginCardProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const name = plugin.display_name || plugin.provider_id || plugin.spec;
  const disabled = plugin.status === "disabled";
  const safeWebsite = safeHttpsUrl(plugin.website);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2 text-sm">
          <span>{name}</span>
          <Badge
            variant={
              plugin.status === "ready"
                ? "secondary"
                : plugin.status === "error"
                  ? "destructive"
                  : "outline"
            }
          >
            {t(`modelGateway:magpiePlugins.installed.status.${plugin.status}`)}
          </Badge>
          {plugin.resolved_version ? (
            <Badge variant="outline" className="font-mono text-xs">
              v{plugin.resolved_version}
            </Badge>
          ) : null}
        </CardTitle>
        <CardDescription className="flex flex-wrap items-center gap-2 font-mono text-xs">
          <span>{plugin.spec}</span>
          {plugin.package_digest ? (
            <span title={plugin.package_digest}>{plugin.package_digest.slice(0, 19)}…</span>
          ) : null}
          {safeWebsite ? (
            <a
              href={safeWebsite}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={t("modelGateway:magpiePlugins.websiteLink", { name })}
              title={safeWebsite}
              className="inline-flex items-center gap-0.5 text-primary hover:underline"
            >
              <ExternalLinkIcon className="size-3" aria-hidden="true" />
            </a>
          ) : null}
        </CardDescription>
        {canManage ? (
          <CardAction className="flex items-center gap-2">
            <Switch
              aria-label={name}
              checked={!disabled}
              disabled={updatePending || (!d129Effective && disabled)}
              onCheckedChange={(checked) => actionsRef.current.onToggleEnabled(plugin, checked)}
            />
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              data-focus-return={`${plugin.id}:uninstall`}
              aria-label={t("modelGateway:magpiePlugins.installed.uninstall")}
              onClick={() => actionsRef.current.onRequestUninstall(plugin)}
            >
              <Trash2Icon className="size-4 text-destructive" />
            </Button>
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {plugin.last_error ? (
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertDescription className="font-mono text-xs">{plugin.last_error}</AlertDescription>
          </Alert>
        ) : null}

        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          <Badge variant="outline">
            {t("modelGateway:magpiePlugins.installed.modelsCount", {
              count: plugin.discovered_models.length,
            })}
          </Badge>
          {plugin.default_npm ? (
            <Badge variant="outline" className="font-mono">
              {plugin.default_npm}
            </Badge>
          ) : null}
          {plugin.auth_methods.map((m) => (
            <Badge key={`${m.type}:${m.label}`} variant="secondary">
              {m.type.toUpperCase()}: {pickLangValue(i18n.language, m.label, m.labels)}
            </Badge>
          ))}
        </div>

        {plugin.plugin_options_schema.length > 0 ? (
          <div className="flex flex-col gap-2 rounded-md bg-muted/30 p-3">
            <span className="text-xs font-medium text-muted-foreground">
              {t("modelGateway:magpiePlugins.installed.optionsHeading")}
            </span>
            {plugin.plugin_options_schema.map((opt) => {
              const currentVal = plugin.plugin_options[opt.key] ?? opt.default ?? false;
              return (
                <div key={opt.key} className="flex items-start justify-between gap-3 text-sm">
                  <div className="flex flex-col">
                    <div className="flex items-center gap-1.5">
                      <span className="font-medium">
                        {pickLangValue(i18n.language, opt.label, opt.labels)}
                      </span>
                      {opt.filters_models ? (
                        <Badge variant="outline" className="h-4 px-1 text-xs">
                          {t("modelGateway:magpiePlugins.installed.filtersModels")}
                        </Badge>
                      ) : null}
                    </div>
                    {opt.description ? (
                      <span className="text-xs text-muted-foreground">
                        {pickLangValue(i18n.language, opt.description, opt.descriptions)}
                      </span>
                    ) : null}
                  </div>
                  <Switch
                    checked={currentVal}
                    disabled={!canManage || updatePending || disabled}
                    onCheckedChange={(checked) =>
                      actionsRef.current.onUpdateOption(plugin, opt.key, checked)
                    }
                  />
                </div>
              );
            })}
          </div>
        ) : null}

        {plugin.active_eval_approval ? (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2 text-xs">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <Badge variant="secondary">
                <ShieldCheckIcon data-icon="inline-start" />
                {t("modelGateway:magpiePlugins.evalApproval.approvedBadge")}
              </Badge>
              <span className="truncate font-mono">{plugin.active_eval_approval.id}</span>
              <CopyButton
                value={plugin.active_eval_approval.id}
                label={plugin.active_eval_approval.id}
              />
            </div>
            {canManage ? (
              <Button
                type="button"
                size="xs"
                variant="outline"
                data-focus-return={`${plugin.id}:revoke`}
                onClick={() => actionsRef.current.onRequestRevokeEval(plugin)}
              >
                <ShieldOffIcon data-icon="inline-start" />
                {t("modelGateway:magpiePlugins.evalApproval.revoke")}
              </Button>
            ) : null}
          </div>
        ) : null}

        {canManage ? (
          <div className="flex flex-wrap items-center gap-2 pt-1">
            <Button
              type="button"
              size="sm"
              disabled={!d129Effective || disabled || creatingThis}
              onClick={() => actionsRef.current.onCreateProvider(plugin)}
            >
              {creatingThis ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <PlusIcon data-icon="inline-start" />
              )}
              {t("modelGateway:magpiePlugins.installed.createProvider")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="secondary"
              disabled={!d129Effective || disabled}
              onClick={() => actionsRef.current.onOpenSignIn(plugin)}
            >
              <KeyRoundIcon data-icon="inline-start" />
              {t("modelGateway:magpiePlugins.installed.signIn")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={!d129Effective || disabled || syncingThis}
              onClick={() => actionsRef.current.onSync(plugin)}
            >
              {syncingThis ? <Spinner /> : <RefreshCwIcon data-icon="inline-start" />}
              {t("modelGateway:magpiePlugins.installed.sync")}
            </Button>
            {!plugin.active_eval_approval ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                data-focus-return={`${plugin.id}:approve`}
                disabled={!d129Effective || disabled || !plugin.package_digest}
                onClick={() => actionsRef.current.onRequestApproveEval(plugin)}
              >
                <ShieldCheckIcon data-icon="inline-start" />
                {t("modelGateway:magpiePlugins.evalApproval.approve")}
              </Button>
            ) : null}
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
});

const CustomPluginInstallBox = memo(function CustomPluginInstallBox({
  d129Effective,
  installing,
  onInstall,
}: {
  d129Effective: boolean;
  installing: boolean;
  onInstall: (spec: string, onInstalled: () => void) => void;
}) {
  const { t } = useTranslation(["modelGateway"]);
  const [customSpec, setCustomSpec] = useState("");
  return (
    <div className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3.5">
      <div className="flex gap-2">
        <Input
          placeholder={t("modelGateway:magpiePlugins.install.placeholder")}
          value={customSpec}
          disabled={!d129Effective || installing}
          onChange={(e) => setCustomSpec(e.target.value)}
        />
        <Button
          type="button"
          disabled={!d129Effective || !customSpec.trim() || installing}
          onClick={() => onInstall(customSpec, () => setCustomSpec(""))}
        >
          {installing ? (
            <>
              <Spinner />
              {t("modelGateway:magpiePlugins.install.installing")}
            </>
          ) : (
            <>
              <DownloadIcon data-icon="inline-start" />
              {t("modelGateway:magpiePlugins.install.action")}
            </>
          )}
        </Button>
      </div>
      <p className="text-xs text-muted-foreground">
        {t("modelGateway:magpiePlugins.install.hint")}
      </p>
    </div>
  );
});

const CatalogSearchBox = memo(function CatalogSearchBox({
  onDebouncedChange,
}: {
  onDebouncedChange: (value: string) => void;
}) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [search, setSearch] = useState("");
  const debounced = useDebouncedValue(search.trim());

  useEffect(() => {
    onDebouncedChange(debounced);
  }, [debounced, onDebouncedChange]);

  return (
    <InputGroup>
      <InputGroupInput
        placeholder={t("modelGateway:magpiePlugins.catalog.searchPlaceholder")}
        value={search}
        onChange={(e) => setSearch(e.target.value)}
      />
      <InputGroupAddon>
        <SearchIcon />
      </InputGroupAddon>
      {search ? (
        <InputGroupAddon align="inline-end">
          <InputGroupButton aria-label={t("common:actions.clear")} onClick={() => setSearch("")}>
            <XIcon />
          </InputGroupButton>
        </InputGroupAddon>
      ) : null}
    </InputGroup>
  );
});

const CatalogPluginCard = memo(function CatalogPluginCard({
  item,
  canManage,
  d129Effective,
  installing,
  onInstallSpec,
}: {
  item: ProviderPluginCatalogItem;
  canManage: boolean;
  d129Effective: boolean;
  installing: boolean;
  onInstallSpec: (spec: string) => void;
}) {
  const { t } = useTranslation(["modelGateway"]);
  const safeWebsite = safeHttpsUrl(item.website);
  return (
    <Card>
      <CardContent className="flex items-start justify-between gap-3 py-3.5">
        <div className="flex min-w-0 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium">{item.name}</span>
            {item.provider_id ? (
              <Badge variant="outline" className="font-mono text-xs">
                {item.provider_id}
              </Badge>
            ) : null}
            {item.stars ? (
              <span className="inline-flex items-center gap-0.5 text-xs text-muted-foreground">
                <StarIcon className="size-3" />
                {item.stars}
              </span>
            ) : null}
            {!item.installed && !item.allowed ? (
              <Badge variant="outline" className="text-xs text-muted-foreground">
                {t("modelGateway:magpiePlugins.catalog.notAllowed")}
              </Badge>
            ) : null}
            {safeWebsite ? (
              <a
                href={safeWebsite}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={t("modelGateway:magpiePlugins.websiteLink", {
                  name: item.name,
                })}
                className="inline-flex items-center gap-0.5 text-xs text-primary hover:underline"
              >
                {t("modelGateway:magpiePlugins.catalog.website")}
                <ExternalLinkIcon className="size-3" aria-hidden="true" />
              </a>
            ) : null}
          </div>
          <span className="truncate font-mono text-xs text-muted-foreground">{item.spec}</span>
          {item.description ? (
            <p className="text-xs text-muted-foreground">{item.description}</p>
          ) : null}
        </div>
        {item.installed ? (
          <Badge variant="secondary">{t("modelGateway:magpiePlugins.catalog.installed")}</Badge>
        ) : canManage ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={!d129Effective || !item.allowed || installing}
            title={
              !item.allowed ? t("modelGateway:magpiePlugins.catalog.notAllowedHint") : undefined
            }
            onClick={() => onInstallSpec(item.spec)}
          >
            <DownloadIcon data-icon="inline-start" />
            {t("modelGateway:magpiePlugins.install.action")}
          </Button>
        ) : null}
      </CardContent>
    </Card>
  );
});

const CatalogTabSection = memo(function CatalogTabSection({
  tenant,
  active,
  canManage,
  d129Effective,
  installing,
  onInstallCustom,
  onInstallCatalogItem,
}: {
  tenant: string;
  active: boolean;
  canManage: boolean;
  d129Effective: boolean;
  installing: boolean;
  onInstallCustom: (spec: string, onInstalled: () => void) => void;
  onInstallCatalogItem: (spec: string) => void;
}) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [debouncedSearch, setDebouncedSearch] = useState("");
  const [visibleLimit, setVisibleLimit] = useState(CATALOG_PAGE_SIZE);
  const [prevSearch, setPrevSearch] = useState(debouncedSearch);
  if (debouncedSearch !== prevSearch) {
    setPrevSearch(debouncedSearch);
    setVisibleLimit(CATALOG_PAGE_SIZE);
  }

  const catalogQuery = useQuery({
    ...providerPluginCatalogQuery(tenant, debouncedSearch),
    enabled: active,
  });

  const catalogItems = catalogQuery.data?.items ?? [];
  const visibleCatalogItems =
    catalogItems.length > visibleLimit ? catalogItems.slice(0, visibleLimit) : catalogItems;

  return (
    <>
      {canManage ? (
        <CustomPluginInstallBox
          d129Effective={d129Effective}
          installing={installing}
          onInstall={onInstallCustom}
        />
      ) : null}

      <CatalogSearchBox onDebouncedChange={setDebouncedSearch} />

      {catalogQuery.isPending ? (
        <div className="flex flex-col gap-2">
          <Skeleton className="h-20" />
          <Skeleton className="h-20" />
        </div>
      ) : catalogQuery.isError ? (
        <ErrorAlert error={catalogQuery.error} onRetry={() => void catalogQuery.refetch()} />
      ) : (
        <div className="flex flex-col gap-2.5">
          {!catalogQuery.data.remote_loaded ? (
            <p className="text-xs text-muted-foreground">
              {t("modelGateway:magpiePlugins.catalog.offlineNotice")}
            </p>
          ) : null}
          {catalogItems.length === 0 ? (
            <p className="py-6 text-center text-sm text-muted-foreground">
              {t("modelGateway:magpiePlugins.catalog.empty")}
            </p>
          ) : (
            <>
              {visibleCatalogItems.map((item) => (
                <CatalogPluginCard
                  key={item.spec}
                  item={item}
                  canManage={canManage}
                  d129Effective={d129Effective}
                  installing={installing}
                  onInstallSpec={onInstallCatalogItem}
                />
              ))}
              {catalogItems.length > visibleCatalogItems.length ? (
                <div
                  data-testid="magpie-catalog-more"
                  className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
                >
                  <span className="tabular-nums">
                    {t("common:table.showingOf", {
                      shown: visibleCatalogItems.length,
                      total: catalogItems.length,
                    })}
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setVisibleLimit((n) => n + CATALOG_PAGE_SIZE)}
                  >
                    {t("common:actions.showMore")}
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </div>
      )}
    </>
  );
});

export type MagpieProviderPluginsPanelProps = {
  tenant: string;
  subViewCloseRef: RefObject<(() => "handled" | "busy" | "none") | null>;
  onOpenSignIn: (plugin: ProviderPlugin) => void;
  onOpenSettings?: () => void;
};

export function MagpieProviderPluginsPanel({
  tenant,
  subViewCloseRef,
  onOpenSignIn,
  onOpenSettings,
}: MagpieProviderPluginsPanelProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const canManage = useCan("model_gateway.manage");
  const [tab, setTab] = useState<"installed" | "catalog">("installed");
  const [installedLimit, setInstalledLimit] = useState(INSTALLED_PAGE_SIZE);
  const [uninstalling, setUninstalling] = useState<ProviderPlugin | null>(null);
  const [approvingEval, setApprovingEval] = useState<ProviderPlugin | null>(null);
  const [evalTosAck, setEvalTosAck] = useState(false);
  const [revokingEval, setRevokingEval] = useState<ProviderPlugin | null>(null);
  const [revokeReason, setRevokeReason] = useState("");
  const panelRef = useRef<HTMLDivElement>(null);
  const pendingFocusKeyRef = useRef<string | null>(null);
  const shouldRestoreFocusRef = useRef(false);

  const installedQuery = useQuery(providerPluginsQuery(tenant));

  const d129Platform = installedQuery.data?.d129_platform_enabled ?? false;
  const d129Tenant = installedQuery.data?.d129_tenant_enabled ?? false;
  const d129Effective = installedQuery.data?.d129_effective ?? false;

  const installMutation = useApiMutation({
    mutationFn: (spec: string) =>
      api.modelGatewayPlugins.installModelGatewayProviderPlugin({
        headers: { "X-OpenGent-Tenant": tenant },
        body: { spec: spec.trim() },
      }),
    invalidate: [
      modelGatewayKeys.providerPlugins(tenant),
      modelGatewayKeys.providerPluginCatalogAll(tenant),
    ],
    success: (p) =>
      t("modelGateway:magpiePlugins.install.success", {
        name: p.display_name || p.provider_id || p.spec,
      }),
    onSuccess: () => {
      setTab("installed");
    },
  });

  const syncMutation = useApiMutation({
    mutationFn: (plugin: ProviderPlugin) =>
      api.modelGatewayPlugins.syncModelGatewayProviderPlugin({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
      }),
    invalidate: [modelGatewayKeys.providerPlugins(tenant)],
    success: (p) =>
      t("modelGateway:magpiePlugins.installed.synced", {
        name: p.display_name || p.provider_id || p.spec,
      }),
  });

  const updateMutation = useApiMutation({
    mutationFn: ({
      plugin,
      enabled,
      pluginOptions,
    }: {
      plugin: ProviderPlugin;
      enabled?: boolean;
      pluginOptions?: Record<string, boolean>;
    }) =>
      api.modelGatewayPlugins.updateModelGatewayProviderPlugin({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
        body: {
          ...(enabled !== undefined ? { enabled } : {}),
          ...(pluginOptions !== undefined ? { plugin_options: pluginOptions } : {}),
        },
      }),
    invalidate: [modelGatewayKeys.providerPlugins(tenant)],
    success: (p) =>
      t("modelGateway:magpiePlugins.installed.updated", {
        name: p.display_name || p.provider_id || p.spec,
      }),
  });

  const createProviderMutation = useApiMutation({
    mutationFn: (plugin: ProviderPlugin) =>
      api.modelGatewayPlugins.createProviderFromMagpiePlugin({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
        body: {},
      }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    invalidateFilters: (_plugin, created) => catalogRouteFilters(queryClient, tenant, created.id),
    success: (p) =>
      t("modelGateway:magpiePlugins.installed.providerCreated", {
        name: p.name,
      }),
  });

  const uninstallMutation = useApiMutation({
    mutationFn: (plugin: ProviderPlugin) =>
      api.modelGatewayPlugins.deleteModelGatewayProviderPlugin({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
      }),
    toastError: false,
    invalidate: [
      modelGatewayKeys.providerPlugins(tenant),
      modelGatewayKeys.providerPluginCatalogAll(tenant),
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.policies(tenant),
    ],
    invalidateFilters: (plugin) => pluginUninstallRouteFilters(queryClient, tenant, plugin.id),
    success: (_, plugin) =>
      t("modelGateway:magpiePlugins.installed.uninstalled", {
        name: plugin.display_name || plugin.provider_id || plugin.spec,
      }),
    onSuccess: () => {
      setUninstalling(null);
      uninstallMutation.reset();
    },
  });

  const approveEvalMutation = useApiMutation({
    mutationFn: (plugin: ProviderPlugin) =>
      api.modelGatewayPlugins.approveModelGatewayProviderPluginEval({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
        body: { tos_ack: true },
      }),
    invalidate: [modelGatewayKeys.providerPlugins(tenant)],
    success: (appr) => t("modelGateway:magpiePlugins.evalApproval.approvedToast", { id: appr.id }),
    onSuccess: () => {
      setApprovingEval(null);
      setEvalTosAck(false);
    },
    toastError: false,
  });

  const revokeEvalMutation = useApiMutation({
    mutationFn: ({ plugin, reason }: { plugin: ProviderPlugin; reason: string }) =>
      api.modelGatewayPlugins.revokeModelGatewayProviderPluginEval({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
        body: reason.trim() ? { reason: reason.trim() } : {},
      }),
    invalidate: [modelGatewayKeys.providerPlugins(tenant)],
    success: (res) =>
      t("modelGateway:magpiePlugins.evalApproval.revokedToast", {
        approvals: res.revoked_approvals,
        trials: res.blocked_trials,
      }),
    onSuccess: () => {
      setRevokingEval(null);
      setRevokeReason("");
    },
    toastError: false,
  });

  const captureFocusKey = (pluginId: string, action: "uninstall" | "approve" | "revoke") => {
    pendingFocusKeyRef.current = `${pluginId}:${action}`;
    shouldRestoreFocusRef.current = false;
  };
  const scheduleRestoreFocus = () => {
    shouldRestoreFocusRef.current = true;
  };
  const cancelApproveEval = () => {
    approveEvalMutation.reset();
    setApprovingEval(null);
    setEvalTosAck(false);
    scheduleRestoreFocus();
  };
  const cancelRevokeEval = () => {
    revokeEvalMutation.reset();
    setRevokingEval(null);
    setRevokeReason("");
    scheduleRestoreFocus();
  };
  const cancelUninstall = () => {
    uninstallMutation.reset();
    setUninstalling(null);
    scheduleRestoreFocus();
  };

  const installedActionsRef = useRef<InstalledPluginActions>({
    onToggleEnabled: () => undefined,
    onUpdateOption: () => undefined,
    onRequestUninstall: () => undefined,
    onRequestApproveEval: () => undefined,
    onRequestRevokeEval: () => undefined,
    onCreateProvider: () => undefined,
    onOpenSignIn: () => undefined,
    onSync: () => undefined,
  });

  useLayoutEffect(() => {
    installedActionsRef.current = {
      onToggleEnabled: (plugin, checked) => updateMutation.mutate({ plugin, enabled: checked }),
      onUpdateOption: (plugin, optionKey, checked) =>
        updateMutation.mutate({
          plugin,
          pluginOptions: {
            ...plugin.plugin_options,
            [optionKey]: checked,
          },
        }),
      onRequestUninstall: (plugin) => {
        captureFocusKey(plugin.id, "uninstall");
        uninstallMutation.reset();
        setUninstalling(plugin);
      },
      onRequestApproveEval: (plugin) => {
        captureFocusKey(plugin.id, "approve");
        approveEvalMutation.reset();
        setEvalTosAck(false);
        setApprovingEval(plugin);
      },
      onRequestRevokeEval: (plugin) => {
        captureFocusKey(plugin.id, "revoke");
        revokeEvalMutation.reset();
        setRevokeReason("");
        setRevokingEval(plugin);
      },
      onCreateProvider: (plugin) => createProviderMutation.mutate(plugin),
      onOpenSignIn,
      onSync: (plugin) => syncMutation.mutate(plugin),
    };
  });

  useEffect(() => {
    if (approvingEval || revokingEval || uninstalling) return;
    if (!shouldRestoreFocusRef.current || !pendingFocusKeyRef.current) return;
    const key = pendingFocusKeyRef.current;
    shouldRestoreFocusRef.current = false;
    pendingFocusKeyRef.current = null;
    const target = panelRef.current?.querySelector<HTMLButtonElement>(
      `[data-focus-return="${key}"]`,
    );
    target?.focus();
  }, [approvingEval, revokingEval, uninstalling]);

  useEffect(() => {
    subViewCloseRef.current = () => {
      if (approvingEval) {
        if (approveEvalMutation.isPending) return "busy";
        cancelApproveEval();
        return "handled";
      }
      if (revokingEval) {
        if (revokeEvalMutation.isPending) return "busy";
        cancelRevokeEval();
        return "handled";
      }
      if (uninstalling) {
        if (uninstallMutation.isPending) return "busy";
        cancelUninstall();
        return "handled";
      }
      return "none";
    };
    return () => {
      subViewCloseRef.current = null;
    };
  });

  if (installedQuery.isPending) {
    return (
      <div className="flex flex-col gap-3">
        <Skeleton className="h-12" />
        <Skeleton className="h-36" />
      </div>
    );
  }
  if (installedQuery.isError)
    return (
      <ErrorAlert error={installedQuery.error} onRetry={() => void installedQuery.refetch()} />
    );

  const installedItems = installedQuery.data.items;
  const visibleInstalledItems =
    installedItems.length > installedLimit
      ? installedItems.slice(0, installedLimit)
      : installedItems;

  const handleInstallCustom = (spec: string, onInstalled: () => void) => {
    installMutation.mutate(spec, { onSuccess: onInstalled });
  };

  const handleInstallCatalogItem = (spec: string) => {
    installMutation.mutate(spec);
  };

  if (approvingEval) {
    return (
      <div
        role="region"
        aria-labelledby="magpie-approve-eval-title"
        aria-describedby="magpie-approve-eval-desc"
        className="flex flex-col gap-4"
      >
        <div className="flex flex-col gap-1">
          <h3 id="magpie-approve-eval-title" className="text-sm font-medium text-foreground">
            {t("modelGateway:magpiePlugins.evalApproval.approveTitle", {
              name: approvingEval.display_name || approvingEval.provider_id || approvingEval.spec,
            })}
          </h3>
          <p id="magpie-approve-eval-desc" className="text-xs text-muted-foreground">
            {t("modelGateway:magpiePlugins.evalApproval.approveDescription")}
          </p>
        </div>
        {approveEvalMutation.error ? <ErrorAlert error={approveEvalMutation.error} /> : null}
        <div className="rounded-md bg-muted/40 p-3 font-mono text-xs">
          <div className="truncate">{approvingEval.spec}</div>
          {approvingEval.resolved_version ? (
            <div className="text-muted-foreground">v{approvingEval.resolved_version}</div>
          ) : null}
          <div className="truncate text-muted-foreground">{approvingEval.package_digest}</div>
        </div>
        <Field orientation="horizontal">
          <Checkbox
            id="magpie-eval-tos-ack"
            checked={evalTosAck}
            onCheckedChange={(checked) => setEvalTosAck(Boolean(checked))}
          />
          <FieldLabel htmlFor="magpie-eval-tos-ack" className="text-xs font-normal">
            {t("modelGateway:magpiePlugins.evalApproval.tosAck")}
          </FieldLabel>
        </Field>
        <div className="flex items-center justify-end gap-2">
          <Button
            type="button"
            variant="outline"
            autoFocus
            disabled={approveEvalMutation.isPending}
            onClick={cancelApproveEval}
          >
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            disabled={!evalTosAck || approveEvalMutation.isPending}
            onClick={() => approveEvalMutation.mutate(approvingEval)}
          >
            {approveEvalMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("modelGateway:magpiePlugins.evalApproval.approveConfirm")}
          </Button>
        </div>
      </div>
    );
  }

  if (revokingEval) {
    return (
      <div
        role="region"
        aria-labelledby="magpie-revoke-eval-title"
        aria-describedby="magpie-revoke-eval-desc"
        className="flex flex-col gap-4"
      >
        <div className="flex flex-col gap-1">
          <h3 id="magpie-revoke-eval-title" className="text-sm font-medium text-foreground">
            {t("modelGateway:magpiePlugins.evalApproval.revokeTitle", {
              name: revokingEval.display_name || revokingEval.provider_id || revokingEval.spec,
            })}
          </h3>
          <p id="magpie-revoke-eval-desc" className="text-xs text-muted-foreground">
            {t("modelGateway:magpiePlugins.evalApproval.revokeDescription")}
          </p>
        </div>
        {revokeEvalMutation.error ? <ErrorAlert error={revokeEvalMutation.error} /> : null}
        <Field>
          <FieldLabel htmlFor="magpie-eval-revoke-reason">
            {t("modelGateway:magpiePlugins.evalApproval.revokeReason")}
          </FieldLabel>
          <Input
            id="magpie-eval-revoke-reason"
            value={revokeReason}
            maxLength={256}
            placeholder={t("modelGateway:magpiePlugins.evalApproval.revokeReasonPlaceholder")}
            onChange={(e) => setRevokeReason(e.target.value)}
          />
        </Field>
        <div className="flex items-center justify-end gap-2">
          <Button
            type="button"
            variant="outline"
            autoFocus
            disabled={revokeEvalMutation.isPending}
            onClick={cancelRevokeEval}
          >
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            variant="destructive"
            disabled={revokeEvalMutation.isPending}
            onClick={() =>
              revokeEvalMutation.mutate({ plugin: revokingEval, reason: revokeReason })
            }
          >
            {revokeEvalMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("modelGateway:magpiePlugins.evalApproval.revokeConfirm")}
          </Button>
        </div>
      </div>
    );
  }

  if (uninstalling) {
    return (
      <div
        role="region"
        aria-labelledby="magpie-uninstall-title"
        aria-describedby="magpie-uninstall-desc"
        className="flex flex-col gap-4"
      >
        <div className="flex flex-col gap-1">
          <h3 id="magpie-uninstall-title" className="text-sm font-medium text-foreground">
            {t("modelGateway:magpiePlugins.installed.uninstallTitle", {
              name: uninstalling.display_name || uninstalling.provider_id || uninstalling.spec,
            })}
          </h3>
          <p id="magpie-uninstall-desc" className="text-xs text-muted-foreground">
            {t("modelGateway:magpiePlugins.installed.uninstallDescription")}
          </p>
        </div>
        {uninstallMutation.error ? <ErrorAlert error={uninstallMutation.error} /> : null}
        <div className="flex items-center justify-end gap-2">
          <Button
            type="button"
            variant="outline"
            autoFocus
            disabled={uninstallMutation.isPending}
            onClick={cancelUninstall}
          >
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            variant="destructive"
            disabled={uninstallMutation.isPending}
            onClick={() => uninstallMutation.mutate(uninstalling)}
          >
            {uninstallMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("modelGateway:magpiePlugins.installed.uninstall")}
          </Button>
        </div>
      </div>
    );
  }

  return (
    <div ref={panelRef} className="flex flex-col gap-4">
      {!d129Effective ? (
        <Alert>
          <CircleAlertIcon />
          <AlertDescription className="flex flex-col gap-2">
            <span>
              {!d129Platform
                ? t("modelGateway:magpiePlugins.gate.platformOff")
                : t("modelGateway:magpiePlugins.gate.tenantOff")}
            </span>
            {d129Platform && !d129Tenant && onOpenSettings ? (
              <div>
                <Button type="button" size="sm" variant="outline" onClick={onOpenSettings}>
                  {t("modelGateway:magpiePlugins.gate.openSettings")}
                </Button>
              </div>
            ) : null}
          </AlertDescription>
        </Alert>
      ) : null}

      <Tabs value={tab} onValueChange={(v) => setTab(v === "catalog" ? "catalog" : "installed")}>
        <TabsList variant="line">
          <TabsTrigger value="installed">
            {t("modelGateway:magpiePlugins.tabs.installed", { count: installedItems.length })}
          </TabsTrigger>
          <TabsTrigger value="catalog">{t("modelGateway:magpiePlugins.tabs.catalog")}</TabsTrigger>
        </TabsList>

        <TabsContent value="installed" className="flex flex-col gap-4 pt-4">
          {installedItems.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <BlocksIcon />
                </EmptyMedia>
                <EmptyTitle>{t("modelGateway:magpiePlugins.installed.emptyTitle")}</EmptyTitle>
                <EmptyDescription>
                  {t("modelGateway:magpiePlugins.installed.emptyDescription")}
                </EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : (
            <>
              {visibleInstalledItems.map((plugin) => (
                <InstalledPluginCard
                  key={plugin.id}
                  plugin={plugin}
                  canManage={canManage}
                  d129Effective={d129Effective}
                  updatePending={updateMutation.isPending}
                  creatingThis={
                    createProviderMutation.isPending &&
                    createProviderMutation.variables?.id === plugin.id
                  }
                  syncingThis={syncMutation.isPending && syncMutation.variables?.id === plugin.id}
                  actionsRef={installedActionsRef}
                />
              ))}
              {installedItems.length > visibleInstalledItems.length ? (
                <div
                  data-testid="magpie-installed-more"
                  className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
                >
                  <span className="tabular-nums">
                    {t("common:table.showingOf", {
                      shown: visibleInstalledItems.length,
                      total: installedItems.length,
                    })}
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setInstalledLimit((n) => n + INSTALLED_PAGE_SIZE)}
                  >
                    {t("common:actions.showMore")}
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </TabsContent>

        <TabsContent value="catalog" className="flex flex-col gap-4 pt-4">
          <CatalogTabSection
            tenant={tenant}
            active={tab === "catalog"}
            canManage={canManage}
            d129Effective={d129Effective}
            installing={installMutation.isPending}
            onInstallCustom={handleInstallCustom}
            onInstallCatalogItem={handleInstallCatalogItem}
          />
        </TabsContent>
      </Tabs>
    </div>
  );
}
