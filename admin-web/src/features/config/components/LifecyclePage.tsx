import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { PlusIcon, TimerResetIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  configKeys,
  effectivePolicyQuery,
  firstTenantProjectQuery,
  instanceClassesQuery,
  lifecyclePoliciesQuery,
} from "~/features/config/api";
import { LifecycleForm } from "~/features/config/components/LifecycleForm";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  formatLifecycleValue,
  LIFECYCLE_FIELDS,
  type LifecycleSettings,
  PLATFORM_LIFECYCLE_DEFAULTS,
} from "~/features/config/lifecycle";
import { normalizeTarget, targetsQuery } from "~/features/machines/api";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Policy = components["schemas"]["LifecyclePolicy"];
type Level = "project" | "target" | "instance_class";
const LEVELS: Level[] = ["project", "target", "instance_class"];
type TenantScopedProps = { tenant: string };

export function LifecyclePage({ tenant }: TenantScopedProps) {
  const { t } = useTranslation(["config", "nav"]);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.lifecycle")} />
      <TenantPolicyCard tenant={tenant} />
      <OverridesCard tenant={tenant} />
      <EffectiveCard tenant={tenant} />
    </div>
  );
}

type ScopeOption = { value: string; label: string };
type ClassScopeOption = ScopeOption & { key: string };
type ScopeIndex<T extends ScopeOption> = {
  options: T[];
  byId: Map<string, string>;
};

const EMPTY_SCOPE_INDEX: ScopeIndex<ScopeOption> = { options: [], byId: new Map() };
const EMPTY_CLASS_INDEX: ScopeIndex<ClassScopeOption> = { options: [], byId: new Map() };

const scopeIndexCache = new WeakMap<
  readonly { id: string; name: string }[],
  ScopeIndex<ScopeOption>
>();
const classIndexCache = new WeakMap<
  readonly { id: string; name: string; key: string }[],
  ScopeIndex<ClassScopeOption>
>();

function getScopeIndex(
  list: readonly { id: string; name: string }[] | undefined,
): ScopeIndex<ScopeOption> {
  if (!list || list.length === 0) return EMPTY_SCOPE_INDEX;
  let cached = scopeIndexCache.get(list);
  if (!cached) {
    const options: ScopeOption[] = [];
    const byId = new Map<string, string>();
    for (const item of list) {
      options.push({ value: item.id, label: item.name });
      byId.set(item.id, item.name);
    }
    cached = { options, byId };
    scopeIndexCache.set(list, cached);
  }
  return cached;
}

function getClassScopeIndex(
  list: readonly { id: string; name: string; key: string }[] | undefined,
): ScopeIndex<ClassScopeOption> {
  if (!list || list.length === 0) return EMPTY_CLASS_INDEX;
  let cached = classIndexCache.get(list);
  if (!cached) {
    const options: ClassScopeOption[] = [];
    const byId = new Map<string, string>();
    for (const item of list) {
      options.push({ value: item.id, label: item.name, key: item.key });
      byId.set(item.id, item.name);
    }
    cached = { options, byId };
    classIndexCache.set(list, cached);
  }
  return cached;
}

function selectNormalizedTargets<T extends { items: components["schemas"]["Target"][] }>(data: T) {
  return { ...data, items: data.items.map(normalizeTarget) };
}

function useScopeNames(tenant: string, enableProjects = true) {
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: enableProjects });
  const targets = useQuery({ ...targetsQuery(tenant), select: selectNormalizedTargets });
  const classes = useQuery(instanceClassesQuery(tenant));
  const projectIndex = getScopeIndex(projects.data);
  const targetIndex = getScopeIndex(targets.data?.items);
  const classIndex = getClassScopeIndex(classes.data?.items);
  return {
    projects: projectIndex.options,
    targets: targetIndex.options,
    classes: classIndex.options,
    projectById: projectIndex.byId,
    targetById: targetIndex.byId,
    classById: classIndex.byId,
    projectsLoading: projects.isFetching,
  };
}

function TenantPolicyCard({ tenant }: TenantScopedProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["config", "common"]);
  const access = useCurrentAccess()!;
  const query = useQuery(lifecyclePoliciesQuery(tenant));
  const saved = query.data?.items.find((p) => p.level === "tenant");
  const [draft, setDraft] = useState<{ settings: LifecycleSettings; valid: boolean } | null>(null);
  const save = useApiMutation({
    mutationFn: (s: LifecycleSettings) =>
      api.lifecyclePolicies.set({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { level: "tenant", scope_id: access.tenant.id },
        body: s,
      }),
    invalidate: [configKeys.lifecycle(tenant)],
    success: t("config:lifecycle.saved"),
    onSuccess: () => setDraft(null),
  });
  const value = draft?.settings ?? saved?.settings ?? {};
  const firstProject = useQuery(firstTenantProjectQuery(tenant)).data?.id;
  const effective = useQuery({
    ...effectivePolicyQuery(tenant, { project_id: firstProject ?? "" }),
    enabled: Boolean(firstProject),
  });
  const platformFromEffective = effective.data
    ? Object.fromEntries(
        Object.entries(effective.data.values).filter(
          ([k]) => effective.data.sources[k] === "platform",
        ),
      )
    : undefined;
  const platform = { ...PLATFORM_LIFECYCLE_DEFAULTS, ...platformFromEffective };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:lifecycle.tenantTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <Skeleton className="h-40" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : (
          <LifecycleForm
            key={saved?.updated_at ?? "none"}
            idPrefix="lc-tenant"
            value={value}
            inherited={platform}
            onChange={(settings, valid) => setDraft({ settings, valid })}
          />
        )}
      </CardContent>
      <CardFooter className="justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {saved?.updated_at
            ? t("config:lifecycle.updatedAt", { when: formatDateTime(saved.updated_at) })
            : null}
        </span>
        <Button
          disabled={!draft || !draft.valid || save.isPending}
          onClick={() => draft && save.mutate(draft.settings)}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}

function OverridesCard({ tenant }: TenantScopedProps) {
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(lifecyclePoliciesQuery(tenant));
  const [editing, setEditing] = useState<Policy | "new" | null>(null);
  const [deleting, setDeleting] = useState<Policy | null>(null);
  const rows = query.data?.items.filter((p) => LEVELS.includes(p.level as Level));
  const hasProjectOverrides = Boolean(rows?.some((p) => p.level === "project"));
  const names = useScopeNames(tenant, hasProjectOverrides || editing !== null);
  const remove = useApiMutation({
    mutationFn: (p: Policy) =>
      api.lifecyclePolicies.delete({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { level: p.level, scope_id: p.scope_id },
      }),
    invalidate: [configKeys.lifecycle(tenant)],
    success: t("config:lifecycle.removed"),
  });
  const scopeName = (p: Policy) => {
    const byId =
      p.level === "project"
        ? names.projectById
        : p.level === "target"
          ? names.targetById
          : names.classById;
    return byId.get(p.scope_id) ?? p.scope_id;
  };
  const tenantSettings = query.data?.items.find((p) => p.level === "tenant")?.settings;
  const columns: ColumnDef<Policy>[] = [
    {
      id: "level",
      header: t("config:lifecycle.level"),
      cell: ({ row }) => (
        <Badge variant="secondary">{t(`config:lifecycle.levels.${row.original.level}`)}</Badge>
      ),
    },
    {
      id: "scope",
      header: t("config:lifecycle.scope"),
      cell: ({ row }) => <span className="font-medium">{scopeName(row.original)}</span>,
    },
    {
      id: "fields",
      header: t("config:lifecycle.overrides"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {Object.keys(row.original.settings).map((k) => (
            <Badge key={k} variant="outline">
              {t(`config:lifecycle.fields.${k}` as never)}
            </Badge>
          ))}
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
          <Button variant="ghost" size="sm" onClick={() => setDeleting(row.original)}>
            {t("common:actions.delete")}
          </Button>
        </div>
      ),
    },
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:lifecycle.overridesTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={rows}
          isPending={query.isPending}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(p) => `${p.level}/${p.scope_id}`}
          toolbar={
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("config:lifecycle.addOverride")}
            </Button>
          }
          empty={{ icon: TimerResetIcon, title: t("config:lifecycle.noOverrides") }}
        />
      </CardContent>
      {editing ? (
        <OverrideDialog
          tenant={tenant}
          initial={editing === "new" ? null : editing}
          tenantSettings={tenantSettings}
          names={names}
          onClose={() => setEditing(null)}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("config:lifecycle.removeTitle")}
          description={t("config:lifecycle.removeDescription", {
            scope: scopeName(deleting),
          })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </Card>
  );
}

type Names = ReturnType<typeof useScopeNames>;
type OverrideDialogProps = {
  tenant: string;
  initial: Policy | null;
  tenantSettings?: LifecycleSettings;
  names: Names;
  onClose: () => void;
};

function OverrideDialog({ tenant, initial, tenantSettings, names, onClose }: OverrideDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const [level, setLevel] = useState<Level>((initial?.level as Level) ?? "project");
  const [scope, setScope] = useState<string | undefined>(initial?.scope_id);
  const [draft, setDraft] = useState<{ settings: LifecycleSettings; valid: boolean }>({
    settings: initial?.settings ?? {},
    valid: true,
  });
  const save = useApiMutation({
    mutationFn: () =>
      api.lifecyclePolicies.set({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { level, scope_id: scope! },
        body: draft.settings,
      }),
    invalidate: [configKeys.lifecycle(tenant)],
    success: t("config:lifecycle.saved"),
    onSuccess: onClose,
    toastError: false,
  });
  const options =
    level === "project" ? names.projects : level === "target" ? names.targets : names.classes;
  const empty = Object.keys(draft.settings).length === 0;
  const dirty =
    level !== ((initial?.level as Level) ?? "project") ||
    scope !== initial?.scope_id ||
    JSON.stringify(draft.settings) !== JSON.stringify(initial?.settings ?? {});
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {initial ? t("config:lifecycle.editOverride") : t("config:lifecycle.addOverride")}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[60vh] overflow-y-auto">
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <div className="grid grid-cols-2 gap-3">
              <Field>
                <FieldLabel>{t("config:lifecycle.level")}</FieldLabel>
                <OptionSelect
                  label={t("config:lifecycle.level")}
                  disabled={Boolean(initial)}
                  value={level}
                  options={LEVELS.map((l) => ({
                    value: l,
                    label: t(`config:lifecycle.levels.${l}`),
                  }))}
                  onChange={(v) => {
                    setLevel(v as Level);
                    setScope(undefined);
                  }}
                />
              </Field>
              <Field>
                <FieldLabel>{t("config:lifecycle.scope")}</FieldLabel>
                <OptionSelect
                  label={t("config:lifecycle.scope")}
                  disabled={Boolean(initial)}
                  value={scope}
                  placeholder={t("config:lifecycle.pickScope")}
                  options={options}
                  onChange={setScope}
                />
              </Field>
            </div>
            <LifecycleForm
              idPrefix="lc-override"
              value={draft.settings}
              inherited={{ ...PLATFORM_LIFECYCLE_DEFAULTS, ...tenantSettings }}
              onChange={(settings, valid) => setDraft({ settings, valid })}
            />
            {empty ? (
              <p className="text-xs text-muted-foreground">
                {initial
                  ? t("config:lifecycle.overrideEmptyHint")
                  : t("config:lifecycle.overrideCreateEmptyHint")}
              </p>
            ) : null}
          </FieldGroup>
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!scope || !draft.valid || empty || save.isPending}
            onClick={() => save.mutate()}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}

function EffectiveCard({ tenant }: TenantScopedProps) {
  const { t } = useTranslation(["config", "common"]);
  const [projectPickerOpen, setProjectPickerOpen] = useState(false);
  const firstProject = useQuery(firstTenantProjectQuery(tenant));
  const names = useScopeNames(tenant, projectPickerOpen);
  const [project, setProject] = useState<string | undefined>();
  const [target, setTarget] = useState<string | undefined>();
  const [cls, setCls] = useState<string | undefined>();
  const chosen = project ?? names.projects[0]?.value ?? firstProject.data?.id;
  const projectOptions =
    names.projects.length > 0
      ? names.projects
      : firstProject.data
        ? [{ value: firstProject.data.id, label: firstProject.data.name }]
        : [];
  const query = useQuery({
    ...effectivePolicyQuery(tenant, {
      project_id: chosen ?? "",
      target_id: target,
      instance_class: cls,
    }),
    enabled: Boolean(chosen),
  });
  const none = { value: "", label: t("config:lifecycle.any") };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:lifecycle.effectiveTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="grid gap-3 sm:grid-cols-3">
          <Field>
            <FieldLabel>{t("config:lifecycle.levels.project")}</FieldLabel>
            <OptionSelect
              label={t("config:lifecycle.levels.project")}
              value={chosen}
              options={projectOptions}
              onChange={setProject}
              onOpenChange={(open) => {
                if (open) setProjectPickerOpen(true);
              }}
              loading={projectPickerOpen && names.projectsLoading}
            />
          </Field>
          <Field>
            <FieldLabel>{t("config:lifecycle.levels.target")}</FieldLabel>
            <OptionSelect
              label={t("config:lifecycle.levels.target")}
              value={target ?? ""}
              options={[none, ...names.targets]}
              onChange={(v) => setTarget(v || undefined)}
            />
          </Field>
          <Field>
            <FieldLabel>{t("config:lifecycle.levels.instance_class")}</FieldLabel>
            <OptionSelect
              label={t("config:lifecycle.levels.instance_class")}
              value={cls ?? ""}
              options={[none, ...names.classes.map((c) => ({ value: c.key, label: c.label }))]}
              onChange={(v) => setCls(v || undefined)}
            />
          </Field>
        </div>
        {!chosen ? (
          <p className="text-xs text-muted-foreground">{t("config:lifecycle.noProjects")}</p>
        ) : query.isPending ? (
          <Skeleton className="h-40" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : (
          <div className="overflow-hidden">
            <Table aria-label={t("config:lifecycle.effectiveTitle")}>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("config:lifecycle.field")}</TableHead>
                  <TableHead>{t("config:lifecycle.value")}</TableHead>
                  <TableHead>{t("config:lifecycle.source")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {LIFECYCLE_FIELDS.map((f) => {
                  const v = query.data.values[f.key];
                  return (
                    <TableRow key={f.key}>
                      <TableCell>{t(`config:lifecycle.fields.${f.key}`)}</TableCell>
                      <TableCell className="tabular-nums">
                        {formatLifecycleValue(f.key, v, (labelKey) =>
                          t(`config:lifecycle.${labelKey}`),
                        )}
                      </TableCell>
                      <TableCell>
                        <Badge variant="outline">
                          {t(
                            `config:lifecycle.levels.${query.data.sources[f.key] ?? "platform"}` as never,
                          )}
                        </Badge>
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  );
}
