import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon, PlusIcon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { configKeys, secretsQuery } from "~/features/config/api";
import { AllowedProjectsCell } from "~/features/config/components/AllowedProjectsCell";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatRelative, maskSecretLast4 } from "~/lib/format";

type Secret = components["schemas"]["Secret"];

type SecretsTableProps = { tenant: string; scope: "tenant" | "project"; projectId?: string };

const loadSecretDialog = () =>
  import("~/features/config/components/SecretDialog").then((m) => ({
    default: m.SecretDialog,
  }));

const secretHaystackCache = new WeakMap<Secret, string>();

function getSecretHaystack(secret: Secret): string {
  let hay = secretHaystackCache.get(secret);
  if (hay === undefined) {
    hay = [secret.name, secret.env_name, secret.file_name, secret.description]
      .filter(Boolean)
      .join(" ")
      .toLowerCase();
    secretHaystackCache.set(secret, hay);
  }
  return hay;
}

export function SecretsTable({ tenant, scope, projectId }: SecretsTableProps) {
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(secretsQuery(tenant, { scope, project_id: projectId }));
  const scopedRows = query.data?.items.filter(
    (s) => s.scope === scope && (scope === "tenant" || s.project_id === projectId),
  );
  const needProjects =
    scope === "tenant" &&
    !projectId &&
    Boolean(scopedRows?.some((s) => s.allowed_project_ids.length > 0));
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: needProjects });
  const projectsById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const [editing, setEditing] = useState<Secret | "new" | null>(null);
  const [deleting, setDeleting] = useState<Secret | null>(null);
  const searchInputRef = useRef<SearchInputHandle>(null);
  const [committedSearch, setCommittedSearch] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const needle = (committedSearch ?? "").trim().toLowerCase();
  const remove = useApiMutation({
    mutationFn: (s: Secret) =>
      api.secrets.delete({ headers: { "X-OpenGent-Tenant": tenant }, path: { secret: s.id } }),
    invalidate: [configKeys.secrets(tenant), configKeys.providers(tenant)],
    success: t("config:secrets.deleted"),
  });
  const rows = scopedRows
    ? needle
      ? scopedRows.filter((s) => getSecretHaystack(s).includes(needle))
      : scopedRows
    : undefined;

  const resetSearch = () => {
    searchInputRef.current?.clear();
    setCommittedSearch(undefined);
  };

  const columns: ColumnDef<Secret>[] = [
    {
      id: "name",
      header: t("config:secrets.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name}</span>
          {row.original.description ? (
            <span className="text-muted-foreground">{row.original.description}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "type",
      header: t("config:secrets.fields.type"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <Badge variant="secondary">{t(`config:secrets.types.${row.original.type}`)}</Badge>
          {row.original.type === "env" && row.original.env_name ? (
            <div className="flex items-center gap-1">
              <span className="font-mono">{row.original.env_name}</span>
              <CopyButton value={row.original.env_name} label={row.original.env_name} />
            </div>
          ) : null}
          {row.original.type === "file" ? (
            <div className="flex items-center gap-1">
              <span className="font-mono text-muted-foreground">
                /run/opengent/secrets/{row.original.file_name}
              </span>
              <CopyButton
                value={`/run/opengent/secrets/${row.original.file_name}`}
                label={`/run/opengent/secrets/${row.original.file_name}`}
              />
            </div>
          ) : null}
        </div>
      ),
    },
    {
      id: "value",
      header: t("config:secrets.fields.value"),
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">
          {maskSecretLast4(row.original.last4)}
        </span>
      ),
    },
    ...(scope === "tenant"
      ? [
          {
            id: "projects",
            header: t("config:secrets.fields.projects"),
            meta: { label: t("config:secrets.fields.projects") },
            cell: ({ row }) => (
              <AllowedProjectsCell
                projectIds={row.original.allowed_project_ids}
                projectsById={projectsById}
              />
            ),
          } satisfies ColumnDef<Secret>,
        ]
      : []),
    {
      id: "updated",
      header: t("config:secrets.fields.updated"),
      meta: { label: t("config:secrets.fields.updated") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatRelative(row.original.updated_at)}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-32 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          <Button
            variant="ghost"
            size="sm"
            aria-label={t("config:secrets.editLabel", { name: row.original.name })}
            onClick={() => setEditing(row.original)}
          >
            {t("common:actions.edit")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-label={t("config:secrets.deleteLabel", { name: row.original.name })}
            onClick={() => setDeleting(row.original)}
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
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(s) => s.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <DebouncedSearchInput
              ref={searchInputRef}
              className="w-64"
              value={committedSearch}
              onCommit={setCommittedSearch}
              onHasTextChange={setHasSearchText}
              placeholder={t("config:secrets.searchPlaceholder")}
              aria-label={t("config:secrets.searchPlaceholder")}
            />
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("config:secrets.create")}
            </Button>
          </div>
        }
        hasFilters={Boolean(hasSearchText || needle)}
        onResetFilters={resetSearch}
        empty={{
          icon: KeyRoundIcon,
          title: t("config:secrets.empty"),
          description: t("config:secrets.emptyDescription"),
        }}
      />
      {editing ? (
        <LazyDeferredDialog
          load={loadSecretDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            scope,
            projectId,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("config:secrets.deleteTitle")}
          description={t("config:secrets.deleteDescription", { name: deleting.name })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </>
  );
}
