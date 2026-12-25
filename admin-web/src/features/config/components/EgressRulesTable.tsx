import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  NetworkIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { configKeys, egressRulesQuery } from "~/features/config/api";
import { EgressRuleDialog } from "~/features/config/components/EgressRuleDialog";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Rule = components["schemas"]["EgressRule"];
type EgressRulesTableProps = { tenant: string; projectId?: string };

const RULE_ACTIONS: readonly Rule["action"][] = ["allow", "deny"];
const RULE_SOURCES: readonly Rule["source"][] = [
  "manual",
  "request",
  "capability",
  "provider_preset",
];
const TENANT_SCOPE = "__tenant__";

export function EgressRulesTable({ tenant, projectId }: EgressRulesTableProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(egressRulesQuery(tenant, projectId));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState<Rule | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const [actionFilter, setActionFilter] = useState<Rule["action"] | undefined>();
  const [sourceFilter, setSourceFilter] = useState<Rule["source"] | undefined>();
  const [scopeFilter, setScopeFilter] = useState<string | undefined>();
  const remove = useApiMutation({
    mutationFn: (r: Rule) =>
      api.egress.deleteRule({ headers: { "X-OpenGent-Tenant": tenant }, path: { rule: r.id } }),
    invalidate: [configKeys.egress(tenant)],
    success: t("config:egress.ruleDeleted"),
  });
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id?: string) =>
    id ? (projectNameById.get(id) ?? id) : t("config:egress.tenantScope");
  const needle = deferredSearch.trim().toLowerCase();
  const hasFilters = Boolean(needle || actionFilter || sourceFilter || scopeFilter);
  const filteredRules = query.data?.items.filter((r) => {
    if (actionFilter && r.action !== actionFilter) return false;
    if (sourceFilter && r.source !== sourceFilter) return false;
    if (!projectId && scopeFilter) {
      if (scopeFilter === TENANT_SCOPE && r.project_id) return false;
      if (scopeFilter !== TENANT_SCOPE && r.project_id !== scopeFilter) return false;
    }
    if (!needle) return true;
    const hay = [r.domain, r.cidr, r.ports.join(","), r.description, projectName(r.project_id)]
      .filter(Boolean)
      .join(" ")
      .toLowerCase();
    return hay.includes(needle);
  });
  const resetFilters = () => {
    setSearchText("");
    setActionFilter(undefined);
    setSourceFilter(undefined);
    setScopeFilter(undefined);
  };
  const columns: ColumnDef<Rule>[] = [
    {
      id: "target",
      header: t("config:egress.fields.target"),
      cell: ({ row }) => (
        <span className="flex items-center gap-1.5 font-mono">
          {row.original.domain || row.original.cidr}
          {row.original.private ? (
            <TriangleAlertIcon
              className="size-3.5 text-warning-foreground"
              aria-label={t("config:egress.private")}
            />
          ) : null}
        </span>
      ),
    },
    {
      id: "ports",
      header: t("config:egress.fields.ports"),
      cell: ({ row }) => <span className="tabular-nums">{row.original.ports.join(", ")}</span>,
    },
    {
      id: "action",
      header: t("config:egress.fields.action"),
      cell: ({ row }) => (
        <Badge variant={row.original.action === "deny" ? "destructive" : "secondary"}>
          {t(`config:egress.actions.${row.original.action}`)}
        </Badge>
      ),
    },
    {
      id: "scope",
      header: t("config:egress.fields.scope"),
      cell: ({ row }) => projectName(row.original.project_id),
    },
    {
      id: "source",
      header: t("config:egress.fields.source"),
      meta: { label: t("config:egress.fields.source") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {t(`config:egress.sources.${row.original.source}`)}
        </span>
      ),
    },
    {
      id: "expires",
      header: t("config:egress.fields.expires"),
      meta: { label: t("config:egress.fields.expires") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.expires_at
            ? formatDateTime(row.original.expires_at)
            : t("config:egress.permanent")}
        </span>
      ),
    },
    {
      id: "description",
      header: t("config:egress.fields.description"),
      meta: { label: t("config:egress.fields.description") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{row.original.description || "—"}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-20 text-right" },
      cell: ({ row }) =>
        projectId && !row.original.project_id ? null : (
          <Button
            variant="ghost"
            size="sm"
            aria-label={t("config:egress.deleteLabel", {
              target: row.original.domain || row.original.cidr,
            })}
            onClick={() => setDeleting(row.original)}
          >
            {t("common:actions.delete")}
          </Button>
        ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={filteredRules}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("config:egress.addRule")}
            </Button>
            <InputGroup className="w-56">
              <InputGroupInput
                aria-label={t("config:egress.searchRules")}
                placeholder={t("config:egress.searchRules")}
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
            <FilterSelect
              label={t("config:egress.fields.action")}
              allLabel={t("config:egress.allActions")}
              value={actionFilter}
              options={RULE_ACTIONS.map((a) => ({
                value: a,
                label: t(`config:egress.actions.${a}`),
              }))}
              onChange={(v) => setActionFilter(v as Rule["action"] | undefined)}
            />
            <FilterSelect
              label={t("config:egress.fields.source")}
              allLabel={t("config:egress.allSources")}
              value={sourceFilter}
              options={RULE_SOURCES.map((s) => ({
                value: s,
                label: t(`config:egress.sources.${s}`),
              }))}
              onChange={(v) => setSourceFilter(v as Rule["source"] | undefined)}
            />
            {!projectId ? (
              <FilterSelect
                label={t("config:egress.fields.scope")}
                allLabel={t("config:egress.allScopes")}
                value={scopeFilter}
                options={[
                  { value: TENANT_SCOPE, label: t("config:egress.tenantScope") },
                  ...(projects.data ?? []).map((p) => ({ value: p.id, label: p.name })),
                ]}
                onChange={setScopeFilter}
              />
            ) : null}
            {hasFilters ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          hasFilters
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: NetworkIcon,
                title: t("config:egress.noRules"),
                description: t("config:egress.noRulesDescription"),
              }
        }
      />
      {adding ? (
        <EgressRuleDialog tenant={tenant} projectId={projectId} onClose={() => setAdding(false)} />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("config:egress.deleteTitle")}
        description={t("config:egress.deleteDescription", {
          target: deleting?.domain || deleting?.cidr || "",
        })}
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (deleting) await remove.mutateAsync(deleting);
        }}
      />
    </>
  );
}
