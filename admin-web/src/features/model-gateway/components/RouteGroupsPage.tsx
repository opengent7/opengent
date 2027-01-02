import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  CheckIcon,
  ChevronDownIcon,
  FlaskConicalIcon,
  PencilIcon,
  PlusIcon,
  RouteIcon,
  SearchIcon,
  SlidersHorizontalIcon,
} from "~/components/icons";
import { memo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { toast } from "~/components/ui/toast";
import {
  ADVANCED_ROUTE_STRATEGIES,
  allGatewayProvidersQuery,
  allRouteGroupsQuery,
  CORE_ROUTE_STRATEGIES,
  globalRouteHealthQuery,
  modelGatewayKeys,
  type RouteGroup,
  type RouteGroupHealth,
  type RouteStrategy,
  routeGroupsPageQuery,
} from "~/features/model-gateway/api";
import { AutoGroupsAndDefaultsCard } from "~/features/model-gateway/components/AutoGroupsAndDefaultsCard";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { isSinkableStrategy } from "~/features/model-gateway/modelFamilies";
import { ROUTE_GROUPS_VIEWS, type RouteGroupsView } from "~/features/model-gateway/search";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { cn } from "~/lib/utils";

type SummaryStatus = "healthy" | "degraded" | "cooling" | "offline" | "unknown";

function summarizeRouteGroupHealthStatus(health: RouteGroupHealth | undefined): SummaryStatus {
  if (!health) return "unknown";
  if (!health.gateway_reachable) return "offline";
  let coolingAccounts = 0;
  let healthyMembers = 0;
  let degradedMembers = 0;
  for (const m of health.members) {
    if (m.status === "healthy") healthyMembers++;
    else if (m.status === "degraded") degradedMembers++;
    for (const ac of m.accounts) {
      if (ac.cooldown) coolingAccounts++;
    }
  }
  if (health.members.length === 0) return "unknown";
  if (healthyMembers === 0 && coolingAccounts > 0) return "cooling";
  if (healthyMembers === 0 && degradedMembers === 0) return "unknown";
  if (coolingAccounts > 0 || degradedMembers > 0 || healthyMembers < health.members.length) {
    return "degraded";
  }
  return "healthy";
}

const loadGatewayHealthOverviewBody = () =>
  import("~/features/model-gateway/components/GatewayHealthOverviewPage").then((m) => ({
    default: m.GatewayHealthOverviewBody,
  }));

const loadRouteGroupEditorSheet = () =>
  import("~/features/model-gateway/components/RouteGroupEditorSheet").then((m) => ({
    default: m.RouteGroupEditorSheet,
  }));

const loadPolicySimulatorSheet = () =>
  import("~/features/model-gateway/components/PolicySimulatorSheet").then((m) => ({
    default: m.PolicySimulatorSheet,
  }));

type RouteGroupsPageProps = {
  tenant: string;
  cursor?: string;
  q?: string;
  onQueryChange?: (q: string | undefined) => void;
  view?: RouteGroupsView;
  onViewChange?: (view: RouteGroupsView) => void;
};

export function RouteGroupsPage({
  tenant,
  cursor,
  q,
  onQueryChange,
  view,
  onViewChange,
}: RouteGroupsPageProps) {
  const { t } = useTranslation(["modelGateway", "nav"]);
  const [localView, setLocalView] = useState<RouteGroupsView>("groups");
  const activeView = view ?? localView;
  const setView = (next: RouteGroupsView) => {
    setLocalView(next);
    onViewChange?.(next);
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.routeGroups")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            {activeView === "health" ? (
              <Button
                variant="outline"
                size="sm"
                nativeButton={false}
                render={
                  <Link
                    to="/t/$tenantSlug/usage"
                    params={{ tenantSlug: tenant }}
                    search={{ view: "llm", llm_view: "requests" }}
                  />
                }
              >
                {t("modelGateway:healthOverview.openRequests")}
              </Button>
            ) : null}
            <GatewaySettingsButton
              tenant={tenant}
              focusSection={activeView === "health" ? "runtime" : "protection"}
            />
          </div>
        }
      />
      <ModelGatewayGate>
        <GatewayDisabledNotice tenant={tenant} />
        <Tabs value={activeView} onValueChange={(v) => setView(v as RouteGroupsView)}>
          <TabsList variant="line">
            {ROUTE_GROUPS_VIEWS.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`modelGateway:gatewaySettings.routeViews.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="groups" className="pt-4">
            <RouteGroupsBoard tenant={tenant} cursor={cursor} q={q} onQueryChange={onQueryChange} />
          </TabsContent>
          <TabsContent value="health" className="pt-4">
            {activeView === "health" ? (
              <LazyPanelBoundary load={loadGatewayHealthOverviewBody} componentProps={{ tenant }} />
            ) : null}
          </TabsContent>
        </Tabs>
      </ModelGatewayGate>
    </div>
  );
}

const ROUTE_GROUP_CARD_PAGE_SIZE = 40;
const MAX_VISIBLE_MEMBER_CHIPS = 8;
const MEMBER_CHIPS_BATCH_SIZE = 40;

function RouteGroupsBoard({ tenant, cursor, q, onQueryChange }: RouteGroupsPageProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const navigate = useNavigate();
  const setCursor = (c: string | undefined) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, cursor: c }), replace: true });

  const [simOpen, setSimOpen] = useState(false);

  const query = useQuery(routeGroupsPageQuery(tenant, cursor));
  const globalHealthQuery = useQuery(globalRouteHealthQuery(tenant));
  const healthStatusByGroup = new Map<string, SummaryStatus>();
  const healthProviderNames = new Map<string, string>();
  for (const it of globalHealthQuery.data?.items ?? []) {
    healthStatusByGroup.set(it.route_group_id, summarizeRouteGroupHealthStatus(it.health));
    for (const m of it.health?.members ?? []) {
      if (m.provider_id && m.provider_name && !healthProviderNames.has(m.provider_id)) {
        healthProviderNames.set(m.provider_id, m.provider_name);
      }
    }
  }
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "route_groups", tenant },
  );

  const [localQ, setLocalQ] = useState<string | undefined>(undefined);
  const committedQ = onQueryChange ? q : localQ;
  const searchInput = useRef<SearchInputHandle>(null);
  const [editorTarget, setEditorTarget] = useState<"create" | RouteGroup | null>(null);

  const filterQuery = (committedQ ?? "").trim().toLowerCase();
  const [visibleLimit, setVisibleLimit] = useState(ROUTE_GROUP_CARD_PAGE_SIZE);
  const listKey = `${filterQuery}\u0000${cursor ?? ""}`;
  const [prevListKey, setPrevListKey] = useState(listKey);
  if (listKey !== prevListKey) {
    setPrevListKey(listKey);
    setVisibleLimit(ROUTE_GROUP_CARD_PAGE_SIZE);
  }
  const allGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: Boolean(filterQuery),
  });

  const items = query.data?.items ?? [];
  const searchSource = filterQuery ? (allGroupsQuery.data ?? items) : items;
  const filteredItems = !filterQuery
    ? items
    : searchSource.filter(
        (g) =>
          g.name.toLowerCase().includes(filterQuery) ||
          g.model_slug.toLowerCase().includes(filterQuery) ||
          g.description.toLowerCase().includes(filterQuery),
      );
  const visibleItems =
    filteredItems.length > visibleLimit ? filteredItems.slice(0, visibleLimit) : filteredItems;

  const hasUnresolvedProviderName = visibleItems.some((g) =>
    g.members.some((m) => Boolean(m.provider_id) && !healthProviderNames.has(m.provider_id)),
  );
  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(tenant),
    enabled: !globalHealthQuery.isPending && hasUnresolvedProviderName,
  });

  const providerNames = new Map(healthProviderNames);
  for (const p of providersQuery.data ?? []) {
    providerNames.set(p.id, p.name);
  }

  return (
    <div className="flex flex-col gap-4">
      <AutoGroupsAndDefaultsCard tenant={tenant} />
      <div className="flex flex-wrap items-center justify-between gap-3">
        <DebouncedSearchInput
          className="min-w-56 flex-1 sm:max-w-sm"
          ref={searchInput}
          value={committedQ}
          onCommit={onQueryChange ?? setLocalQ}
          aria-label={t("modelGateway:routeEditor.filterPlaceholder")}
          placeholder={t("modelGateway:routeEditor.filterPlaceholder")}
        />
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => setSimOpen(true)}>
            <FlaskConicalIcon data-icon="inline-start" />
            {t("modelGateway:policies.simulator.simulateRouteBtn")}
          </Button>
          <Button size="sm" onClick={() => setEditorTarget("create")}>
            <PlusIcon data-icon="inline-start" />
            {t("modelGateway:routeGroups.create")}
          </Button>
        </div>
      </div>

      {query.isPending || (Boolean(filterQuery) && allGroupsQuery.isPending) ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          <Skeleton className="h-32 rounded-xl" />
          <Skeleton className="h-32 rounded-xl" />
          <Skeleton className="h-32 rounded-xl" />
        </div>
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : Boolean(filterQuery) && allGroupsQuery.isError ? (
        <ErrorAlert error={allGroupsQuery.error} onRetry={() => void allGroupsQuery.refetch()} />
      ) : !filterQuery && (query.data?.items.length ?? 0) === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <RouteIcon />
            </EmptyMedia>
            <EmptyTitle>{t("modelGateway:routeGroups.empty")}</EmptyTitle>
            <EmptyDescription>{t("modelGateway:routeGroups.emptyDescription")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button size="sm" onClick={() => setEditorTarget("create")}>
              <PlusIcon data-icon="inline-start" />
              {t("modelGateway:routeGroups.create")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : filteredItems.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <SearchIcon />
            </EmptyMedia>
            <EmptyTitle>{t("common:table.noMatch")}</EmptyTitle>
            <EmptyDescription>{t("common:table.noMatchDescription")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button variant="outline" size="sm" onClick={() => searchInput.current?.clear()}>
              {t("common:actions.resetFilters")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : (
        <div className="flex flex-col gap-3">
          {visibleItems.map((group) => (
            <RouteGroupCard
              key={group.id}
              tenant={tenant}
              group={group}
              providerNames={providerNames}
              healthStatus={healthStatusByGroup.get(group.id)}
              onEdit={setEditorTarget}
            />
          ))}
          {filteredItems.length > visibleItems.length ? (
            <div className="flex items-center justify-between rounded-xl border bg-muted/20 px-4 py-2.5 text-xs text-muted-foreground">
              <span>
                {t("common:table.showingOf", {
                  shown: visibleItems.length,
                  total: filteredItems.length,
                })}
              </span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setVisibleLimit((n) => n + ROUTE_GROUP_CARD_PAGE_SIZE)}
              >
                {t("common:actions.showMore")}
              </Button>
            </div>
          ) : null}
        </div>
      )}

      {!filterQuery && (pagination.hasPrev || pagination.hasNext) ? (
        <div className="flex items-center justify-end gap-2 pt-1">
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasPrev || query.isFetching}
            onClick={pagination.onPrev}
          >
            {t("common:table.prev")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasNext || query.isFetching}
            onClick={pagination.onNext}
          >
            {t("common:table.next")}
          </Button>
        </div>
      ) : null}

      {editorTarget !== null ? (
        <LazyDeferredDialog
          load={loadRouteGroupEditorSheet}
          componentProps={{
            tenant,
            initial: editorTarget === "create" ? null : editorTarget,
            onClose: () => setEditorTarget(null),
          }}
          onClose={() => setEditorTarget(null)}
        />
      ) : null}
      {simOpen ? (
        <LazyDeferredDialog
          load={loadPolicySimulatorSheet}
          componentProps={{
            tenant,
            canManage: true,
            quickPickRouteGroups: allGroupsQuery.data ?? items,
            onClose: () => setSimOpen(false),
          }}
          onClose={() => setSimOpen(false)}
        />
      ) : null}
    </div>
  );
}

type RouteGroupCardProps = {
  tenant: string;
  group: RouteGroup;
  providerNames: Map<string, string>;
  healthStatus?: SummaryStatus;
  onEdit: (group: RouteGroup) => void;
};

const RouteGroupCard = memo(function RouteGroupCard({
  tenant,
  group: g,
  providerNames,
  healthStatus,
  onEdit,
}: RouteGroupCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [strategyOpen, setStrategyOpen] = useState(false);
  const [showMoreStrategies, setShowMoreStrategies] = useState(false);
  const [visibleMembersLimit, setVisibleMembersLimit] = useState(MAX_VISIBLE_MEMBER_CHIPS);
  const isAdvancedStrategy = ADVANCED_ROUTE_STRATEGIES.includes(g.strategy);
  const visibleStrategies =
    showMoreStrategies || isAdvancedStrategy
      ? [...CORE_ROUTE_STRATEGIES, ...ADVANCED_ROUTE_STRATEGIES]
      : CORE_ROUTE_STRATEGIES;

  const disabled = g.status === "disabled";
  const hasDirtyDraft = Boolean(g.has_unpublished_changes);
  const enabledMembers = g.members.filter((m) => m.enabled !== false);
  const firstEnabledId = enabledMembers[0]?.id ?? "";
  const activeManualId = g.manual_member_ref || firstEnabledId;
  const rulesCount = g.content_routing?.rules?.length ?? 0;

  const cappedMembers = (() => {
    if (g.members.length <= visibleMembersLimit) {
      return g.members.map((member, idx) => ({ member, idx }));
    }
    const activeManualIdx =
      g.strategy === "manual" && activeManualId
        ? g.members.findIndex((m) => m.enabled !== false && m.id === activeManualId)
        : -1;
    if (activeManualIdx >= visibleMembersLimit) {
      const head = g.members
        .slice(0, Math.max(0, visibleMembersLimit - 1))
        .map((member, idx) => ({ member, idx }));
      return [...head, { member: g.members[activeManualIdx]!, idx: activeManualIdx }];
    }
    return g.members.slice(0, visibleMembersLimit).map((member, idx) => ({ member, idx }));
  })();
  const hiddenMembersCount = Math.max(0, g.members.length - cappedMembers.length);

  const invalidateKeys = [
    modelGatewayKeys.routeGroups(tenant),
    modelGatewayKeys.routeGroup(tenant, g.id),
    modelGatewayKeys.revisions(tenant, g.id),
    modelGatewayKeys.globalHealth(tenant),
  ];

  const toggleStatus = useApiMutation({
    mutationFn: (enable: boolean) =>
      api.modelRouteGroups.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: g.id },
        body: {
          status: enable ? (g.published_revision_id ? "published" : "draft") : "disabled",
          expected_version: g.draft_version,
        },
      }),
    invalidate: invalidateKeys,
    success: (_res, enable) =>
      enable ? t("modelGateway:routeGroups.enabled") : t("modelGateway:routeGroups.disabled"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDraft"),
  });

  const quickUpdate = useApiMutation({
    mutationFn: (patch: { strategy?: RouteStrategy; manual_member_ref?: string }) =>
      api.modelRouteGroups.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: g.id },
        body: {
          ...patch,
          expected_version: g.draft_version,
          publish: Boolean(g.published_revision_id) && g.status !== "disabled",
        },
      }),
    invalidate: invalidateKeys,
    success: () =>
      g.published_revision_id && g.status !== "disabled"
        ? t("modelGateway:routeEditor.publishedSuccess")
        : t("modelGateway:members.saved"),
    error: (err) => gatewayErrorMessage(err, "publish"),
  });

  const handleSelectStrategy = (next: RouteStrategy) => {
    setStrategyOpen(false);
    if (next === g.strategy) return;
    if (hasDirtyDraft) {
      toast.add({ type: "info", title: t("modelGateway:routeEditor.dirtyQuickSwitchWarn") });
      onEdit(g);
      return;
    }
    quickUpdate.mutate({
      strategy: next,
      ...(next === "manual" && firstEnabledId ? { manual_member_ref: firstEnabledId } : {}),
    });
  };

  const handleManualPick = (memberId: string) => {
    if (!memberId || memberId === activeManualId) return;
    if (hasDirtyDraft) {
      toast.add({ type: "info", title: t("modelGateway:routeEditor.dirtyQuickSwitchWarn") });
      onEdit(g);
      return;
    }
    quickUpdate.mutate({ manual_member_ref: memberId });
  };

  const protoTag = (proto: string) =>
    proto === "anthropic" ? "A" : proto === "responses" ? "R" : proto === "gemini" ? "G" : "C";

  return (
    <div
      data-testid={`route-group-card-${g.id}`}
      className={cn(
        "flex flex-col gap-3 rounded-xl border bg-card p-4 transition-colors hover:border-foreground/20",
        disabled && "opacity-75",
      )}
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <Link
              to="/t/$tenantSlug/config/route-groups/$routeGroupId"
              params={{ tenantSlug: tenant, routeGroupId: g.id }}
              className="text-sm font-medium hover:underline"
            >
              {g.name}
            </Link>
            <span className="inline-flex items-center gap-1 rounded bg-muted px-2 py-0.5 font-mono text-xs text-foreground">
              {g.model_slug}
              <CopyButton value={g.model_slug} label={g.model_slug} className="size-4" />
            </span>
            <StatusBadge kind="routeGroup" status={g.status} />
            {g.status === "published" && healthStatus && healthStatus !== "unknown" ? (
              <span
                title={t(`modelGateway:healthOverview.status.${healthStatus}`)}
                aria-label={t(`modelGateway:healthOverview.status.${healthStatus}`)}
                className={cn(
                  "inline-block size-2 rounded-full",
                  healthStatus === "healthy"
                    ? "bg-success"
                    : healthStatus === "degraded"
                      ? "bg-warning"
                      : "bg-destructive",
                )}
              />
            ) : null}
            {g.managed_mode === "auto" ? (
              <Badge
                variant="secondary"
                title={t("modelGateway:autoGroups.badgeTitle")}
                className="text-xs font-normal"
              >
                {t("modelGateway:autoGroups.badge")}
              </Badge>
            ) : null}
            {hasDirtyDraft ? (
              <Badge
                variant="outline"
                className="border-warning/30 bg-warning/10 text-warning-foreground"
              >
                {t("modelGateway:routeGroups.unpublishedChanges")}
              </Badge>
            ) : null}
          </div>
          {g.description ? (
            <p className="line-clamp-1 text-xs text-muted-foreground">{g.description}</p>
          ) : null}
        </div>
        <div className="flex items-center gap-2.5">
          <Button variant="outline" size="sm" onClick={() => onEdit(g)}>
            <PencilIcon data-icon="inline-start" />
            {t("common:actions.edit")}
          </Button>
          <Switch
            aria-label={
              disabled
                ? t("modelGateway:routeGroups.enable")
                : t("modelGateway:routeGroups.disable")
            }
            checked={!disabled}
            disabled={toggleStatus.isPending}
            onCheckedChange={(checked) => toggleStatus.mutate(checked)}
          />
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-1.5">
        {g.members.length === 0 ? (
          <span className="text-xs text-muted-foreground">{t("modelGateway:members.empty")}</span>
        ) : (
          <>
            {cappedMembers.map(({ member: m, idx }) => {
              const mEnabled = m.enabled !== false;
              const provName = providerNames.get(m.provider_id) ?? m.provider_id;
              const isManualActive =
                g.strategy === "manual" && mEnabled && Boolean(m.id) && m.id === activeManualId;
              const clickableManual = g.strategy === "manual" && mEnabled && Boolean(m.id);

              const content = (
                <>
                  {isManualActive ? <CheckIcon className="size-3 text-primary" /> : null}
                  <span className="font-medium">{provName}</span>
                  <span className="text-muted-foreground">/</span>
                  <span className="font-mono">{m.backend_model}</span>
                  <span className="rounded bg-muted px-1 text-xs text-muted-foreground">
                    {protoTag(m.protocol)}
                  </span>
                  {g.strategy === "weighted" && mEnabled ? (
                    <span className="text-xs text-muted-foreground tabular-nums">
                      ×{m.weight ?? 1}
                    </span>
                  ) : null}
                  {m.reasoning_effort ? (
                    <span className="rounded bg-muted px-1 text-xs text-muted-foreground">
                      {t(`modelGateway:effort.${m.reasoning_effort}` as never)}
                    </span>
                  ) : null}
                  {!mEnabled ? (
                    <span className="text-xs text-muted-foreground">
                      ({t("modelGateway:routeEditor.memberDisabledTag")})
                    </span>
                  ) : null}
                </>
              );

              if (clickableManual) {
                return (
                  <button
                    key={m.id || `${idx}-${m.provider_id}-${m.backend_model}`}
                    type="button"
                    disabled={quickUpdate.isPending}
                    onClick={() => handleManualPick(m.id!)}
                    className={cn(
                      "inline-flex items-center gap-1 rounded-full border px-2.5 py-1 text-xs transition-colors",
                      isManualActive
                        ? "border-primary/60 bg-primary/10 text-foreground"
                        : "border-border bg-background hover:border-foreground/30",
                    )}
                  >
                    {content}
                  </button>
                );
              }

              return (
                <span
                  key={m.id || `${idx}-${m.provider_id}-${m.backend_model}`}
                  className={cn(
                    "inline-flex items-center gap-1 rounded-full border px-2.5 py-1 text-xs",
                    mEnabled
                      ? "border-border bg-muted/25 text-foreground"
                      : "border-dashed bg-muted/10 text-muted-foreground line-through opacity-60",
                  )}
                >
                  {content}
                </span>
              );
            })}
            {hiddenMembersCount > 0 ? (
              <button
                type="button"
                data-testid={`route-group-members-more-${g.id}`}
                onClick={() => setVisibleMembersLimit((n) => n + MEMBER_CHIPS_BATCH_SIZE)}
                className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground transition-colors hover:border-foreground/40 hover:text-foreground"
              >
                {hiddenMembersCount > MEMBER_CHIPS_BATCH_SIZE
                  ? t("modelGateway:providerEditor.showMoreBatch", {
                      next: MEMBER_CHIPS_BATCH_SIZE,
                      remaining: hiddenMembersCount,
                    })
                  : t("modelGateway:providerEditor.showMore", { count: hiddenMembersCount })}
              </button>
            ) : null}
            {visibleMembersLimit > MAX_VISIBLE_MEMBER_CHIPS &&
            g.members.length > MAX_VISIBLE_MEMBER_CHIPS ? (
              <button
                type="button"
                onClick={() => setVisibleMembersLimit(MAX_VISIBLE_MEMBER_CHIPS)}
                className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground transition-colors hover:border-foreground/40 hover:text-foreground"
              >
                {t("modelGateway:providerEditor.showLess")}
              </button>
            ) : null}
          </>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-2.5 text-xs">
        <div className="flex flex-wrap items-center gap-2">
          <Popover open={strategyOpen} onOpenChange={setStrategyOpen}>
            <PopoverTrigger
              render={
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 gap-1.5 px-2.5 text-xs"
                  disabled={quickUpdate.isPending}
                  aria-label={t("modelGateway:routeEditor.routingMode")}
                />
              }
            >
              <SlidersHorizontalIcon className="size-3 text-muted-foreground" />
              <span>{t(`modelGateway:strategies.${g.strategy}`)}</span>
              <ChevronDownIcon className="size-3 text-muted-foreground" />
            </PopoverTrigger>
            <PopoverContent align="start" className="w-80 p-1.5">
              <div className="flex max-h-80 flex-col gap-0.5 overflow-y-auto">
                {visibleStrategies.map((s) => {
                  const active = s === g.strategy;
                  return (
                    <button
                      key={s}
                      type="button"
                      onClick={() => handleSelectStrategy(s)}
                      className={cn(
                        "flex items-start gap-2 rounded-md px-2.5 py-1.5 text-left transition-colors hover:bg-muted",
                        active && "bg-muted/70",
                      )}
                    >
                      <CheckIcon
                        className={cn(
                          "mt-0.5 size-3.5 shrink-0",
                          active ? "opacity-100" : "opacity-0",
                        )}
                      />
                      <div className="flex flex-col gap-0.5">
                        <span className="text-xs font-medium text-foreground">
                          {t(`modelGateway:strategies.${s}`)}
                        </span>
                        <span className="text-xs leading-snug text-muted-foreground">
                          {t(`modelGateway:strategyHints.${s}`)}
                        </span>
                      </div>
                    </button>
                  );
                })}
                {!isAdvancedStrategy ? (
                  <button
                    type="button"
                    className="mt-1 border-t px-2.5 pt-2 pb-1 text-left text-xs text-muted-foreground hover:text-foreground"
                    onClick={() => setShowMoreStrategies((v) => !v)}
                  >
                    {showMoreStrategies
                      ? t("modelGateway:routeEditor.hideMoreStrategies")
                      : t("modelGateway:routeEditor.showMoreStrategies")}
                  </button>
                ) : null}
              </div>
            </PopoverContent>
          </Popover>

          {g.affinity_mode && g.affinity_mode !== "session" ? (
            <Badge variant="secondary" className="text-xs font-normal">
              {t("modelGateway:affinity.label")}: {t(`modelGateway:affinity.${g.affinity_mode}`)}
            </Badge>
          ) : null}
          {isSinkableStrategy(g.strategy) && g.sink_mode === "keep" ? (
            <Badge variant="secondary" className="text-xs font-normal">
              {t("modelGateway:sink.keep")}
            </Badge>
          ) : null}
          {(g.first_token_timeout_sec ?? 0) > 0 ? (
            <Badge variant="secondary" className="text-xs font-normal tabular-nums">
              {t("modelGateway:firstToken.label")} {g.first_token_timeout_sec}s
            </Badge>
          ) : null}
          {(g.patience_sec ?? 0) > 0 ? (
            <Badge variant="secondary" className="text-xs font-normal tabular-nums">
              {t("modelGateway:patience.label")} {g.patience_sec}s
            </Badge>
          ) : null}
          {rulesCount > 0 ? (
            <Badge variant="secondary" className="text-xs font-normal tabular-nums">
              {t("modelGateway:routeEditor.rulesCount", { count: rulesCount })}
            </Badge>
          ) : null}
        </div>

        <div className="flex items-center gap-3 text-muted-foreground tabular-nums">
          <span className="font-mono">
            {t("modelGateway:routeGroups.version", { n: g.draft_version })}
          </span>
          <span>
            {g.published_at
              ? formatDateTime(g.published_at)
              : t("modelGateway:routeGroups.neverPublished")}
          </span>
        </div>
      </div>
    </div>
  );
});
