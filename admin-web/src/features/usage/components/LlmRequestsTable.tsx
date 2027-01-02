import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ListIcon } from "~/components/icons";
import { memo, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allGatewayProvidersQuery, allRouteGroupsQuery } from "~/features/model-gateway/api";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { llmUsageRequestsQuery } from "~/features/usage/api";
import {
  type ActiveFilterChip,
  buildLlmRequestColumns,
  LlmRequestsToolbar,
} from "~/features/usage/components/llmRequestsShared";
import type { LlmRequestFilters, LlmUsageFilters, UsageSearch } from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";

type LlmRequest = components["schemas"]["LlmUsageRequest"];

const ALL = "__all__";
const loadRequestDiagnosticsDrawer = () =>
  import("~/features/usage/components/RequestDiagnosticsDrawer").then((m) => ({
    default: m.RequestDiagnosticsDrawer,
  }));

type LlmRequestsTableProps = {
  access: TenantAccess;
  filters: LlmUsageFilters;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
};

export function LlmRequestsTable({ access, filters, search, onSearch }: LlmRequestsTableProps) {
  const canDiagnose = can(access, "model_gateway.manage");
  const [inspecting, setInspecting] = useState<LlmRequest | null>(null);

  return (
    <div className="flex flex-col gap-2">
      <LlmRequestsTableContent
        access={access}
        filters={filters}
        search={search}
        onSearch={onSearch}
        canDiagnose={canDiagnose}
        onInspect={setInspecting}
      />
      {canDiagnose && inspecting ? (
        <LazyDialogBoundary
          load={loadRequestDiagnosticsDrawer}
          componentProps={{
            tenantId: access.tenant.id,
            tenantSlug: access.tenant.slug,
            request: inspecting,
            onClose: () => setInspecting(null),
          }}
          onClose={() => setInspecting(null)}
        />
      ) : null}
    </div>
  );
}

type LlmRequestsTableContentProps = LlmRequestsTableProps & {
  canDiagnose: boolean;
  onInspect: (request: LlmRequest) => void;
};

const LlmRequestsTableContent = memo(function LlmRequestsTableContent({
  access,
  filters,
  search,
  onSearch,
  canDiagnose,
  onInspect,
}: LlmRequestsTableContentProps) {
  const { t, i18n } = useTranslation(["llmUsage", "status", "common"]);
  const locale = i18n.language;
  const canInspectRequest = (r: LlmRequest) => canDiagnose && r.protocol_path === "model_gateway";
  const requestFilters: LlmRequestFilters = {
    ...filters,
    ...(search.llm_user ? { user_id: search.llm_user } : {}),
    ...(search.llm_model ? { model: search.llm_model } : {}),
    ...(search.llm_status ? { status: search.llm_status } : {}),
    ...(search.llm_provider ? { provider_id: search.llm_provider } : {}),
    ...(search.llm_route_group ? { route_group_id: search.llm_route_group } : {}),
    ...(search.llm_virtual_key ? { virtual_key_id: search.llm_virtual_key } : {}),
    ...(search.llm_error_class ? { error_class: search.llm_error_class } : {}),
    ...(search.llm_retried ? { retried_only: true } : {}),
  };
  const set = (patch: Partial<UsageSearch>) =>
    onSearch({
      ...search,
      ...filters,
      view: "llm",
      llm_view: "requests",
      req_cursor: undefined,
      ...patch,
    });
  const tenantSlug = access.tenant.slug;
  const [providersOpenedFor, setProvidersOpenedFor] = useState<string | null>(null);
  const [routeGroupsOpenedFor, setRouteGroupsOpenedFor] = useState<string | null>(null);
  const providersOpened = providersOpenedFor === tenantSlug;
  const routeGroupsOpened = routeGroupsOpenedFor === tenantSlug;
  const memberFilter = isTenantAdmin(access) || access.tenantRole === "auditor";
  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(tenantSlug),
    enabled:
      Boolean(tenantSlug) && canDiagnose && (providersOpened || Boolean(search.llm_provider)),
    retry: false,
  });
  const routeGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenantSlug),
    enabled:
      Boolean(tenantSlug) && canDiagnose && (routeGroupsOpened || Boolean(search.llm_route_group)),
    retry: false,
  });
  const requestsOptions = llmUsageRequestsQuery(
    access.tenant.id,
    requestFilters,
    search.req_cursor,
  );
  const requests = useQuery(requestsOptions);
  const pagination = useCursorPage(
    search.req_cursor,
    (cursor) =>
      onSearch({ ...search, ...filters, view: "llm", llm_view: "requests", req_cursor: cursor }),
    requests.data?.next_page_token,
    requests.isPlaceholderData,
    { list: "llm_requests", tenant: access.tenant.id, ...requestFilters },
  );

  const columns = buildLlmRequestColumns({
    t,
    locale,
    timeZone: filters.tz,
    includeMember: true,
    includeFirstByte: true,
    showDetailedMetadata: true,
    canInspectRequest,
    onInspect,
  });

  const modelInput = useSyncedDebouncedFilter(search.llm_model, (llm_model) => set({ llm_model }));
  const hasFilters = Boolean(
    search.llm_user ||
    search.llm_model ||
    search.llm_status ||
    search.llm_provider ||
    search.llm_route_group ||
    search.llm_virtual_key ||
    search.llm_error_class ||
    search.llm_retried,
  );
  const resetFilters = () => {
    modelInput.clear();
    set({
      llm_user: undefined,
      llm_model: undefined,
      llm_status: undefined,
      llm_provider: undefined,
      llm_route_group: undefined,
      llm_virtual_key: undefined,
      llm_error_class: undefined,
      llm_retried: undefined,
    });
  };
  const providerItems = providersQuery.data ?? [];
  const routeGroupItems = routeGroupsQuery.data ?? [];
  const showProviderSelect =
    canDiagnose &&
    (Boolean(search.llm_provider) || !providersQuery.isSuccess || providerItems.length > 0);
  const showRouteGroupSelect =
    canDiagnose &&
    (Boolean(search.llm_route_group) || !routeGroupsQuery.isSuccess || routeGroupItems.length > 0);
  const providerOptions = [
    { value: ALL, label: t("requests.filters.allProviders") },
    ...(search.llm_provider && !providerItems.some((p) => p.id === search.llm_provider)
      ? [{ value: search.llm_provider, label: search.llm_provider }]
      : []),
    ...providerItems.map((p) => ({ value: p.id, label: p.name })),
  ];
  const routeGroupOptions = [
    { value: ALL, label: t("requests.filters.allRouteGroups") },
    ...(search.llm_route_group && !routeGroupItems.some((g) => g.id === search.llm_route_group)
      ? [{ value: search.llm_route_group, label: search.llm_route_group }]
      : []),
    ...routeGroupItems.map((g) => ({ value: g.id, label: g.name })),
  ];
  const activeChips: ActiveFilterChip[] = [
    ...(search.llm_virtual_key
      ? [
          {
            key: "virtual_key",
            label: t("requests.diagnostics.virtualKey", { id: search.llm_virtual_key }),
            onClear: () => set({ llm_virtual_key: undefined }),
          },
        ]
      : []),
    ...(search.llm_provider && !showProviderSelect
      ? [
          {
            key: "provider",
            label: search.llm_provider,
            onClear: () => set({ llm_provider: undefined }),
          },
        ]
      : []),
    ...(search.llm_route_group && !showRouteGroupSelect
      ? [
          {
            key: "route_group",
            label: search.llm_route_group,
            onClear: () => set({ llm_route_group: undefined }),
          },
        ]
      : []),
  ];

  const toolbar = (
    <LlmRequestsToolbar
      leadingFilters={
        memberFilter ? (
          <MemberFilterPicker
            tenant={access.tenant.slug}
            label={t("requests.filters.member")}
            allLabel={t("requests.filters.allMembers")}
            value={search.llm_user}
            onChange={(llm_user) => set({ llm_user })}
          />
        ) : null
      }
      extraFilters={
        <>
          {showProviderSelect ? (
            <OptionSelect
              className="w-44"
              label={t("requests.filters.provider")}
              value={search.llm_provider ?? ALL}
              options={providerOptions}
              searchable
              loading={providersQuery.isFetching}
              onOpenChange={(open) => {
                if (!open) return;
                setProvidersOpenedFor(tenantSlug);
                if (providersQuery.isError && !providersQuery.isFetching) {
                  void providersQuery.refetch({ cancelRefetch: false });
                }
              }}
              onChange={(value) => set({ llm_provider: value === ALL ? undefined : value })}
            />
          ) : null}
          {showRouteGroupSelect ? (
            <OptionSelect
              className="w-44"
              label={t("requests.filters.routeGroup")}
              value={search.llm_route_group ?? ALL}
              options={routeGroupOptions}
              searchable
              loading={routeGroupsQuery.isFetching}
              onOpenChange={(open) => {
                if (!open) return;
                setRouteGroupsOpenedFor(tenantSlug);
                if (routeGroupsQuery.isError && !routeGroupsQuery.isFetching) {
                  void routeGroupsQuery.refetch({ cancelRefetch: false });
                }
              }}
              onChange={(value) => set({ llm_route_group: value === ALL ? undefined : value })}
            />
          ) : null}
        </>
      }
      modelInput={modelInput}
      status={search.llm_status}
      errorClass={search.llm_error_class}
      retried={search.llm_retried}
      autoRefreshQueryKey={requestsOptions.queryKey}
      onStatusChange={(llm_status) => set({ llm_status })}
      onErrorClassChange={(llm_error_class) => set({ llm_error_class })}
      onToggleRetried={() => set({ llm_retried: search.llm_retried ? undefined : true })}
      chips={activeChips}
      hasFilters={hasFilters}
      onReset={resetFilters}
    />
  );

  return (
    <DataTable
      columns={columns}
      data={requests.data?.items}
      isPending={requests.isPending}
      isRefreshing={requests.isFetching && requests.isPlaceholderData}
      error={requests.error}
      onRetry={() => void requests.refetch()}
      getRowId={(row) => row.request_id}
      onRowClick={canDiagnose ? onInspect : undefined}
      isRowClickable={canDiagnose ? canInspectRequest : undefined}
      pagination={pagination}
      toolbar={toolbar}
      empty={{
        icon: ListIcon,
        title: t("requests.empty.title"),
        description: t("requests.empty.description"),
      }}
    />
  );
});
