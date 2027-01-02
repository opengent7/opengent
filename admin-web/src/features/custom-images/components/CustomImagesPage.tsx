import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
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
import { type ComponentProps, useDeferredValue, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyPanelBoundary, type LazyPanelLoader } from "~/components/LazyPanelBoundary";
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
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import {
  type CustomImage,
  customImagesQuery,
  IMAGE_SCOPES,
  IMAGE_STATUSES,
} from "~/features/custom-images/api";
import type { CustomImagesTable } from "~/features/custom-images/components/CustomImagesTable";
import type { ImagePolicySheetBody } from "~/features/custom-images/components/ImagePolicySheetBody";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import { TEMPLATE_PRESETS, type TemplatePreset } from "~/features/custom-images/presets";
import {
  type CustomImageFilters,
  deriveTemplateCatalogVisibility,
  hasCustomOnlyFilters,
  patchTemplateCatalogFilters,
  type TemplateCatalogFilter,
  type TemplateViewMode,
} from "~/features/custom-images/search";
import { useCanApproveImages, useCanCreateImage } from "~/features/custom-images/useImageAccess";
import { STANDARD_IMAGE_VALUE } from "~/features/instances/constants";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

const CUSTOM_IMAGE_CARD_BATCH_SIZE = 24;

const loadPolicySheetBody: LazyPanelLoader<ComponentProps<typeof ImagePolicySheetBody>> = () =>
  import("~/features/custom-images/components/ImagePolicySheetBody").then((m) => ({
    default: m.ImagePolicySheetBody,
  }));

const loadCustomImagesTable: LazyPanelLoader<ComponentProps<typeof CustomImagesTable>> = () =>
  import("~/features/custom-images/components/CustomImagesTable").then((m) => ({
    default: m.CustomImagesTable,
  }));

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
  const queryClient = useQueryClient();
  const query = useQuery(customImagesQuery(tenant, filters.project));
  const { showPresets, showCustom } = deriveTemplateCatalogVisibility(filters);
  const [openedProjectsTenant, setOpenedProjectsTenant] = useState<string | null>(null);
  const lastRetriedProjectsErrorRef = useRef(0);
  const hasProjectScopedImages = Boolean(
    query.data?.items.some((img) => img.scope === "project" && Boolean(img.project_id)),
  );
  const projectsEnabled =
    showCustom &&
    (openedProjectsTenant === tenant || Boolean(filters.project) || hasProjectScopedImages);
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: projectsEnabled,
  });
  const activateProjects = () => {
    if (!showCustom) return;
    if (!projectsEnabled) {
      lastRetriedProjectsErrorRef.current = 0;
      setOpenedProjectsTenant(tenant);
      return;
    }
    const state = queryClient.getQueryState(tenantProjectsQuery(tenant).queryKey);
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedProjectsErrorRef.current
    ) {
      lastRetriedProjectsErrorRef.current = state.errorUpdateCount;
      void projects.refetch();
    }
  };
  const canManagePolicy = useCan("settings.view");
  const canViewInstances = useCan("instances.view");
  const policyOpen = canManagePolicy && filters.tab === "policy";
  const [inspectedPreset, setInspectedPreset] = useState<TemplatePreset | null>(null);
  const [visibleCardLimit, setVisibleCardLimit] = useState(CUSTOM_IMAGE_CARD_BATCH_SIZE);
  const [prevCardsScopeKey, setPrevCardsScopeKey] = useState("");
  const searchInputRef = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(Boolean(filters.q));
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
  const deferredQ = useDeferredValue(filters.q);
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id?: string) => (id ? (projectNameById.get(id) ?? id) : "");
  const loadedProjectOptions = (projects.data ?? []).map((p) => ({ value: p.id, label: p.name }));
  const projectOptions =
    filters.project && !projectNameById.has(filters.project)
      ? [{ value: filters.project, label: filters.project }, ...loadedProjectOptions]
      : loadedProjectOptions;
  const rows = query.data?.items.filter(
    (img) =>
      (!filters.scope || img.scope === filters.scope) &&
      (!filters.status || img.status === filters.status) &&
      (!filters.approval || img.pending_revisions > 0) &&
      matches(img, deferredQ),
  );
  const customOnlyFilters = hasCustomOnlyFilters(filters);
  const filtered = Boolean(hasSearchText || filters.q || customOnlyFilters);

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

  const toolbarControls = (
    <div className="flex flex-wrap items-center gap-2">
      <DebouncedSearchInput
        ref={searchInputRef}
        value={filters.q}
        onCommit={(q) => set({ q })}
        onHasTextChange={setHasSearchText}
        className="w-56"
        placeholder={t("customImages:search")}
        aria-label={t("customImages:search")}
        clearSize="icon-xs"
      />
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
          <div
            className="inline-flex"
            onPointerDownCapture={activateProjects}
            onClickCapture={activateProjects}
            onFocusCapture={activateProjects}
            onKeyDownCapture={(e) => {
              if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown") {
                activateProjects();
              }
            }}
          >
            <FilterSelect
              label={t("customImages:fields.project")}
              allLabel={t("customImages:filters.allProjects")}
              value={filters.project}
              options={projectOptions}
              onChange={(project) => set({ project })}
            />
          </div>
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
            searchInputRef.current?.resetDraft();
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
            <LazyPanelBoundary
              load={loadCustomImagesTable}
              componentProps={{
                tenant,
                rows,
                isPending: query.isPending,
                error: query.error,
                onRetry: () => void query.refetch(),
                filtered,
                canCreate,
                projectNameById,
              }}
              fallback={<Skeleton className="h-64 w-full" />}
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
        <ImagePolicyDrawer
          tenant={tenant}
          open={policyOpen}
          onClose={() => set({ tab: "images" })}
        />
      ) : null}
    </div>
  );
}

function ImagePolicyDrawer({
  tenant,
  open,
  onClose,
}: {
  tenant: string;
  open: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation(["customImages"]);
  const [sheetDirty, setSheetDirty] = useState(false);
  const policyGuard = useDirtyGuard({
    dirty: sheetDirty,
    onClose,
  });

  return (
    <Sheet open={open} onOpenChange={policyGuard.onOpenChange}>
      <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-2xl">
        <SheetHeader className="border-b px-6 py-4">
          <SheetTitle>{t("customImages:policySheet.title")}</SheetTitle>
          <SheetDescription>{t("customImages:policySheet.description")}</SheetDescription>
        </SheetHeader>
        {open ? (
          <LazyPanelBoundary
            key={tenant}
            load={loadPolicySheetBody}
            namespaces={["customImages", "common", "settings"]}
            componentProps={{ tenant, onDirtyChange: setSheetDirty }}
            fallback={
              <div className="flex flex-1 flex-col gap-4 px-6 py-5" aria-busy="true">
                <Skeleton className="h-20 w-full" />
                <Skeleton className="h-48 w-full" />
              </div>
            }
          />
        ) : null}
      </SheetContent>
      <ConfirmDialog {...policyGuard.confirmProps} />
    </Sheet>
  );
}
