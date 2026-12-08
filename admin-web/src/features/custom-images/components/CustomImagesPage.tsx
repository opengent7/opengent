import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { ClipboardCheckIcon, ContainerIcon, PlusIcon, SearchIcon, XIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupInput } from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { useCan } from "~/features/access/useCan";
import {
  type CustomImage,
  customImagesQuery,
  IMAGE_SCOPES,
  IMAGE_STATUSES,
} from "~/features/custom-images/api";
import { ImagePolicyCard } from "~/features/custom-images/components/ImagePolicyCard";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import { TenantDefaultImageCard } from "~/features/custom-images/components/TenantDefaultImageCard";
import {
  CUSTOM_IMAGE_LIST_TABS,
  type CustomImageFilters,
  type CustomImageListTab,
} from "~/features/custom-images/search";
import { useCanApproveImages, useCanCreateImage } from "~/features/custom-images/useImageAccess";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type CustomImagesPageProps = {
  tenant: string;
  filters: CustomImageFilters;
  onFiltersChange: (f: CustomImageFilters) => void;
};

function matches(img: CustomImage, q: string | undefined): boolean {
  if (!q) return true;
  const needle = q.trim().toLowerCase();
  return img.name.toLowerCase().includes(needle) || img.key.includes(needle);
}

export function CustomImagesPage({ tenant, filters, onFiltersChange }: CustomImagesPageProps) {
  const { t } = useTranslation(["customImages", "nav", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(customImagesQuery(tenant, filters.project));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const canManagePolicy = useCan("settings.view");
  const activeTab: CustomImageListTab = canManagePolicy ? filters.tab : "images";
  const tenantDetail = useQuery({ ...tenantQuery(tenant), enabled: activeTab === "policy" });
  const canCreate = useCanCreateImage();
  const canApprove = useCanApproveImages();
  const awaiting = (query.data?.items ?? []).filter((img) => img.pending_revisions > 0);
  const set = (patch: Partial<CustomImageFilters>) => onFiltersChange({ ...filters, ...patch });
  const projectName = (id?: string) =>
    id ? (projects.data?.find((p) => p.id === id)?.name ?? id) : "";
  const rows = query.data?.items.filter(
    (img) =>
      (!filters.scope || img.scope === filters.scope) &&
      (!filters.status || img.status === filters.status) &&
      (!filters.approval || img.pending_revisions > 0) &&
      matches(img, filters.q),
  );
  const filtered = Boolean(
    filters.q || filters.scope || filters.status || filters.project || filters.approval,
  );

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
            <Badge variant="outline">
              {t("customImages:pendingCount", { count: row.original.pending_revisions })}
            </Badge>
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

  const listSection = (
    <div className="flex flex-col gap-6">
      <ImageReadOnlyNote />
      {canApprove && awaiting.length > 0 && !filters.approval ? (
        <Alert>
          <ClipboardCheckIcon />
          <AlertTitle>
            {t("customImages:approvalTodo.title", { count: awaiting.length })}
          </AlertTitle>
          <AlertDescription>{t("customImages:approvalTodo.description")}</AlertDescription>
          <AlertAction>
            <Button size="sm" variant="outline" onClick={() => set({ approval: "pending" })}>
              {t("customImages:approvalTodo.show")}
            </Button>
          </AlertAction>
        </Alert>
      ) : null}
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(img) => img.id}
        defaultHidden={["autoRebuild"]}
        toolbar={
          <>
            <InputGroup className="w-56">
              <InputGroupInput
                placeholder={t("customImages:search")}
                aria-label={t("customImages:search")}
                value={filters.q ?? ""}
                onChange={(e) => set({ q: e.target.value || undefined })}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
            </InputGroup>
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
            {filters.approval ? (
              <Badge variant="secondary">{t("customImages:approvalTodo.filter")}</Badge>
            ) : null}
            {filtered ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() =>
                  onFiltersChange({
                    tab: filters.tab,
                    q: undefined,
                    project: undefined,
                    scope: undefined,
                    status: undefined,
                    approval: undefined,
                  })
                }
              >
                <XIcon data-icon="inline-start" />
                {t("customImages:filters.clear")}
              </Button>
            ) : null}
          </>
        }
        empty={
          filtered
            ? { icon: SearchIcon, title: t("customImages:empty.filtered") }
            : {
                icon: ContainerIcon,
                title: t("customImages:empty.title"),
                description: t("customImages:empty.description"),
              }
        }
      />
    </div>
  );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.customImages")}
        actions={
          canCreate && activeTab === "images" ? (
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
          ) : null
        }
      />
      {canManagePolicy ? (
        <Tabs value={activeTab} onValueChange={(next) => set({ tab: next as CustomImageListTab })}>
          <TabsList variant="line">
            {CUSTOM_IMAGE_LIST_TABS.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`customImages:listTabs.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="images" className="pt-4">
            {listSection}
          </TabsContent>
          <TabsContent value="policy" className="flex flex-col gap-6 pt-4">
            {tenantDetail.isPending ? (
              <Skeleton className="h-48" />
            ) : tenantDetail.data ? (
              <TenantDefaultImageCard tenant={tenantDetail.data} />
            ) : null}
            <ImagePolicyCard tenant={tenant} />
          </TabsContent>
        </Tabs>
      ) : (
        listSection
      )}
    </div>
  );
}
