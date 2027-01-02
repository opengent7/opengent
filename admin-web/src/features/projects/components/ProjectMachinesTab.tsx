import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { SearchIcon, ServerIcon, SlidersHorizontalIcon, XIcon } from "~/components/icons";
import { memo, useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { machineKeys, targetsQuery } from "~/features/machines/api";
import { useTargetColumns } from "~/features/machines/components/TargetsPage";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useRowWindow } from "~/hooks/useRowWindow";

type Project = components["schemas"]["Project"];
type Target = components["schemas"]["Target"];
type ProjectMachinesTabProps = { tenant: string; project: Project };
type AssignDialogProps = {
  tenant: string;
  project: Project;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

const MAX_ASSIGN_CONCURRENCY = 6;

async function runBoundedSettled<T>(
  items: readonly T[],
  limit: number,
  worker: (item: T) => Promise<unknown>,
): Promise<PromiseSettledResult<unknown>[]> {
  const results = new Array<PromiseSettledResult<unknown>>(items.length);
  let next = 0;
  const runWorker = async () => {
    while (next < items.length) {
      const index = next++;
      try {
        results[index] = { status: "fulfilled", value: await worker(items[index]!) };
      } catch (reason) {
        results[index] = { status: "rejected", reason };
      }
    }
  };
  const workers = Math.min(Math.max(1, limit), items.length);
  await Promise.all(Array.from({ length: workers }, () => runWorker()));
  return results;
}

export function ProjectMachinesTab({ tenant, project }: ProjectMachinesTabProps) {
  const { t } = useTranslation(["projects", "machines"]);
  const admin = useCan("machines.view");
  const query = useQuery(targetsQuery(tenant, project.id));
  const columns = useTargetColumns(tenant, { linkToDetail: admin });
  const [editing, setEditing] = useState(false);
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        defaultHidden={["labels", "sandbox", "created"]}
        toolbar={
          admin ? (
            <Button size="sm" variant="outline" onClick={() => setEditing(true)}>
              <SlidersHorizontalIcon data-icon="inline-start" />
              {t("projects:machines.assign")}
            </Button>
          ) : null
        }
        empty={{
          icon: ServerIcon,
          title: t("projects:machines.empty"),
          description: t("projects:machines.emptyDescription"),
          action: admin ? (
            <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
              <SlidersHorizontalIcon data-icon="inline-start" />
              {t("projects:machines.emptyAction")}
            </Button>
          ) : undefined,
        }}
      />
      {admin ? (
        <AssignDialog tenant={tenant} project={project} open={editing} onOpenChange={setEditing} />
      ) : null}
    </>
  );
}

async function saveProjectMachineAssignments(args: {
  tenant: string;
  projectId: string;
  changed: Target[];
  isChecked: (x: Target) => boolean;
  queryClient: ReturnType<typeof useQueryClient>;
}): Promise<void> {
  try {
    const results = await runBoundedSettled(args.changed, MAX_ASSIGN_CONCURRENCY, (x) => {
      const ids = args.isChecked(x)
        ? [...x.project_ids, args.projectId]
        : x.project_ids.filter((id) => id !== args.projectId);
      return api.targets.setVisibility({
        headers: { "X-OpenGent-Tenant": args.tenant },
        path: { target: x.id },
        body: { mode: "projects", project_ids: ids },
      });
    });
    const failed = results.find((r): r is PromiseRejectedResult => r.status === "rejected");
    if (failed) throw failed.reason;
  } finally {
    const changedIds = new Set(args.changed.map((x) => x.id));
    const detailPrefix = [...machineKeys.targets(args.tenant), "detail"] as const;
    await Promise.all([
      args.queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(args.tenant) }),
      ...(changedIds.size > 0
        ? [
            args.queryClient.invalidateQueries({
              queryKey: [...machineKeys.targets(args.tenant), "detail"],
              predicate: (query) =>
                query.queryKey.length === detailPrefix.length + 1 &&
                typeof query.queryKey[detailPrefix.length] === "string" &&
                changedIds.has(query.queryKey[detailPrefix.length] as string),
            }),
          ]
        : []),
    ]);
  }
}

function AssignDialog({ tenant, project, open, onOpenChange }: AssignDialogProps) {
  if (!open) return null;
  return <AssignDialogOpen tenant={tenant} project={project} onOpenChange={onOpenChange} />;
}

const ASSIGN_ROW_HEIGHT = 40;

type AssignableTargetIndex = {
  assignable: Target[];
  byId: Map<string, Target>;
  initiallyAssigned: Set<string>;
  lowerNames: string[];
  lastNeedle: string;
  lastVisible: Target[];
};

const EMPTY_ASSIGNABLE_INDEX: AssignableTargetIndex = {
  assignable: [],
  byId: new Map(),
  initiallyAssigned: new Set(),
  lowerNames: [],
  lastNeedle: "",
  lastVisible: [],
};

const assignableTargetCache = new WeakMap<readonly Target[], Map<string, AssignableTargetIndex>>();

function getAssignableTargetIndex(
  items: readonly Target[] | undefined,
  projectId: string,
): AssignableTargetIndex {
  if (!items || items.length === 0) return EMPTY_ASSIGNABLE_INDEX;
  let byProject = assignableTargetCache.get(items);
  if (!byProject) {
    byProject = new Map();
    assignableTargetCache.set(items, byProject);
  }
  const cached = byProject.get(projectId);
  if (cached) return cached;
  const assignable: Target[] = [];
  const byId = new Map<string, Target>();
  const initiallyAssigned = new Set<string>();
  const lowerNames: string[] = [];
  for (let i = 0; i < items.length; i++) {
    const x = items[i]!;
    if (x.visibility !== "projects") continue;
    assignable.push(x);
    byId.set(x.id, x);
    lowerNames.push(x.name.toLowerCase());
    if (x.project_ids.includes(projectId)) {
      initiallyAssigned.add(x.id);
    }
  }
  const index: AssignableTargetIndex = {
    assignable,
    byId,
    initiallyAssigned,
    lowerNames,
    lastNeedle: "",
    lastVisible: assignable,
  };
  byProject.set(projectId, index);
  return index;
}

function getVisibleAssignableTargets(index: AssignableTargetIndex, needle: string): Target[] {
  if (!needle) return index.assignable;
  if (index.lastNeedle === needle) return index.lastVisible;
  const matched: Target[] = [];
  for (let i = 0; i < index.assignable.length; i++) {
    if (index.lowerNames[i]!.includes(needle)) {
      matched.push(index.assignable[i]!);
    }
  }
  index.lastNeedle = needle;
  index.lastVisible = matched;
  return matched;
}

const AssignTargetRow = memo(function AssignTargetRow({
  id,
  name,
  checked,
  onlyProject,
  saving,
  virtualized,
  onlyProjectLabel,
  onToggle,
}: {
  id: string;
  name: string;
  checked: boolean;
  onlyProject: boolean;
  saving: boolean;
  virtualized: boolean;
  onlyProjectLabel: string;
  onToggle: (id: string, checked: boolean) => void;
}) {
  return (
    <div className={virtualized ? "flex h-10 items-center" : undefined}>
      <Field orientation="horizontal">
        <Checkbox
          id={`assign-${id}`}
          checked={checked}
          disabled={onlyProject || saving}
          onCheckedChange={(v) => onToggle(id, Boolean(v))}
        />
        <FieldLabel htmlFor={`assign-${id}`} className="min-w-0 font-normal">
          <span className="truncate">{name}</span>
        </FieldLabel>
        {onlyProject ? <FieldDescription>{onlyProjectLabel}</FieldDescription> : null}
      </Field>
    </div>
  );
});

function AssignDialogOpen({ tenant, project, onOpenChange }: Omit<AssignDialogProps, "open">) {
  const { t } = useTranslation(["projects", "common"]);
  const queryClient = useQueryClient();
  const all = useQuery(targetsQuery(tenant));
  const index = getAssignableTargetIndex(all.data?.items, project.id);
  const [overrides, setOverrides] = useState<Record<string, boolean>>({});
  const [prevItems, setPrevItems] = useState(all.data?.items);
  const onlyProject = (x: Target) => x.project_ids.length === 1 && x.project_ids[0] === project.id;
  if (prevItems !== all.data?.items) {
    setPrevItems(all.data?.items);
    if (all.data?.items !== undefined && Object.keys(overrides).length > 0) {
      let pruned = false;
      const next: Record<string, boolean> = {};
      for (const [id, checked] of Object.entries(overrides)) {
        const target = index.byId.get(id);
        if (
          !target ||
          checked === index.initiallyAssigned.has(id) ||
          (!checked && onlyProject(target))
        ) {
          pruned = true;
          continue;
        }
        next[id] = checked;
      }
      if (pruned) setOverrides(next);
    }
  }
  const [search, setSearch] = useState("");
  const deferredSearch = useDeferredValue(search);
  const needle = deferredSearch.trim().toLowerCase();
  const visible = getVisibleAssignableTargets(index, needle);
  const handleToggle = (id: string, checked: boolean) => {
    const baseAssigned = index.initiallyAssigned.has(id);
    setOverrides((prev) => {
      if (checked === baseAssigned) {
        if (!(id in prev)) return prev;
        const rest = { ...prev };
        delete rest[id];
        return rest;
      }
      if (prev[id] === checked) return prev;
      return { ...prev, [id]: checked };
    });
  };
  const isChecked = (x: Target) => overrides[x.id] ?? index.initiallyAssigned.has(x.id);
  const changed: Target[] = [];
  for (const [id, checked] of Object.entries(overrides)) {
    const target = index.byId.get(id);
    if (
      !target ||
      checked === index.initiallyAssigned.has(id) ||
      (!checked && onlyProject(target))
    ) {
      continue;
    }
    changed.push(target);
  }
  const save = useApiMutation({
    mutationFn: () =>
      saveProjectMachineAssignments({
        tenant,
        projectId: project.id,
        changed,
        isChecked,
        queryClient,
      }),
    success: t("projects:machines.saved"),
    onSuccess: () => onOpenChange(false),
    toastError: false,
  });
  const guard = useDirtyGuard({
    dirty: changed.length > 0,
    blocked: save.isPending,
    onClose: () => onOpenChange(false),
  });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("projects:machines.assign")}</DialogTitle>
          <DialogDescription>{t("projects:machines.assignDescription")}</DialogDescription>
        </DialogHeader>
        {save.error ? <ErrorAlert error={save.error} /> : null}
        <AssignDialogBody
          isPending={all.isPending}
          isError={all.isError}
          error={all.error}
          onRetry={() => void all.refetch()}
          assignableCount={index.assignable.length}
          visible={visible}
          search={search}
          onSearchChange={setSearch}
          isChecked={isChecked}
          onlyProject={onlyProject}
          saving={save.isPending}
          onToggle={handleToggle}
        />
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={changed.length === 0 || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}

function AssignDialogBody({
  isPending,
  isError,
  error,
  onRetry,
  assignableCount,
  visible,
  search,
  onSearchChange,
  isChecked,
  onlyProject,
  saving,
  onToggle,
}: {
  isPending: boolean;
  isError: boolean;
  error: unknown;
  onRetry: () => void;
  assignableCount: number;
  visible: Target[];
  search: string;
  onSearchChange: (next: string) => void;
  isChecked: (x: Target) => boolean;
  onlyProject: (x: Target) => boolean;
  saving: boolean;
  onToggle: (id: string, checked: boolean) => void;
}) {
  const { t } = useTranslation(["projects", "common"]);
  const {
    range: rows,
    ref: scroller,
    enabled: virtualized,
    scrollToRow,
  } = useRowWindow<HTMLDivElement>(
    isPending || isError ? 0 : visible.length,
    ASSIGN_ROW_HEIGHT,
    288,
    40,
  );
  const rendered = visible.slice(rows.startIndex, rows.endIndex);
  const changeSearch = (next: string) => {
    scrollToRow(0);
    onSearchChange(next);
  };
  return (
    <>
      {!isPending && !isError && assignableCount > 1 ? (
        <InputGroup className="h-8">
          <InputGroupInput
            placeholder={t("common:search.placeholderGeneric")}
            aria-label={t("common:search.placeholderGeneric")}
            disabled={saving}
            value={search}
            onChange={(e) => changeSearch(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") e.preventDefault();
            }}
          />
          <InputGroupAddon>
            <SearchIcon />
          </InputGroupAddon>
          {search ? (
            <InputGroupAddon align="inline-end">
              <InputGroupButton
                size="icon-xs"
                aria-label={t("common:actions.clear")}
                onClick={() => changeSearch("")}
              >
                <XIcon />
              </InputGroupButton>
            </InputGroupAddon>
          ) : null}
        </InputGroup>
      ) : null}
      <div ref={scroller} className="max-h-72 overflow-y-auto">
        {isPending ? (
          <Skeleton className="h-24" />
        ) : isError ? (
          <ErrorAlert error={error} onRetry={onRetry} />
        ) : assignableCount === 0 ? (
          <FieldDescription>{t("projects:machines.noAssignable")}</FieldDescription>
        ) : visible.length === 0 ? (
          <FieldDescription>{t("common:table.noMatch")}</FieldDescription>
        ) : (
          <div
            className={virtualized ? "flex flex-col" : "flex flex-col gap-2"}
            style={
              virtualized
                ? { paddingTop: rows.topSpacer, paddingBottom: rows.bottomSpacer }
                : undefined
            }
          >
            {rendered.map((x) => (
              <AssignTargetRow
                key={x.id}
                id={x.id}
                name={x.name}
                checked={isChecked(x)}
                onlyProject={onlyProject(x)}
                saving={saving}
                virtualized={virtualized}
                onlyProjectLabel={t("projects:machines.onlyProject")}
                onToggle={onToggle}
              />
            ))}
          </div>
        )}
      </div>
    </>
  );
}
