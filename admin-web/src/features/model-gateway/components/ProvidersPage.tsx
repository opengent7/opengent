import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  ActivityIcon,
  CableIcon,
  ExternalLinkIcon,
  MoreHorizontalIcon,
  PlusIcon,
  SearchIcon,
  Trash2Icon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { maskSecretLast4 } from "~/lib/format";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { VendorLogo } from "~/components/VendorLogo";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { toast } from "~/components/ui/toast";
import {
  allGatewayProvidersQuery,
  type GatewayProvider,
  gatewayProvidersPageQuery,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { DeleteProviderDialog } from "~/features/model-gateway/components/DeleteProviderDialog";
import type { ExternalPluginKey } from "~/features/model-gateway/components/ExternalConnectorEditor";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { MagpieProviderPluginsDrawerButton } from "~/features/model-gateway/components/MagpieProviderPluginsDrawer";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { PluginsDrawerButton } from "~/features/model-gateway/components/PluginsDrawer";
import {
  type ProviderEditorDuplicate,
  ProviderEditorSheet,
} from "~/features/model-gateway/components/ProviderEditorSheet";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";

type ProvidersPageProps = {
  tenant: string;
  cursor?: string;
  q?: string;
  onQueryChange?: (q: string | undefined) => void;
  magpiePluginsOpen?: boolean;
  onMagpiePluginsOpenChange?: (open: boolean) => void;
  pluginsOpen?: boolean;
  onPluginsOpenChange?: (open: boolean) => void;
  settingsOpen?: boolean;
  onSettingsOpenChange?: (open: boolean) => void;
};

export function ProvidersPage({
  tenant,
  cursor,
  q,
  onQueryChange,
  magpiePluginsOpen,
  onMagpiePluginsOpenChange,
  pluginsOpen,
  onPluginsOpenChange,
  settingsOpen,
  onSettingsOpenChange,
}: ProvidersPageProps) {
  const { t } = useTranslation("nav");
  const [externalRequest, setExternalRequest] = useState<{
    pluginKey: ExternalPluginKey;
    nonce: number;
  } | null>(null);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("items.modelGateway")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <MagpieProviderPluginsDrawerButton
              tenant={tenant}
              open={magpiePluginsOpen}
              onOpenChange={onMagpiePluginsOpenChange}
              onOpenSettings={() => onSettingsOpenChange?.(true)}
            />
            <PluginsDrawerButton
              tenant={tenant}
              open={pluginsOpen}
              onOpenChange={onPluginsOpenChange}
              onAddConnector={(pluginKey) => setExternalRequest({ pluginKey, nonce: Date.now() })}
            />
            <GatewaySettingsButton
              tenant={tenant}
              focusSection="runtime"
              open={settingsOpen}
              onOpenChange={onSettingsOpenChange}
            />
          </div>
        }
      />
      <ModelGatewayGate>
        <GatewayDisabledNotice tenant={tenant} />
        <ProvidersTable
          tenant={tenant}
          cursor={cursor}
          q={q}
          onQueryChange={onQueryChange}
          externalRequest={externalRequest}
          onClearExternalRequest={() => setExternalRequest(null)}
        />
      </ModelGatewayGate>
    </div>
  );
}

function ProvidersTable({
  tenant,
  cursor,
  q,
  onQueryChange,
  externalRequest,
  onClearExternalRequest,
}: ProvidersPageProps & {
  externalRequest: { pluginKey: ExternalPluginKey; nonce: number } | null;
  onClearExternalRequest: () => void;
}) {
  const { t } = useTranslation(["modelGateway", "common", "config"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const setCursor = (c: string | undefined) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, cursor: c }), replace: true });
  const query = useQuery(gatewayProvidersPageQuery(tenant, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "gateway_providers", tenant },
  );
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [editing, setEditing] = useState<GatewayProvider | "new" | null>(null);
  const [duplicateTemplate, setDuplicateTemplate] = useState<ProviderEditorDuplicate | null>(null);
  const [deleting, setDeleting] = useState<GatewayProvider | null>(null);
  const [localQ, setLocalQ] = useState<string | undefined>(undefined);
  const committedQ = onQueryChange ? q : localQ;
  const searchFilter = useSyncedDebouncedFilter(committedQ, (next) => {
    if (onQueryChange) onQueryChange(next);
    else setLocalQ(next);
  });
  const needle = searchFilter.text.trim().toLowerCase();
  const allProvidersQuery = useQuery({
    ...allGatewayProvidersQuery(tenant),
    enabled: Boolean(needle),
  });
  const toggleProvider = useApiMutation({
    mutationFn: ({ provider, active }: { provider: GatewayProvider; active: boolean }) =>
      api.modelGateway.updateProvider({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id },
        body: { status: active ? "active" : "disabled" },
      }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    onSuccess: (_, { provider }) => {
      void queryClient.invalidateQueries({
        queryKey: modelGatewayKeys.provider(tenant, provider.id),
        exact: true,
      });
    },
    success: t("modelGateway:providers.updated"),
    error: (err) => gatewayErrorMessage(err, "providerSave"),
  });
  const activeEditing = externalRequest ? "new" : editing;
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id: string) => projectNameById.get(id) ?? id;
  const sourceItems = needle ? (allProvidersQuery.data ?? query.data?.items) : query.data?.items;
  const filteredItems = sourceItems
    ? needle
      ? sourceItems.filter((p) => {
          const hay = [
            p.name,
            p.plugin_key,
            p.upstream_provider,
            p.chat_base_url,
            p.responses_base_url,
            p.anthropic_base_url,
            p.gemini_base_url,
            p.upstream_base_url,
            p.inference_base_url,
          ]
            .filter(Boolean)
            .join(" ")
            .toLowerCase();
          return hay.includes(needle);
        })
      : sourceItems
    : undefined;
  const columns: ColumnDef<GatewayProvider>[] = [
    {
      id: "name",
      header: t("modelGateway:providers.fields.name"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <VendorLogo
            vendor={row.original.upstream_provider || row.original.plugin_key || row.original.name}
            className="text-muted-foreground"
          />
          <div className="flex min-w-0 flex-col">
            {row.original.provider_kind === "native" ? (
              <button
                type="button"
                className="max-w-44 truncate text-left font-medium hover:underline"
                title={row.original.name}
                onClick={() => setEditing(row.original)}
              >
                {row.original.name}
              </button>
            ) : (
              <Link
                to="/t/$tenantSlug/config/model-gateway/$providerId"
                params={{ tenantSlug: tenant, providerId: row.original.id }}
                className="max-w-44 truncate font-medium hover:underline"
                title={row.original.name}
              >
                {row.original.name}
              </Link>
            )}
            <span className="text-muted-foreground">
              {t(`modelGateway:plugins.${row.original.plugin_key}`)}
            </span>
          </div>
        </div>
      ),
    },
    {
      id: "kind",
      header: t("modelGateway:providers.fields.kind"),
      cell: ({ row }) => <ProviderKindBadge kind={row.original.provider_kind} />,
    },
    {
      id: "endpoint",
      header: t("modelGateway:providers.fields.endpoint"),
      meta: { label: t("modelGateway:providers.fields.endpoint") },
      cell: ({ row }) => <ProviderEndpoint provider={row.original} />,
    },
    {
      id: "credential",
      header: t("modelGateway:providers.fields.credential"),
      meta: { label: t("modelGateway:providers.fields.credential") },
      cell: ({ row }) =>
        row.original.provider_kind === "native" ? (
          <span className="text-muted-foreground">{t("modelGateway:providers.inAccounts")}</span>
        ) : (
          <span className="font-mono text-muted-foreground">
            {maskSecretLast4(row.original.inference_key_last4)}
          </span>
        ),
    },
    {
      id: "projects",
      header: t("modelGateway:providers.fields.projects"),
      meta: { label: t("modelGateway:providers.fields.projects") },
      cell: ({ row }) =>
        row.original.allowed_project_ids.length === 0 ? (
          <span className="text-muted-foreground">{t("config:allProjects")}</span>
        ) : (
          <div className="flex flex-wrap gap-1">
            {row.original.allowed_project_ids.map((id) => (
              <Badge key={id} variant="outline">
                {projectName(id)}
              </Badge>
            ))}
          </div>
        ),
    },
    {
      id: "status",
      header: t("modelGateway:providers.fields.status"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <Switch
            aria-label={t("modelGateway:providers.toggleStatus", { name: row.original.name })}
            checked={row.original.status === "active"}
            disabled={toggleProvider.isPending}
            onCheckedChange={(active) => toggleProvider.mutate({ provider: row.original, active })}
          />
          <StatusBadge kind="gatewayProvider" status={row.original.status} />
        </div>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-20 text-right" },
      cell: ({ row }) => (
        <ProviderRowActions
          tenant={tenant}
          provider={row.original}
          onEdit={() => setEditing(row.original)}
          onDelete={() => setDeleting(row.original)}
        />
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={filteredItems}
        isPending={needle ? allProvidersQuery.isPending : query.isPending}
        isRefreshing={
          needle
            ? allProvidersQuery.isFetching && !allProvidersQuery.isPending
            : query.isFetching && query.isPlaceholderData
        }
        error={needle ? (allProvidersQuery.error ?? query.error) : query.error}
        onRetry={() => void (needle ? allProvidersQuery.refetch() : query.refetch())}
        getRowId={(p) => p.id}
        onRowClick={(row) => {
          if (row.provider_kind === "native") {
            setEditing(row);
            return;
          }
          void navigate({
            to: "/t/$tenantSlug/config/model-gateway/$providerId",
            params: { tenantSlug: tenant, providerId: row.id },
          });
        }}
        pagination={needle ? undefined : pagination}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <InputGroup className="w-60">
              <InputGroupInput
                aria-label={t("modelGateway:providers.searchPlaceholder")}
                placeholder={t("modelGateway:providers.searchPlaceholder")}
                value={searchFilter.text}
                onChange={(e) => searchFilter.onChange(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {searchFilter.text ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    aria-label={t("common:actions.clear")}
                    onClick={searchFilter.clear}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
            <Button
              size="sm"
              onClick={() => {
                onClearExternalRequest();
                setDuplicateTemplate(null);
                setEditing("new");
              }}
            >
              <PlusIcon data-icon="inline-start" />
              {t("modelGateway:providers.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={searchFilter.clear}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: CableIcon,
                title: t("modelGateway:providers.empty"),
                description: t("modelGateway:providers.emptyDescription"),
              }
        }
      />
      {activeEditing ? (
        <ProviderEditorSheet
          key={
            externalRequest
              ? `ext-${externalRequest.pluginKey}-${externalRequest.nonce}`
              : activeEditing === "new"
                ? `new-${duplicateTemplate?.name ?? ""}`
                : activeEditing.id
          }
          tenant={tenant}
          initial={activeEditing === "new" ? null : activeEditing}
          duplicateFrom={activeEditing === "new" ? duplicateTemplate : null}
          initialMode={externalRequest ? "external" : "native"}
          initialExternalPlugin={externalRequest?.pluginKey}
          defaultAutoPublishRoutes={activeEditing === "new" && !externalRequest}
          onClose={() => {
            setEditing(null);
            setDuplicateTemplate(null);
            onClearExternalRequest();
          }}
          onRequestDelete={(p) => setDeleting(p)}
          onRequestDuplicate={(tpl) => {
            onClearExternalRequest();
            setDuplicateTemplate(tpl);
            setEditing("new");
          }}
          onSaved={(p) => {
            if (activeEditing === "new" && p.provider_kind === "external_connector") {
              void navigate({
                to: "/t/$tenantSlug/config/model-gateway/$providerId",
                params: { tenantSlug: tenant, providerId: p.id },
              });
            }
          }}
        />
      ) : null}
      <DeleteProviderDialog tenant={tenant} provider={deleting} onClose={() => setDeleting(null)} />
    </>
  );
}

type ProviderEndpointProps = { provider: GatewayProvider };

function ProviderEndpoint({ provider }: ProviderEndpointProps) {
  const { t } = useTranslation("modelGateway");
  if (provider.provider_kind === "native") {
    const primaryUrl =
      provider.upstream_provider === "magpie_plugin"
        ? provider.upstream_config?.plugin_spec ||
          provider.upstream_config?.plugin_provider_id ||
          provider.upstream_base_url
        : provider.chat_base_url ||
          provider.responses_base_url ||
          provider.anthropic_base_url ||
          provider.gemini_base_url ||
          provider.upstream_base_url;
    const protoBadges = [
      provider.chat_base_url ? "OpenAI" : null,
      provider.responses_base_url ? "Responses" : null,
      provider.anthropic_base_url ? "Anthropic" : null,
      provider.gemini_base_url ? "Gemini" : null,
    ].filter((x): x is string => x !== null);
    return (
      <div className="flex flex-col gap-0.5">
        <div className="flex flex-wrap items-center gap-1">
          <span>
            {provider.upstream_provider ? t(`upstreams.${provider.upstream_provider}`) : "—"}
          </span>
          {protoBadges.map((b) => (
            <Badge key={b} variant="secondary" className="h-4 px-1.5 text-xs">
              {b}
            </Badge>
          ))}
        </div>
        <span
          className="max-w-40 truncate font-mono text-xs text-muted-foreground"
          title={primaryUrl || undefined}
        >
          {primaryUrl || t("providers.officialUrl")}
        </span>
      </div>
    );
  }
  return (
    <div className="flex flex-col">
      <span className="max-w-40 truncate font-mono" title={provider.inference_base_url}>
        {provider.inference_base_url}
      </span>
      <span className="text-muted-foreground">
        {provider.management_base_url ? t("providers.hasManagement") : t("providers.noManagement")}
      </span>
    </div>
  );
}

type ProviderRowActionsProps = {
  tenant: string;
  provider: GatewayProvider;
  onEdit: () => void;
  onDelete: () => void;
};

function ProviderRowActions({ tenant, provider, onEdit, onDelete }: ProviderRowActionsProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const test = useApiMutation({
    mutationFn: () =>
      api.modelGateway.testProvider({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id },
      }),
    error: (err) => gatewayErrorMessage(err, "providerTest"),
    onSuccess: (r) => {
      toast.add({
        type: r.ok ? "success" : "error",
        title: t(r.ok ? "modelGateway:connectionTest.ok" : "modelGateway:connectionTest.failed", {
          name: provider.name,
        }),
        description: r.ok
          ? t("modelGateway:connectionTest.latency", { ms: r.latency_ms })
          : t(`modelGateway:connectionTest.classes.${r.error_class ?? "internal"}`),
      });
    },
  });

  return (
    <div className="flex items-center justify-end gap-0.5">
      <Button variant="ghost" size="sm" className="px-2" onClick={onEdit}>
        {t("common:actions.edit")}
      </Button>
      <DropdownMenu>
        <DropdownMenuTrigger
          render={
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={t("common:actions.more")}
              disabled={test.isPending}
            />
          }
        >
          {test.isPending ? <Spinner /> : <MoreHorizontalIcon />}
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-40">
          <DropdownMenuGroup>
            <DropdownMenuItem disabled={test.isPending} onClick={() => test.mutate()}>
              <ActivityIcon />
              {t("modelGateway:connectionTest.button")}
            </DropdownMenuItem>
            <DropdownMenuItem
              render={
                <Link
                  to="/t/$tenantSlug/config/model-gateway/$providerId"
                  params={{ tenantSlug: tenant, providerId: provider.id }}
                />
              }
            >
              <ExternalLinkIcon />
              {t("modelGateway:providers.details")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuItem variant="destructive" onClick={onDelete}>
              <Trash2Icon />
              {t("common:actions.delete")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
}
