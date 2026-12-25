import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  ClipboardCheckIcon,
  ContainerIcon,
  PlusIcon,
  SearchIcon,
  ShieldCheckIcon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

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
import type { CustomImageFilters } from "~/features/custom-images/search";
import { useCanApproveImages, useCanCreateImage } from "~/features/custom-images/useImageAccess";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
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
  const navigate = useNavigate();
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(customImagesQuery(tenant, filters.project));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const canManagePolicy = useCan("settings.view");
  const policyOpen = canManagePolicy && filters.tab === "policy";
  const tenantDetail = useQuery({ ...tenantQuery(tenant), enabled: policyOpen });
  const [policyDirty, setPolicyDirty] = useState(false);
  const [defaultDirty, setDefaultDirty] = useState(false);
  const canCreate = useCanCreateImage();
  const canApprove = useCanApproveImages();
  const awaiting = (query.data?.items ?? []).filter((img) => img.pending_revisions > 0);
  const set = (patch: Partial<CustomImageFilters>) => onFiltersChange({ ...filters, ...patch });
  const policyGuard = useDirtyGuard({
    dirty: policyDirty || defaultDirty,
    onClose: () => set({ tab: "images" }),
  });
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id?: string) => (id ? (projectNameById.get(id) ?? id) : "");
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
        onRowClick={(row) =>
          void navigate({
            to: "/t/$tenantSlug/config/custom-images/$imageId",
            params: { tenantSlug: tenant, imageId: row.id },
          })
        }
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
              {filters.q ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    aria-label={t("common:actions.clear")}
                    onClick={() => set({ q: undefined })}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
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
    </div>
  );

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
      {listSection}
      {canManagePolicy ? (
        <Sheet open={policyOpen} onOpenChange={policyGuard.onOpenChange}>
          <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-2xl">
            <SheetHeader className="border-b px-6 py-4">
              <SheetTitle>{t("customImages:policySheet.title")}</SheetTitle>
              <SheetDescription>{t("customImages:policySheet.description")}</SheetDescription>
            </SheetHeader>
            <div className="flex flex-1 flex-col gap-6 overflow-y-auto px-6 py-5">
              {tenantDetail.isPending ? (
                <Skeleton className="h-48" />
              ) : tenantDetail.isError ? (
                <ErrorAlert
                  error={tenantDetail.error}
                  onRetry={() => void tenantDetail.refetch()}
                />
              ) : tenantDetail.data ? (
                <TenantDefaultImageCard
                  tenant={tenantDetail.data}
                  onDirtyChange={setDefaultDirty}
                />
              ) : null}
              <ImagePolicyCard tenant={tenant} onDirtyChange={setPolicyDirty} />
            </div>
          </SheetContent>
          <ConfirmDialog {...policyGuard.confirmProps} />
        </Sheet>
      ) : null}
    </div>
  );
}
