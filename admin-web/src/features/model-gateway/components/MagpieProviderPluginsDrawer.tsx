import { useQuery } from "@tanstack/react-query";
import {
  BlocksIcon,
  CircleAlertIcon,
  DownloadIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  SparklesIcon,
  StarIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { useCan } from "~/features/access/useCan";
import {
  modelGatewayKeys,
  providerPluginCatalogQuery,
  providerPluginsQuery,
  type ProviderPlugin,
} from "~/features/model-gateway/api";
import { MagpiePluginSignInDialog } from "~/features/model-gateway/components/MagpiePluginSignInDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { safeHttpsUrl } from "~/lib/safeUrl";

type MagpieProviderPluginsDrawerButtonProps = {
  tenant: string;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  onOpenSettings?: () => void;
};

export function MagpieProviderPluginsDrawerButton({
  tenant,
  open: controlledOpen,
  onOpenChange,
  onOpenSettings,
}: MagpieProviderPluginsDrawerButtonProps) {
  const { t } = useTranslation("modelGateway");
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = (next: boolean) => {
    setUncontrolledOpen(next);
    onOpenChange?.(next);
  };

  return (
    <>
      <Button type="button" variant="outline" size="sm" onClick={() => setOpen(true)}>
        <SparklesIcon data-icon="inline-start" />
        {t("magpiePlugins.button")}
      </Button>
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-2xl">
          <SheetHeader className="border-b">
            <SheetTitle>{t("magpiePlugins.title")}</SheetTitle>
            <SheetDescription>{t("magpiePlugins.description")}</SheetDescription>
          </SheetHeader>
          <div className="flex-1 overflow-y-auto p-6">
            {open ? (
              <MagpieProviderPluginsPanel
                tenant={tenant}
                onOpenSettings={() => {
                  setOpen(false);
                  onOpenSettings?.();
                }}
              />
            ) : null}
          </div>
        </SheetContent>
      </Sheet>
    </>
  );
}

function MagpieProviderPluginsPanel({
  tenant,
  onOpenSettings,
}: {
  tenant: string;
  onOpenSettings?: () => void;
}) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const canManage = useCan("model_gateway.manage");
  const [tab, setTab] = useState<"installed" | "catalog">("installed");
  const [customSpec, setCustomSpec] = useState("");
  const [catalogSearch, setCatalogSearch] = useState("");
  const debouncedCatalogSearch = useDebouncedValue(catalogSearch.trim());
  const [signInPlugin, setSignInPlugin] = useState<ProviderPlugin | null>(null);
  const [uninstalling, setUninstalling] = useState<ProviderPlugin | null>(null);

  const installedQuery = useQuery(providerPluginsQuery(tenant));
  const catalogQuery = useQuery({
    ...providerPluginCatalogQuery(tenant, debouncedCatalogSearch),
    enabled: tab === "catalog",
  });

  const d129Platform = installedQuery.data?.d129_platform_enabled ?? false;
  const d129Tenant = installedQuery.data?.d129_tenant_enabled ?? false;
  const d129Effective = installedQuery.data?.d129_effective ?? false;

  const installMutation = useApiMutation({
    mutationFn: (spec: string) =>
      api.modelGatewayPlugins.installModelGatewayProviderPlugin({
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
      setCustomSpec("");
      setTab("installed");
    },
  });

  const syncMutation = useApiMutation({
    mutationFn: (plugin: ProviderPlugin) =>
      api.modelGatewayPlugins.syncModelGatewayProviderPlugin({ path: { plugin: plugin.id } }),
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
        path: { plugin: plugin.id },
        body: {},
      }),
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
    ],
    success: (p) =>
      t("modelGateway:magpiePlugins.installed.providerCreated", {
        name: p.name,
      }),
  });

  const uninstallMutation = useApiMutation({
    mutationFn: (plugin: ProviderPlugin) =>
      api.modelGatewayPlugins.deleteModelGatewayProviderPlugin({ path: { plugin: plugin.id } }),
    invalidate: [
      modelGatewayKeys.providerPlugins(tenant),
      modelGatewayKeys.providerPluginCatalogAll(tenant),
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.policies(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (_, plugin) =>
      t("modelGateway:magpiePlugins.installed.uninstalled", {
        name: plugin.display_name || plugin.provider_id || plugin.spec,
      }),
  });

  const pickLang = (fallback: string, map?: Record<string, string>) => {
    const lang = i18n.language;
    const base = lang.split("-")[0] ?? lang;
    return map?.[lang] ?? map?.[base] ?? fallback;
  };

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

  return (
    <div className="flex flex-col gap-4">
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
        <TabsList>
          <TabsTrigger value="installed">
            {t("modelGateway:magpiePlugins.tabs.installed", { count: installedItems.length })}
          </TabsTrigger>
          <TabsTrigger value="catalog">{t("modelGateway:magpiePlugins.tabs.catalog")}</TabsTrigger>
        </TabsList>

        <TabsContent value="installed" className="mt-4 flex flex-col gap-4">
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
            installedItems.map((plugin) => {
              const name = plugin.display_name || plugin.provider_id || plugin.spec;
              const disabled = plugin.status === "disabled";
              const safeWebsite = safeHttpsUrl(plugin.website);
              return (
                <Card key={plugin.id}>
                  <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-2 pb-3">
                    <div className="flex min-w-0 flex-col gap-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <CardTitle className="text-base">{name}</CardTitle>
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
                          <Badge variant="outline" className="font-mono text-[11px]">
                            v{plugin.resolved_version}
                          </Badge>
                        ) : null}
                      </div>
                      <CardDescription className="flex flex-wrap items-center gap-2 font-mono text-xs">
                        <span>{plugin.spec}</span>
                        {plugin.package_digest ? (
                          <span title={plugin.package_digest}>
                            {plugin.package_digest.slice(0, 19)}…
                          </span>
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
                    </div>
                    {canManage ? (
                      <div className="flex items-center gap-2">
                        <Switch
                          aria-label={name}
                          checked={!disabled}
                          disabled={updateMutation.isPending || (!d129Effective && disabled)}
                          onCheckedChange={(checked) =>
                            updateMutation.mutate({ plugin, enabled: checked })
                          }
                        />
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("modelGateway:magpiePlugins.installed.uninstall")}
                          onClick={() => setUninstalling(plugin)}
                        >
                          <Trash2Icon className="size-4 text-destructive" />
                        </Button>
                      </div>
                    ) : null}
                  </CardHeader>
                  <CardContent className="flex flex-col gap-3">
                    {plugin.last_error ? (
                      <Alert variant="destructive">
                        <CircleAlertIcon />
                        <AlertDescription className="font-mono text-xs">
                          {plugin.last_error}
                        </AlertDescription>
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
                          {m.type.toUpperCase()}: {pickLang(m.label, m.labels)}
                        </Badge>
                      ))}
                    </div>

                    {plugin.plugin_options_schema.length > 0 ? (
                      <div className="flex flex-col gap-2 rounded-md border bg-muted/20 p-3">
                        <span className="text-xs font-medium text-muted-foreground">
                          {t("modelGateway:magpiePlugins.installed.optionsHeading")}
                        </span>
                        {plugin.plugin_options_schema.map((opt) => {
                          const currentVal = plugin.plugin_options[opt.key] ?? opt.default ?? false;
                          return (
                            <div
                              key={opt.key}
                              className="flex items-start justify-between gap-3 text-sm"
                            >
                              <div className="flex flex-col">
                                <div className="flex items-center gap-1.5">
                                  <span className="font-medium">
                                    {pickLang(opt.label, opt.labels)}
                                  </span>
                                  {opt.filters_models ? (
                                    <Badge variant="outline" className="h-4 px-1 text-[10px]">
                                      {t("modelGateway:magpiePlugins.installed.filtersModels")}
                                    </Badge>
                                  ) : null}
                                </div>
                                {opt.description ? (
                                  <span className="text-xs text-muted-foreground">
                                    {pickLang(opt.description, opt.descriptions)}
                                  </span>
                                ) : null}
                              </div>
                              <Switch
                                checked={currentVal}
                                disabled={!canManage || updateMutation.isPending || disabled}
                                onCheckedChange={(checked) =>
                                  updateMutation.mutate({
                                    plugin,
                                    pluginOptions: {
                                      ...plugin.plugin_options,
                                      [opt.key]: checked,
                                    },
                                  })
                                }
                              />
                            </div>
                          );
                        })}
                      </div>
                    ) : null}

                    {canManage ? (
                      <div className="flex flex-wrap items-center gap-2 pt-1">
                        <Button
                          type="button"
                          size="sm"
                          disabled={
                            !d129Effective ||
                            disabled ||
                            (createProviderMutation.isPending &&
                              createProviderMutation.variables?.id === plugin.id)
                          }
                          onClick={() => createProviderMutation.mutate(plugin)}
                        >
                          {createProviderMutation.isPending &&
                          createProviderMutation.variables?.id === plugin.id ? (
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
                          onClick={() => setSignInPlugin(plugin)}
                        >
                          <KeyRoundIcon data-icon="inline-start" />
                          {t("modelGateway:magpiePlugins.installed.signIn")}
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          disabled={
                            !d129Effective ||
                            disabled ||
                            (syncMutation.isPending && syncMutation.variables?.id === plugin.id)
                          }
                          onClick={() => syncMutation.mutate(plugin)}
                        >
                          {syncMutation.isPending && syncMutation.variables?.id === plugin.id ? (
                            <Spinner />
                          ) : (
                            <RefreshCwIcon data-icon="inline-start" />
                          )}
                          {t("modelGateway:magpiePlugins.installed.sync")}
                        </Button>
                      </div>
                    ) : null}
                  </CardContent>
                </Card>
              );
            })
          )}
        </TabsContent>

        <TabsContent value="catalog" className="mt-4 flex flex-col gap-4">
          {canManage ? (
            <div className="flex flex-col gap-2 rounded-lg border bg-muted/20 p-3.5">
              <div className="flex gap-2">
                <Input
                  placeholder={t("modelGateway:magpiePlugins.install.placeholder")}
                  value={customSpec}
                  disabled={!d129Effective || installMutation.isPending}
                  onChange={(e) => setCustomSpec(e.target.value)}
                />
                <Button
                  type="button"
                  disabled={!d129Effective || !customSpec.trim() || installMutation.isPending}
                  onClick={() => installMutation.mutate(customSpec)}
                >
                  {installMutation.isPending ? (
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
          ) : null}

          <InputGroup>
            <InputGroupInput
              placeholder={t("modelGateway:magpiePlugins.catalog.searchPlaceholder")}
              value={catalogSearch}
              onChange={(e) => setCatalogSearch(e.target.value)}
            />
            <InputGroupAddon>
              <SearchIcon />
            </InputGroupAddon>
            {catalogSearch ? (
              <InputGroupAddon align="inline-end">
                <InputGroupButton
                  aria-label={t("common:actions.clear")}
                  onClick={() => setCatalogSearch("")}
                >
                  <XIcon />
                </InputGroupButton>
              </InputGroupAddon>
            ) : null}
          </InputGroup>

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
              {catalogQuery.data.items.length === 0 ? (
                <p className="py-6 text-center text-sm text-muted-foreground">
                  {t("modelGateway:magpiePlugins.catalog.empty")}
                </p>
              ) : (
                catalogQuery.data.items.map((item) => {
                  const safeWebsite = safeHttpsUrl(item.website);
                  return (
                    <Card key={item.spec}>
                      <CardContent className="flex items-start justify-between gap-3 py-3.5">
                        <div className="flex min-w-0 flex-col gap-1">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="font-medium">{item.name}</span>
                            {item.provider_id ? (
                              <Badge variant="outline" className="font-mono text-[11px]">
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
                              <Badge
                                variant="outline"
                                className="text-[11px] text-muted-foreground"
                              >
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
                          <span className="truncate font-mono text-xs text-muted-foreground">
                            {item.spec}
                          </span>
                          {item.description ? (
                            <p className="text-xs text-muted-foreground">{item.description}</p>
                          ) : null}
                        </div>
                        {item.installed ? (
                          <Badge variant="secondary">
                            {t("modelGateway:magpiePlugins.catalog.installed")}
                          </Badge>
                        ) : canManage ? (
                          <Button
                            type="button"
                            size="sm"
                            variant="outline"
                            disabled={!d129Effective || !item.allowed || installMutation.isPending}
                            title={
                              !item.allowed
                                ? t("modelGateway:magpiePlugins.catalog.notAllowedHint")
                                : undefined
                            }
                            onClick={() => installMutation.mutate(item.spec)}
                          >
                            <DownloadIcon data-icon="inline-start" />
                            {t("modelGateway:magpiePlugins.install.action")}
                          </Button>
                        ) : null}
                      </CardContent>
                    </Card>
                  );
                })
              )}
            </div>
          )}
        </TabsContent>
      </Tabs>

      <MagpiePluginSignInDialog
        tenant={tenant}
        plugin={signInPlugin}
        onClose={() => setSignInPlugin(null)}
      />

      <ConfirmDialog
        open={uninstalling !== null}
        onOpenChange={(open) => !open && setUninstalling(null)}
        title={t("modelGateway:magpiePlugins.installed.uninstallTitle", {
          name: uninstalling?.display_name || uninstalling?.provider_id || uninstalling?.spec || "",
        })}
        description={t("modelGateway:magpiePlugins.installed.uninstallDescription")}
        confirmLabel={t("modelGateway:magpiePlugins.installed.uninstall")}
        destructive
        onConfirm={() => {
          if (uninstalling) return uninstallMutation.mutateAsync(uninstalling);
          return Promise.resolve();
        }}
      />
    </div>
  );
}
