import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BoxesIcon, PlusIcon, SearchIcon, XIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { computeAffectedRouteGroups } from "~/features/model-gateway/affectedRouteGroups";
import {
  allCatalogEntriesQuery,
  allRouteGroupsQuery,
  type CatalogEntry,
  catalogEntriesQuery,
  type GatewayProvider,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { AffectedRouteGroupsAlert } from "~/features/model-gateway/components/AffectedRouteGroupsAlert";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type CatalogTableProps = { tenant: string; provider: GatewayProvider };

export function CatalogTable({ tenant, provider }: CatalogTableProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery(catalogEntriesQuery(tenant, provider.id, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "gateway_catalog", tenant, providerId: provider.id },
  );
  const [editing, setEditing] = useState<CatalogEntry | "new" | null>(null);
  const [deleting, setDeleting] = useState<CatalogEntry | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const allEntriesQuery = useQuery({
    ...allCatalogEntriesQuery(tenant, provider.id),
    enabled: Boolean(needle),
  });
  const sourceItems = needle ? allEntriesQuery.data : query.data?.items;
  const filteredItems = sourceItems
    ? needle
      ? sourceItems.filter((m) =>
          [m.model_slug, m.display_name, m.backend_model, m.backend_route_ref]
            .filter(Boolean)
            .join(" ")
            .toLowerCase()
            .includes(needle),
        )
      : sourceItems
    : undefined;
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const routeGroups = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: deleting !== null,
  });
  const affectedRouteGroups = deleting
    ? computeAffectedRouteGroups(
        routeGroups.data,
        (m) =>
          m.provider_id === provider.id &&
          m.backend_model === deleting.backend_model &&
          (m.backend_route_ref ?? "") === (deleting.backend_route_ref ?? ""),
        (dm) =>
          dm.provider_id === provider.id &&
          dm.backend_model === deleting.backend_model &&
          !(deleting.backend_route_ref ?? ""),
      )
    : [];
  const remove = useApiMutation({
    mutationFn: (vars: { m: CatalogEntry; affectedCount: number }) =>
      api.modelGateway.deleteModelCatalogEntry({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id, model: vars.m.id },
      }),
    invalidate: [
      modelGatewayKeys.models(tenant, provider.id),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (_res, vars) =>
      vars.affectedCount > 0
        ? t("modelGateway:models.deletedDetached", { count: vars.affectedCount })
        : t("modelGateway:models.deleted"),
    toastError: false,
  });
  const columns: ColumnDef<CatalogEntry>[] = [
    {
      id: "slug",
      header: t("modelGateway:models.fields.slug"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-mono font-medium">{row.original.model_slug}</span>
          {row.original.display_name ? (
            <span className="text-muted-foreground">{row.original.display_name}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "backend",
      header: t("modelGateway:models.fields.backendModel"),
      cell: ({ row }) => (
        <div className="flex flex-col font-mono">
          <span>{row.original.backend_model}</span>
          {row.original.backend_route_ref ? (
            <span className="text-muted-foreground">{row.original.backend_route_ref}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "protocols",
      header: t("modelGateway:models.fields.protocols"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.protocols.map((p) => (
            <Badge key={p} variant="secondary">
              {t(`modelGateway:protocols.${p}`)}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "context",
      header: t("modelGateway:models.fields.contextTokens"),
      meta: { label: t("modelGateway:models.fields.contextTokens"), className: "text-right" },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {row.original.context_tokens
            ? formatNumber(row.original.context_tokens, i18n.language)
            : "—"}
        </span>
      ),
    },
    {
      id: "price",
      header: t("modelGateway:models.fields.price"),
      meta: { label: t("modelGateway:models.fields.price"), className: "text-right" },
      cell: ({ row }) => {
        const pr = row.original.price;
        if (provider.count_free) {
          return (
            <div className="flex flex-col items-end gap-0.5">
              <span className="font-mono text-xs tabular-nums">$0 / $0</span>
              <Badge variant="secondary" className="text-xs font-normal">
                {t("modelGateway:models.providerFreeTag")}
              </Badge>
            </div>
          );
        }
        if (!pr) {
          return (
            <span className="text-xs text-muted-foreground">
              {t("modelGateway:models.unpriced")}
            </span>
          );
        }
        const rate = provider.price_rate ?? 1;
        return (
          <div className="flex flex-col items-end gap-0.5">
            <span className="font-mono text-xs tabular-nums">
              ${pr.input_per_mtok} / ${pr.output_per_mtok}
            </span>
            <div className="flex items-center gap-1">
              {row.original.price_source === "catalog" ? (
                <Badge variant="outline" className="h-4 px-1 text-xs font-normal">
                  {t("modelGateway:models.priceSourceCatalog")}
                </Badge>
              ) : null}
              {rate !== 1 ? (
                <Badge variant="secondary" className="h-4 px-1 text-xs font-normal tabular-nums">
                  {t("modelGateway:models.priceRateTag", { rate })}
                </Badge>
              ) : null}
            </div>
          </div>
        );
      },
    },
    {
      id: "source",
      header: t("modelGateway:models.fields.source"),
      meta: { label: t("modelGateway:models.fields.source") },
      cell: ({ row }) => t(`modelGateway:sources.${row.original.source}`),
    },
    {
      id: "enabled",
      header: t("modelGateway:models.fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-col items-start gap-1">
          <StatusBadge kind="catalogEntry" status={row.original.enabled ? "enabled" : "disabled"} />
          {!row.original.enabled && row.original.disabled_reason ? (
            <span className="text-xs text-muted-foreground" data-testid="catalog-disabled-reason">
              {t(`modelGateway:models.disabledReasons.${row.original.disabled_reason}`, {
                time: row.original.disabled_at ? formatDateTime(row.original.disabled_at) : "",
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-32 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" onClick={() => setEditing(row.original)}>
            {t("common:actions.edit")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              setDeleteError(null);
              setDeleting(row.original);
            }}
          >
            {t("common:actions.delete")}
          </Button>
        </div>
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={filteredItems}
        isPending={needle ? allEntriesQuery.isPending : query.isPending}
        isRefreshing={
          needle
            ? allEntriesQuery.isFetching && !allEntriesQuery.isPending
            : query.isFetching && query.isPlaceholderData
        }
        error={needle ? (allEntriesQuery.error ?? query.error) : query.error}
        onRetry={() => void (needle ? allEntriesQuery.refetch() : query.refetch())}
        getRowId={(m) => m.id}
        pagination={needle ? undefined : pagination}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <InputGroup className="w-60">
              <InputGroupInput
                aria-label={t("modelGateway:models.searchPlaceholder")}
                placeholder={t("modelGateway:models.searchPlaceholder")}
                value={searchText}
                onChange={(e) => setSearchText(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {searchText ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    aria-label={t("common:actions.clear")}
                    onClick={() => setSearchText("")}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("modelGateway:models.create")}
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
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: BoxesIcon,
                title: t("modelGateway:models.empty"),
                description: t("modelGateway:models.emptyDescription"),
              }
        }
      />
      {editing ? (
        <CatalogDialog
          tenant={tenant}
          provider={provider}
          initial={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("modelGateway:models.deleteTitle")}
        description={t("modelGateway:models.deleteDescription", {
          name: deleting?.model_slug ?? "",
        })}
        error={
          deleteError ? (
            <ErrorAlert
              error={deleteError}
              message={gatewayErrorMessage(deleteError, "modelDelete")}
            />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (!deleting) return;
          setDeleteError(null);
          try {
            await remove.mutateAsync({ m: deleting, affectedCount: affectedRouteGroups.length });
          } catch (err) {
            setDeleteError(err);
            throw err;
          }
        }}
      >
        <AffectedRouteGroupsAlert items={affectedRouteGroups} />
      </ConfirmDialog>
    </>
  );
}
