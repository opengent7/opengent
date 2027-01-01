import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  BotIcon,
  BoxIcon,
  ChevronRightIcon,
  ClipboardCheckIcon,
  ContainerIcon,
  InfoIcon,
  LayersIcon,
  LayoutGridIcon,
  ListIcon,
  PlusIcon,
  SearchIcon,
  ShieldCheckIcon,
  TerminalIcon,
  XIcon,
} from "~/components/icons";
import { useDeferredValue, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { getSessionEpoch } from "~/features/auth/session";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import {
  type CustomImage,
  customImageKeys,
  customImagesQuery,
  IMAGE_SCOPES,
  IMAGE_STATUSES,
  imagePolicyQuery,
} from "~/features/custom-images/api";
import {
  clampPolicyState,
  ImagePolicyFields,
  policyBodyForSubmit,
  policyFormValid,
  type PolicyState,
  toPolicyState,
} from "~/features/custom-images/components/ImagePolicyCard";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import {
  STANDARD_DEFAULT_IMAGE,
  TenantDefaultImageFields,
} from "~/features/custom-images/components/TenantDefaultImageCard";
import { defaultImageErrorMessage, imageErrorMessage } from "~/features/custom-images/errors";
import { TEMPLATE_PRESETS, type TemplatePreset } from "~/features/custom-images/presets";
import {
  type CustomImageFilters,
  deriveTemplateCatalogVisibility,
  hasCustomOnlyFilters,
  patchTemplateCatalogFilters,
  type TemplateCatalogFilter,
  type TemplateViewMode,
} from "~/features/custom-images/search";
import {
  useCanApproveImages,
  useCanCreateImage,
  useImageWriteBlocked,
} from "~/features/custom-images/useImageAccess";
import { STANDARD_IMAGE_VALUE } from "~/features/instances/constants";
import { tenantKeys, tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

const CUSTOM_IMAGE_CARD_BATCH_SIZE = 24;

type CustomImagesPageProps = {
  tenant: string;
  filters: CustomImageFilters;
  onFiltersChange: (f: CustomImageFilters) => void;
};

function matches(img: CustomImage, q: string | undefined): boolean {
  if (!q) return true;
  const needle = q.trim().toLowerCase();
  return (
    img.name.toLowerCase().includes(needle) ||
    img.key.toLowerCase().includes(needle) ||
    (img.description?.toLowerCase().includes(needle) ?? false)
  );
}

function PresetIcon({ category }: { category: TemplatePreset["categoryKey"] }) {
  switch (category) {
    case "default":
      return <LayersIcon className="size-4 shrink-0 text-muted-foreground" />;
    case "codingAgent":
      return <BotIcon className="size-4 shrink-0 text-muted-foreground" />;
    case "tools":
      return <TerminalIcon className="size-4 shrink-0 text-muted-foreground" />;
    case "minimal":
      return <BoxIcon className="size-4 shrink-0 text-muted-foreground" />;
    default:
      return <ContainerIcon className="size-4 shrink-0 text-muted-foreground" />;
  }
}

export function CustomImagesPage({ tenant, filters, onFiltersChange }: CustomImagesPageProps) {
  const { t } = useTranslation(["customImages", "nav", "common"]);
  const navigate = useNavigate();
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(customImagesQuery(tenant, filters.project));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const canManagePolicy = useCan("settings.view");
  const canViewInstances = useCan("instances.view");
  const policyOpen = canManagePolicy && filters.tab === "policy";
  const [sheetDirty, setSheetDirty] = useState(false);
  const [inspectedPreset, setInspectedPreset] = useState<TemplatePreset | null>(null);
  const [visibleCardLimit, setVisibleCardLimit] = useState(CUSTOM_IMAGE_CARD_BATCH_SIZE);
  const [prevCardsScopeKey, setPrevCardsScopeKey] = useState("");
  const canCreate = useCanCreateImage();
  const canApprove = useCanApproveImages();
  let awaitingCount = 0;
  for (const img of query.data?.items ?? []) {
    if (img.pending_revisions > 0) awaitingCount += 1;
  }
  const catalog: TemplateCatalogFilter = filters.catalog ?? "all";
  const view: TemplateViewMode = filters.view ?? "cards";
  const set = (patch: Partial<CustomImageFilters>) =>
    onFiltersChange(patchTemplateCatalogFilters(filters, patch));
  const qFilter = useSyncedDebouncedFilter(filters.q, (q) => set({ q }));
  const deferredQ = useDeferredValue(filters.q);
  const policyGuard = useDirtyGuard({
    dirty: sheetDirty,
    onClose: () => set({ tab: "images" }),
  });
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id?: string) => (id ? (projectNameById.get(id) ?? id) : "");
  const rows = query.data?.items.filter(
    (img) =>
      (!filters.scope || img.scope === filters.scope) &&
      (!filters.status || img.status === filters.status) &&
      (!filters.approval || img.pending_revisions > 0) &&
      matches(img, deferredQ),
  );
  const customOnlyFilters = hasCustomOnlyFilters(filters);
  const filtered = Boolean(qFilter.text.trim() || filters.q || customOnlyFilters);

  const normalizedSearch = deferredQ?.trim().toLowerCase() ?? "";
  const urgentSearch = filters.q?.trim().toLowerCase() ?? "";
  const cardsScopeKey = `${tenant}\0${filters.project ?? ""}\0${filters.scope ?? ""}\0${filters.status ?? ""}\0${filters.approval ?? ""}\0${urgentSearch}`;
  if (prevCardsScopeKey !== cardsScopeKey) {
    setPrevCardsScopeKey(cardsScopeKey);
    if (visibleCardLimit !== CUSTOM_IMAGE_CARD_BATCH_SIZE) {
      setVisibleCardLimit(CUSTOM_IMAGE_CARD_BATCH_SIZE);
    }
  }
  const effectiveCardLimit =
    prevCardsScopeKey === cardsScopeKey ? visibleCardLimit : CUSTOM_IMAGE_CARD_BATCH_SIZE;
  const visibleCardRows = rows ? rows.slice(0, effectiveCardLimit) : undefined;
  const hasMoreCards = Boolean(rows && visibleCardRows && rows.length > visibleCardRows.length);
  const visiblePresets = TEMPLATE_PRESETS.filter((preset) => {
    if (!normalizedSearch) return true;
    const name = String(
      t(`customImages:catalog.presetsMap.${preset.id}.name` as never),
    ).toLowerCase();
    const desc = String(
      t(`customImages:catalog.presetsMap.${preset.id}.description` as never),
    ).toLowerCase();
    const cat = String(
      t(`customImages:catalog.categories.${preset.categoryKey}` as never),
    ).toLowerCase();
    return (
      name.includes(normalizedSearch) ||
      desc.includes(normalizedSearch) ||
      cat.includes(normalizedSearch) ||
      preset.defaultKey.includes(normalizedSearch) ||
      preset.highlights.some((h) => h.toLowerCase().includes(normalizedSearch))
    );
  });

  const { showPresets, showCustom } = deriveTemplateCatalogVisibility(filters);

  const columns: ColumnDef<CustomImage>[] = [
    {
      id: "name",
      header: t("customImages:fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <Link
            to="/t/$tenantSlug/config/custom-images/$imageId"
            params={{ tenantSlug: tenant, imageId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          {row.original.description ? (
            <span className="line-clamp-1 text-muted-foreground">{row.original.description}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "key",
      header: t("customImages:fields.key"),
      meta: { label: t("customImages:fields.key") },
      cell: ({ row }) => <span className="font-mono">{row.original.key}</span>,
    },
    {
      id: "scope",
      header: t("customImages:fields.scope"),
      meta: { label: t("customImages:fields.scope") },
      cell: ({ row }) =>
        row.original.scope === "project" ? (
          <span>
            {t("customImages:scope.projectOf", { name: projectName(row.original.project_id) })}
          </span>
        ) : (
          <span>{t("customImages:scope.tenant")}</span>
        ),
    },
    {
      id: "status",
      header: t("customImages:fields.status"),
      cell: ({ row }) => <StatusBadge kind="customImage" status={row.original.status} />,
    },
    {
      id: "revision",
      header: t("customImages:fields.revision"),
      meta: { label: t("customImages:fields.revision") },
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono tabular-nums">
            {row.original.published_revision
              ? t("customImages:revisionPublished", { n: row.original.published_revision })
              : t("customImages:unpublished")}
          </span>
          <span className="text-muted-foreground tabular-nums">
            {t("customImages:revisionLatest", { n: row.original.latest_revision })}
          </span>
          {row.original.pending_revisions > 0 ? (
            <Link
              to="/t/$tenantSlug/config/custom-images/$imageId"
              params={{ tenantSlug: tenant, imageId: row.original.id }}
              search={{ tab: "revisions" }}
            >
              <Badge variant="outline" className="hover:bg-accent">
                {t("customImages:pendingCount", { count: row.original.pending_revisions })}
              </Badge>
            </Link>
          ) : null}
        </div>
      ),
    },
    {
      id: "autoRebuild",
      header: t("customImages:fields.autoRebuild"),
      meta: { label: t("customImages:fields.autoRebuild") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.auto_rebuild ? t("customImages:yes") : t("customImages:no")}
        </span>
      ),
    },
    {
      id: "updated",
      header: t("customImages:fields.updatedAt"),
      meta: { label: t("customImages:fields.updatedAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDateTime(row.original.updated_at)}
        </span>
      ),
    },
  ];

  const toolbarControls = (
    <div className="flex flex-wrap items-center gap-2">
      <InputGroup className="w-56">
        <InputGroupInput
          placeholder={t("customImages:search")}
          aria-label={t("customImages:search")}
          value={qFilter.text}
          onChange={(e) => qFilter.onChange(e.target.value)}
        />
        <InputGroupAddon>
          <SearchIcon />
        </InputGroupAddon>
        {qFilter.text ? (
          <InputGroupAddon align="inline-end">
            <InputGroupButton
              size="icon-xs"
              aria-label={t("common:actions.clear")}
              onClick={qFilter.clear}
            >
              <XIcon />
            </InputGroupButton>
          </InputGroupAddon>
        ) : null}
      </InputGroup>
      <ToggleGroup
        variant="outline"
        size="sm"
        value={[catalog]}
        onValueChange={(values) => {
          const next = values[0] as TemplateCatalogFilter | undefined;
          if (next) set({ catalog: next });
        }}
      >
        <ToggleGroupItem value="all">{t("customImages:catalog.all")}</ToggleGroupItem>
        <ToggleGroupItem value="presets">{t("customImages:catalog.presets")}</ToggleGroupItem>
        <ToggleGroupItem value="custom">{t("customImages:catalog.custom")}</ToggleGroupItem>
      </ToggleGroup>
      {showCustom ? (
        <>
          <FilterSelect
            label={t("customImages:fields.project")}
            allLabel={t("customImages:filters.allProjects")}
            value={filters.project}
            options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
            onChange={(project) => set({ project })}
          />
          <FilterSelect
            label={t("customImages:fields.scope")}
            allLabel={t("customImages:filters.allScopes")}
            value={filters.scope}
            options={IMAGE_SCOPES.map((s) => ({ value: s, label: t(`customImages:scope.${s}`) }))}
            onChange={(scope) => set({ scope: scope as CustomImageFilters["scope"] })}
          />
          <FilterSelect
            label={t("customImages:fields.status")}
            allLabel={t("customImages:filters.allStatuses")}
            value={filters.status}
            options={IMAGE_STATUSES.map((s) => ({
              value: s,
              label: t(`status:customImage.${s}` as never),
            }))}
            onChange={(status) => set({ status: status as CustomImageFilters["status"] })}
          />
        </>
      ) : null}
      {filters.approval ? (
        <Badge variant="secondary" className="gap-1 pr-1">
          {t("customImages:approvalTodo.filter")}
          <button
            type="button"
            aria-label={t("common:actions.clear")}
            className="inline-flex size-4 items-center justify-center rounded-sm hover:bg-muted-foreground/20"
            onClick={() => set({ approval: undefined })}
          >
            <XIcon className="size-3" />
          </button>
        </Badge>
      ) : null}
      {filtered ? (
        <Button
          variant="ghost"
          size="sm"
          onClick={() => {
            qFilter.resetDraft();
            onFiltersChange({
              ...filters,
              q: undefined,
              project: undefined,
              scope: undefined,
              status: undefined,
              approval: undefined,
            });
          }}
        >
          <XIcon data-icon="inline-start" />
          {t("customImages:filters.clear")}
        </Button>
      ) : null}
      {showCustom ? (
        <div className="ml-auto">
          <ToggleGroup
            variant="outline"
            size="sm"
            value={[view]}
            onValueChange={(values) => {
              const next = values[0] as TemplateViewMode | undefined;
              if (next) set({ view: next });
            }}
          >
            <ToggleGroupItem value="cards" aria-label={t("customImages:catalog.viewCards")}>
              <LayoutGridIcon className="size-4" />
            </ToggleGroupItem>
            <ToggleGroupItem value="table" aria-label={t("customImages:catalog.viewTable")}>
              <ListIcon className="size-4" />
            </ToggleGroupItem>
          </ToggleGroup>
        </div>
      ) : null}
    </div>
  );

  const customCardsSection = (
    <section className="flex flex-col gap-3" aria-label={t("customImages:catalog.customSection")}>
      {showPresets ? (
        <h2 className="text-sm font-medium text-foreground">
          {t("customImages:catalog.customSection")}
        </h2>
      ) : null}
      {query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isPending ? (
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <Skeleton className="h-36 rounded-lg" />
          <Skeleton className="h-36 rounded-lg" />
          <Skeleton className="h-36 rounded-lg" />
        </div>
      ) : !rows || rows.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">{filtered ? <SearchIcon /> : <ContainerIcon />}</EmptyMedia>
            <EmptyTitle>
              {filtered ? t("customImages:empty.filtered") : t("customImages:empty.title")}
            </EmptyTitle>
            {!filtered ? (
              <EmptyDescription>{t("customImages:empty.description")}</EmptyDescription>
            ) : null}
          </EmptyHeader>
          {!filtered && canCreate ? (
            <EmptyContent>
              <Button
                variant="outline"
                nativeButton={false}
                render={
                  <Link
                    to="/t/$tenantSlug/config/custom-images/new"
                    params={{ tenantSlug: tenant }}
                    search={filters.project ? { project: filters.project } : {}}
                  />
                }
              >
                <PlusIcon data-icon="inline-start" />
                {t("customImages:empty.action")}
              </Button>
            </EmptyContent>
          ) : null}
        </Empty>
      ) : (
        <div className="flex flex-col gap-3">
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {(visibleCardRows ?? []).map((img) => {
              const canLaunch =
                canViewInstances && img.status === "active" && Boolean(img.published_revision);
              return (
                <div
                  key={img.id}
                  className="flex flex-col justify-between gap-3 rounded-lg border bg-card p-4 transition-colors hover:bg-muted/30"
                >
                  <div className="flex flex-col gap-1.5">
                    <div className="flex items-start justify-between gap-2">
                      <Link
                        to="/t/$tenantSlug/config/custom-images/$imageId"
                        params={{ tenantSlug: tenant, imageId: img.id }}
                        className="flex min-w-0 flex-1 items-center gap-2 text-sm font-medium text-foreground hover:underline"
                      >
                        <ContainerIcon className="size-4 shrink-0 text-muted-foreground" />
                        <span className="truncate">{img.name}</span>
                      </Link>
                      {img.status !== "active" ? (
                        <StatusBadge kind="customImage" status={img.status} />
                      ) : null}
                    </div>
                    <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                      <span className="font-mono">{img.key}</span>
                      <span>
                        {img.scope === "project"
                          ? t("customImages:scope.projectOf", {
                              name: projectName(img.project_id),
                            })
                          : t("customImages:scope.tenant")}
                      </span>
                    </div>
                    {img.description ? (
                      <p className="line-clamp-2 text-xs text-muted-foreground">
                        {img.description}
                      </p>
                    ) : null}
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs">
                    <div className="flex flex-wrap items-center gap-2 text-muted-foreground tabular-nums">
                      <span>
                        {img.published_revision
                          ? t("customImages:revisionPublished", { n: img.published_revision })
                          : t("customImages:unpublished")}
                      </span>
                      {img.pending_revisions > 0 ? (
                        <Link
                          to="/t/$tenantSlug/config/custom-images/$imageId"
                          params={{ tenantSlug: tenant, imageId: img.id }}
                          search={{ tab: "revisions" }}
                        >
                          <Badge variant="outline" className="hover:bg-accent">
                            {t("customImages:pendingCount", { count: img.pending_revisions })}
                          </Badge>
                        </Link>
                      ) : null}
                    </div>
                    {canLaunch ? (
                      <Button
                        variant="ghost"
                        size="xs"
                        nativeButton={false}
                        render={
                          <Link
                            to="/t/$tenantSlug/instances"
                            params={{ tenantSlug: tenant }}
                            search={{
                              create: true,
                              template: img.id,
                              ...(img.scope === "project" && img.project_id
                                ? { project: img.project_id }
                                : filters.project
                                  ? { project: filters.project }
                                  : {}),
                            }}
                          />
                        }
                      >
                        {t("customImages:catalog.createInstance")}
                        <ChevronRightIcon data-icon="inline-end" />
                      </Button>
                    ) : (
                      <Link
                        to="/t/$tenantSlug/config/custom-images/$imageId"
                        params={{ tenantSlug: tenant, imageId: img.id }}
                        className="text-muted-foreground hover:text-foreground hover:underline"
                      >
                        {t("customImages:view")}
                      </Link>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
          {hasMoreCards && visibleCardRows ? (
            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              <span className="text-xs text-muted-foreground tabular-nums">
                {t("common:table.showingOf", {
                  shown: visibleCardRows.length,
                  total: rows.length,
                })}
              </span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setVisibleCardLimit((prev) => prev + CUSTOM_IMAGE_CARD_BATCH_SIZE)}
              >
                {t("common:actions.showMore")}
              </Button>
            </div>
          ) : null}
        </div>
      )}
    </section>
  );

  const presetsSection = showPresets ? (
    <section className="flex flex-col gap-3" aria-label={t("customImages:catalog.presetsSection")}>
      <div className="flex flex-col gap-0.5">
        <h2 className="text-sm font-medium text-foreground">
          {t("customImages:catalog.presetsSection")}
        </h2>
        <p className="text-xs text-muted-foreground">
          {t("customImages:catalog.presetsSectionHint")}
        </p>
      </div>
      {visiblePresets.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <SearchIcon />
            </EmptyMedia>
            <EmptyTitle>{t("customImages:empty.filtered")}</EmptyTitle>
          </EmptyHeader>
        </Empty>
      ) : (
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {visiblePresets.map((preset) => {
            const presetName = t(`customImages:catalog.presetsMap.${preset.id}.name` as never);
            const presetDesc = t(
              `customImages:catalog.presetsMap.${preset.id}.description` as never,
            );
            const categoryLabel = t(
              `customImages:catalog.categories.${preset.categoryKey}` as never,
            );
            return (
              <div
                key={preset.id}
                className="flex flex-col justify-between gap-3 rounded-lg border bg-card p-4 transition-colors hover:bg-muted/30"
              >
                <div className="flex flex-col gap-1.5">
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 flex-1 items-center gap-2">
                      <PresetIcon category={preset.categoryKey} />
                      <span className="truncate text-sm font-medium text-foreground">
                        {presetName}
                      </span>
                    </div>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-xs"
                      aria-label={t("customImages:catalog.inspectPreset", { name: presetName })}
                      onClick={() => setInspectedPreset(preset)}
                    >
                      <InfoIcon className="size-3.5 text-muted-foreground" />
                    </Button>
                  </div>
                  <span className="text-xs text-muted-foreground">{categoryLabel}</span>
                  <p className="line-clamp-2 text-xs text-muted-foreground">{presetDesc}</p>
                </div>

                <div className="flex items-center justify-between gap-2 border-t pt-3">
                  <div className="flex min-w-0 flex-wrap gap-1">
                    {preset.highlights.length > 0 ? (
                      preset.highlights.slice(0, 3).map((tag) => (
                        <span
                          key={tag}
                          className="rounded-sm bg-muted px-1.5 py-0.5 text-xs text-muted-foreground"
                        >
                          {tag}
                        </span>
                      ))
                    ) : (
                      <span className="rounded-sm bg-muted px-1.5 py-0.5 text-xs text-muted-foreground">
                        {t("customImages:catalog.presetNoProviders")}
                      </span>
                    )}
                  </div>
                  {preset.kind === "runtime" && canViewInstances ? (
                    <Button
                      variant="ghost"
                      size="xs"
                      nativeButton={false}
                      render={
                        <Link
                          to="/t/$tenantSlug/instances"
                          params={{ tenantSlug: tenant }}
                          search={{
                            create: true,
                            template: STANDARD_IMAGE_VALUE,
                            ...(filters.project ? { project: filters.project } : {}),
                          }}
                        />
                      }
                    >
                      {t("customImages:catalog.createInstance")}
                      <ChevronRightIcon data-icon="inline-end" />
                    </Button>
                  ) : canCreate ? (
                    <Button
                      variant="ghost"
                      size="xs"
                      nativeButton={false}
                      render={
                        <Link
                          to="/t/$tenantSlug/config/custom-images/new"
                          params={{ tenantSlug: tenant }}
                          search={{
                            ...(preset.kind === "starter" ? { preset: preset.id } : {}),
                            ...(filters.project ? { project: filters.project } : {}),
                          }}
                        />
                      }
                    >
                      {preset.kind === "runtime"
                        ? t("customImages:catalog.customize")
                        : t("customImages:catalog.usePreset")}
                      <ChevronRightIcon data-icon="inline-end" />
                    </Button>
                  ) : (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      onClick={() => setInspectedPreset(preset)}
                    >
                      {t("customImages:view")}
                    </Button>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </section>
  ) : null;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.customImages")}
        actions={
          canCreate || canManagePolicy ? (
            <>
              {canManagePolicy ? (
                <Button variant="outline" onClick={() => set({ tab: "policy" })}>
                  <ShieldCheckIcon data-icon="inline-start" />
                  {t("customImages:policySheet.open")}
                </Button>
              ) : null}
              {canCreate ? (
                <Button
                  nativeButton={false}
                  render={
                    <Link
                      to="/t/$tenantSlug/config/custom-images/new"
                      params={{ tenantSlug: tenant }}
                      search={filters.project ? { project: filters.project } : {}}
                    />
                  }
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("customImages:create")}
                </Button>
              ) : null}
            </>
          ) : null
        }
      />

      <div className="flex flex-col gap-6">
        <ImageReadOnlyNote />
        {canApprove && awaitingCount > 0 && !filters.approval ? (
          <Alert>
            <ClipboardCheckIcon />
            <AlertTitle>
              {t("customImages:approvalTodo.title", { count: awaitingCount })}
            </AlertTitle>
            <AlertDescription>{t("customImages:approvalTodo.description")}</AlertDescription>
            <AlertAction>
              <Button size="sm" variant="outline" onClick={() => set({ approval: "pending" })}>
                {t("customImages:approvalTodo.show")}
              </Button>
            </AlertAction>
          </Alert>
        ) : null}

        {toolbarControls}

        {showCustom ? (
          view === "table" ? (
            <DataTable
              columns={columns}
              data={rows}
              isPending={query.isPending}
              error={query.error}
              onRetry={() => void query.refetch()}
              getRowId={(img) => img.id}
              onRowClick={(row) =>
                void navigate({
                  to: "/t/$tenantSlug/config/custom-images/$imageId",
                  params: { tenantSlug: tenant, imageId: row.id },
                })
              }
              defaultHidden={["autoRebuild"]}
              empty={
                filtered
                  ? { icon: SearchIcon, title: t("customImages:empty.filtered") }
                  : {
                      icon: ContainerIcon,
                      title: t("customImages:empty.title"),
                      description: t("customImages:empty.description"),
                      action: canCreate ? (
                        <Button
                          nativeButton={false}
                          render={
                            <Link
                              to="/t/$tenantSlug/config/custom-images/new"
                              params={{ tenantSlug: tenant }}
                            />
                          }
                        >
                          <PlusIcon data-icon="inline-start" />
                          {t("customImages:empty.action")}
                        </Button>
                      ) : undefined,
                    }
              }
            />
          ) : (
            customCardsSection
          )
        ) : null}

        {presetsSection}
      </div>

      <Sheet
        open={inspectedPreset !== null}
        onOpenChange={(open) => {
          if (!open) setInspectedPreset(null);
        }}
      >
        <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-lg">
          {inspectedPreset ? (
            <>
              <SheetHeader className="border-b px-6 py-4">
                <SheetTitle>
                  {t(`customImages:catalog.presetsMap.${inspectedPreset.id}.name` as never)}
                </SheetTitle>
                <SheetDescription>
                  {t(`customImages:catalog.presetsMap.${inspectedPreset.id}.description` as never)}
                </SheetDescription>
              </SheetHeader>
              <div className="flex flex-1 flex-col gap-5 overflow-y-auto px-6 py-5">
                <Alert>
                  <InfoIcon />
                  <AlertDescription>
                    {inspectedPreset.kind === "runtime"
                      ? t("customImages:catalog.presetReadyNotice")
                      : t("customImages:catalog.presetBuildNotice")}
                  </AlertDescription>
                </Alert>

                <div className="flex flex-col gap-1.5">
                  <h3 className="text-xs font-medium text-muted-foreground">
                    {t("customImages:catalog.presetProviders")}
                  </h3>
                  <p className="text-sm text-foreground">
                    {inspectedPreset.spec.providersMode === "default"
                      ? t("customImages:catalog.presetAllProviders")
                      : inspectedPreset.spec.providers.length === 0
                        ? t("customImages:catalog.presetNoProviders")
                        : inspectedPreset.spec.providers.join(", ")}
                  </p>
                </div>

                {inspectedPreset.highlights.length > 0 ? (
                  <div className="flex flex-col gap-2">
                    <h3 className="text-xs font-medium text-muted-foreground">
                      {t("customImages:catalog.presetPackages")}
                    </h3>
                    <div className="flex flex-wrap gap-1.5">
                      {inspectedPreset.highlights.map((tag) => (
                        <span
                          key={tag}
                          className="rounded-md bg-muted px-2 py-1 text-xs text-foreground"
                        >
                          {tag}
                        </span>
                      ))}
                    </div>
                  </div>
                ) : null}

                <div className="flex flex-wrap gap-2 pt-2">
                  {inspectedPreset.kind === "runtime" && canViewInstances ? (
                    <Button
                      nativeButton={false}
                      render={
                        <Link
                          to="/t/$tenantSlug/instances"
                          params={{ tenantSlug: tenant }}
                          search={{
                            create: true,
                            template: STANDARD_IMAGE_VALUE,
                            ...(filters.project ? { project: filters.project } : {}),
                          }}
                        />
                      }
                    >
                      {t("customImages:catalog.createInstance")}
                      <ChevronRightIcon data-icon="inline-end" />
                    </Button>
                  ) : null}
                  {canCreate ? (
                    <Button
                      variant={inspectedPreset.kind === "runtime" ? "outline" : "default"}
                      nativeButton={false}
                      render={
                        <Link
                          to="/t/$tenantSlug/config/custom-images/new"
                          params={{ tenantSlug: tenant }}
                          search={{
                            ...(inspectedPreset.kind === "starter"
                              ? { preset: inspectedPreset.id }
                              : {}),
                            ...(filters.project ? { project: filters.project } : {}),
                          }}
                        />
                      }
                    >
                      {inspectedPreset.kind === "runtime"
                        ? t("customImages:catalog.customize")
                        : t("customImages:catalog.usePreset")}
                    </Button>
                  ) : null}
                </div>
              </div>
            </>
          ) : null}
        </SheetContent>
      </Sheet>

      {canManagePolicy ? (
        <Sheet open={policyOpen} onOpenChange={policyGuard.onOpenChange}>
          <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-2xl">
            <SheetHeader className="border-b px-6 py-4">
              <SheetTitle>{t("customImages:policySheet.title")}</SheetTitle>
              <SheetDescription>{t("customImages:policySheet.description")}</SheetDescription>
            </SheetHeader>
            {policyOpen ? (
              <ImagePolicySheetBody key={tenant} tenant={tenant} onDirtyChange={setSheetDirty} />
            ) : null}
          </SheetContent>
          <ConfirmDialog {...policyGuard.confirmProps} />
        </Sheet>
      ) : null}
    </div>
  );
}

type Tenant = components["schemas"]["Tenant"];

function ImagePolicySheetBody({
  tenant,
  onDirtyChange,
}: {
  tenant: string;
  onDirtyChange: (dirty: boolean) => void;
}) {
  const { t } = useTranslation(["customImages", "common", "settings"]);
  const tenantDetail = useQuery(tenantQuery(tenant));
  const imagesQuery = useQuery(customImagesQuery(tenant));
  const policyQuery = useQuery(imagePolicyQuery(tenant));
  const writeBlocked = useImageWriteBlocked();

  const [defaultDraft, setDefaultDraft] = useState<string | null>(null);
  const [policyDraft, setPolicyDraft] = useState<PolicyState | null>(null);
  const [defaultError, setDefaultError] = useState<unknown>(null);
  const [policyError, setPolicyError] = useState<unknown>(null);

  const tenantData: Tenant | undefined = tenantDetail.data;
  const savedDefault = tenantData?.default_custom_image_id ?? STANDARD_DEFAULT_IMAGE;
  const defaultValue = defaultDraft ?? savedDefault;
  const defaultDirty = Boolean(tenantData && defaultValue !== savedDefault);

  const policyView = policyQuery.data;
  const savedPolicy = policyView ? toPolicyState(policyView) : null;
  const clampedPolicy = policyView ? clampPolicyState(policyView) : null;
  const policyValue = policyDraft ?? clampedPolicy;
  const policyDirty = Boolean(
    policyView &&
    !writeBlocked &&
    policyValue &&
    savedPolicy &&
    JSON.stringify(policyValue) !== JSON.stringify(savedPolicy),
  );
  const policyUnsaved = Boolean(
    policyView &&
    !writeBlocked &&
    policyDraft !== null &&
    clampedPolicy &&
    JSON.stringify(policyDraft) !== JSON.stringify(clampedPolicy),
  );
  const policyValid = !policyView || !policyValue || policyFormValid(policyValue, policyView);

  useEffect(() => {
    onDirtyChange(defaultDirty || policyUnsaved);
    return () => onDirtyChange(false);
  }, [defaultDirty, onDirtyChange, policyUnsaved]);

  const saveDefault = useApiMutation({
    mutationFn: (nextVal: string) =>
      api.tenants.update({
        path: { tenant: tenantData?.slug ?? tenant },
        body: { default_custom_image_id: nextVal === STANDARD_DEFAULT_IMAGE ? null : nextVal },
      }),
    invalidate: [tenantKeys.detail(tenant), customImageKeys.all(tenant)],
    toastError: false,
  });

  const savePolicy = useApiMutation({
    mutationFn: (body: PolicyState) => api.tenants.setImagePolicy({ path: { tenant }, body }),
    invalidate: [customImageKeys.policy(tenant)],
    toastError: false,
  });

  const saving = saveDefault.isPending || savePolicy.isPending;
  const canSave = (defaultDirty || policyDirty) && (!policyDirty || policyValid) && !saving;

  const handleSave = async () => {
    if (!canSave) return;
    const epoch = getSessionEpoch();
    setDefaultError(null);
    setPolicyError(null);
    let defaultOk = true;
    let policyOk = true;
    if (defaultDirty) {
      try {
        await saveDefault.mutateAsync(defaultValue);
        if (getSessionEpoch() !== epoch) return;
        setDefaultDraft(null);
      } catch (err) {
        if (getSessionEpoch() !== epoch) return;
        defaultOk = false;
        setDefaultError(err);
      }
    }
    if (policyDirty && policyView && policyValue) {
      if (getSessionEpoch() !== epoch) return;
      try {
        await savePolicy.mutateAsync(policyBodyForSubmit(policyValue, policyView));
        if (getSessionEpoch() !== epoch) return;
        setPolicyDraft(null);
      } catch (err) {
        if (getSessionEpoch() !== epoch) return;
        policyOk = false;
        setPolicyError(err);
      }
    }
    if (getSessionEpoch() !== epoch) return;
    if (defaultOk && policyOk) {
      toast.add({ type: "success", title: t("settings:saved") });
    }
  };

  return (
    <>
      <div className="flex flex-1 flex-col gap-6 overflow-y-auto px-6 py-5">
        <section aria-label={t("customImages:tenantDefault.title")} className="flex flex-col gap-3">
          <h3 className="text-sm font-medium text-foreground">
            {t("customImages:tenantDefault.title")}
          </h3>
          {tenantDetail.isPending || imagesQuery.isPending ? (
            <Skeleton className="h-20" aria-busy="true" />
          ) : tenantDetail.isError ? (
            <ErrorAlert error={tenantDetail.error} onRetry={() => void tenantDetail.refetch()} />
          ) : imagesQuery.isError ? (
            <ErrorAlert error={imagesQuery.error} onRetry={() => void imagesQuery.refetch()} />
          ) : tenantData ? (
            <>
              {defaultError ? (
                <ErrorAlert error={defaultError} message={defaultImageErrorMessage(defaultError)} />
              ) : null}
              <TenantDefaultImageFields
                tenant={tenantData}
                images={imagesQuery.data.items}
                value={defaultValue}
                disabled={saving}
                onChange={setDefaultDraft}
              />
            </>
          ) : null}
        </section>

        <section
          aria-label={t("customImages:imagePolicy.title")}
          className="flex flex-col gap-4 border-t pt-6"
        >
          <h3 className="text-sm font-medium text-foreground">
            {t("customImages:imagePolicy.title")}
          </h3>
          {policyQuery.isPending ? (
            <Skeleton className="h-48" aria-busy="true" />
          ) : policyQuery.isError ? (
            <ErrorAlert error={policyQuery.error} onRetry={() => void policyQuery.refetch()} />
          ) : policyView && policyValue ? (
            <>
              {policyError ? (
                <ErrorAlert
                  error={policyError}
                  message={imageErrorMessage(policyError, "policy")}
                />
              ) : null}
              <ImagePolicyFields
                view={policyView}
                value={policyValue}
                writeBlocked={writeBlocked || saving}
                onChange={setPolicyDraft}
              />
            </>
          ) : null}
        </section>
      </div>

      <SheetFooter className="flex-row justify-end border-t px-6 py-4">
        <Button type="button" disabled={!canSave} onClick={() => void handleSave()}>
          {saving ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </SheetFooter>
    </>
  );
}
