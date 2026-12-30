import { useQuery } from "@tanstack/react-query";
import { memo, useDeferredValue, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchIcon, XIcon } from "~/components/icons";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { tenantProjectsQuery } from "~/features/tenants/api";

export type Visibility = { mode: "tenant" | "projects"; project_ids: string[] };

const PAGE_SIZE = 60;

type ProjectItem = {
  id: string;
  name: string;
  slug?: string;
  status?: string;
};

type VisibilityProjectIndex = {
  active: ProjectItem[];
  activeById: Map<string, number>;
  inactiveById: Map<string, ProjectItem>;
  activeHaystacks?: string[];
};

const visibilityProjectIndexCache = new WeakMap<readonly ProjectItem[], VisibilityProjectIndex>();
const EMPTY_PROJECT_INDEX: VisibilityProjectIndex = {
  active: [],
  activeById: new Map(),
  inactiveById: new Map(),
  activeHaystacks: [],
};

function getVisibilityProjectIndex(
  raw: readonly ProjectItem[] | undefined,
): VisibilityProjectIndex {
  if (!raw || raw.length === 0) return EMPTY_PROJECT_INDEX;
  const cached = visibilityProjectIndexCache.get(raw);
  if (cached) return cached;
  const active: ProjectItem[] = [];
  const activeById = new Map<string, number>();
  const inactiveById = new Map<string, ProjectItem>();
  for (const project of raw) {
    if (project.status === "active") {
      activeById.set(project.id, active.length);
      active.push(project);
    } else {
      inactiveById.set(project.id, project);
    }
  }
  const index: VisibilityProjectIndex = { active, activeById, inactiveById };
  visibilityProjectIndexCache.set(raw, index);
  return index;
}

function getActiveHaystacks(index: VisibilityProjectIndex): string[] {
  if (index.activeHaystacks) return index.activeHaystacks;
  const haystacks = new Array<string>(index.active.length);
  for (let i = 0; i < index.active.length; i++) {
    const p = index.active[i]!;
    haystacks[i] = `${p.name}\u0000${p.slug ?? ""}\u0000${p.id}`.toLowerCase();
  }
  index.activeHaystacks = haystacks;
  return haystacks;
}

function matchesProjectNeedle(project: ProjectItem, needle: string): boolean {
  return (
    project.name.toLowerCase().includes(needle) ||
    (project.slug ? project.slug.toLowerCase().includes(needle) : false) ||
    project.id.toLowerCase().includes(needle)
  );
}

function collectExtraSelected(
  index: VisibilityProjectIndex,
  selectedSet: ReadonlySet<string>,
): ProjectItem[] {
  if (selectedSet.size === 0) return [];
  const extra: ProjectItem[] = [];
  for (const id of selectedSet) {
    if (index.activeById.has(id)) continue;
    const inactive = index.inactiveById.get(id);
    extra.push(inactive ?? { id, name: id });
  }
  return extra;
}

function buildVisibleProjects(
  index: VisibilityProjectIndex,
  extraSelected: readonly ProjectItem[],
  selectedSet: ReadonlySet<string>,
  needle: string,
  limit: number,
): { items: ProjectItem[]; total: number } {
  if (!needle) {
    const total = extraSelected.length + index.active.length;
    if (total === 0) return { items: [], total: 0 };
    if (total <= limit) {
      return {
        items: extraSelected.length > 0 ? [...extraSelected, ...index.active] : index.active,
        total,
      };
    }

    const fromExtra = extraSelected.length > limit ? extraSelected.slice(0, limit) : extraSelected;
    const activeBudget = limit - fromExtra.length;
    if (activeBudget === 0) {
      return { items: [...fromExtra], total };
    }

    const baseActive = index.active.slice(0, activeBudget);
    const activeSelectedCount = selectedSet.size - extraSelected.length;
    if (activeSelectedCount <= 0) {
      return {
        items: fromExtra.length > 0 ? [...fromExtra, ...baseActive] : baseActive,
        total,
      };
    }

    let selectedInBase = 0;
    for (const p of baseActive) {
      if (selectedSet.has(p.id)) selectedInBase++;
    }

    const overflowBudget = activeBudget - selectedInBase;
    const overflowEntries: Array<{ idx: number; item: ProjectItem }> = [];
    if (overflowBudget > 0 && selectedInBase < activeSelectedCount) {
      for (const id of selectedSet) {
        const idx = index.activeById.get(id);
        if (idx !== undefined && idx >= activeBudget) {
          overflowEntries.push({ idx, item: index.active[idx]! });
          if (overflowEntries.length >= overflowBudget) break;
        }
      }
      overflowEntries.sort((a, b) => a.idx - b.idx);
    }

    if (overflowEntries.length === 0) {
      return {
        items: fromExtra.length > 0 ? [...fromExtra, ...baseActive] : baseActive,
        total,
      };
    }

    const unselectedBudget = Math.max(0, activeBudget - selectedInBase - overflowEntries.length);
    const keptBase: ProjectItem[] = [];
    let unselectedKept = 0;
    for (const p of baseActive) {
      if (selectedSet.has(p.id)) {
        keptBase.push(p);
      } else if (unselectedKept < unselectedBudget) {
        keptBase.push(p);
        unselectedKept++;
      }
    }

    const items: ProjectItem[] = [...fromExtra];
    for (const entry of overflowEntries) items.push(entry.item);
    for (const p of keptBase) items.push(p);
    return { items, total };
  }

  let total = 0;
  const base: ProjectItem[] = [];
  let selectedInBase = 0;
  const overflow: ProjectItem[] = [];

  for (const p of extraSelected) {
    if (!matchesProjectNeedle(p, needle)) continue;
    total++;
    if (base.length < limit) {
      base.push(p);
      selectedInBase++;
    } else if (overflow.length < limit - selectedInBase) {
      overflow.push(p);
    }
  }

  const haystacks = getActiveHaystacks(index);
  for (let i = 0; i < index.active.length; i++) {
    if (!haystacks[i]!.includes(needle)) continue;
    const p = index.active[i]!;
    const isSel = selectedSet.has(p.id);
    total++;
    if (base.length < limit) {
      base.push(p);
      if (isSel) selectedInBase++;
    } else if (isSel && overflow.length < limit - selectedInBase) {
      overflow.push(p);
    }
  }

  if (overflow.length === 0) {
    return { items: base, total };
  }

  const unselectedBudget = Math.max(0, limit - selectedInBase - overflow.length);
  const items: ProjectItem[] = [...overflow];
  let unselectedKept = 0;
  for (const p of base) {
    if (selectedSet.has(p.id)) {
      items.push(p);
    } else if (unselectedKept < unselectedBudget) {
      items.push(p);
      unselectedKept++;
    }
  }
  return { items, total };
}

const VisibilityProjectRow = memo(function VisibilityProjectRow({
  id,
  name,
  checked,
  disabled,
  onToggle,
}: {
  id: string;
  name: string;
  checked: boolean;
  disabled?: boolean;
  onToggle: (id: string, checked: boolean) => void;
}) {
  return (
    <Field orientation="horizontal">
      <Checkbox
        id={`vis-${id}`}
        disabled={disabled}
        checked={checked}
        onCheckedChange={(next) => onToggle(id, Boolean(next))}
      />
      <FieldLabel htmlFor={`vis-${id}`} className="min-w-0 font-normal">
        <span className="truncate">{name}</span>
      </FieldLabel>
    </Field>
  );
});

type VisibilityEditorProps = {
  tenant: string;
  value: Visibility;
  disabled?: boolean;
  onChange: (v: Visibility) => void;
};

export function VisibilityEditor({ tenant, value, disabled, onChange }: VisibilityEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [query, setQuery] = useState("");
  const deferredQuery = useDeferredValue(query);
  const limitKey = `${tenant}\u0000${deferredQuery}`;
  const [limitState, setLimitState] = useState({ key: limitKey, limit: PAGE_SIZE });
  const visibleLimit = limitState.key === limitKey ? limitState.limit : PAGE_SIZE;

  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: Boolean(tenant) && (value.mode === "projects" || value.project_ids.length > 0),
  });

  const selectedIds: ReadonlySet<string> = new Set(value.project_ids);
  const latestRef = useRef({ value, selectedIds, onChange });
  useLayoutEffect(() => {
    latestRef.current = { value, selectedIds, onChange };
  });
  const [handleToggle] = useState(() => (projectId: string, checked: boolean) => {
    const { value: cur, selectedIds: curSet, onChange: emit } = latestRef.current;
    if (checked) {
      if (!curSet.has(projectId)) {
        emit({ ...cur, project_ids: [...cur.project_ids, projectId] });
      }
    } else {
      emit({
        ...cur,
        project_ids: cur.project_ids.filter((x) => x !== projectId),
      });
    }
  });
  const showProjects = value.mode === "projects" && projects.isSuccess;
  const dataIndex = showProjects ? getVisibilityProjectIndex(projects.data) : EMPTY_PROJECT_INDEX;
  const extraSelected = showProjects ? collectExtraSelected(dataIndex, selectedIds) : [];
  const totalOptions = dataIndex.active.length + extraSelected.length;
  const needle = deferredQuery.trim().toLowerCase();
  const visible = showProjects
    ? buildVisibleProjects(dataIndex, extraSelected, selectedIds, needle, visibleLimit)
    : { items: [], total: 0 };

  return (
    <div className="flex flex-col gap-3">
      <ToggleGroup
        variant="outline"
        aria-label={t("visibility.label")}
        disabled={disabled}
        value={[value.mode]}
        onValueChange={(v) => {
          const mode = v[0] as Visibility["mode"] | undefined;
          if (mode) onChange({ ...value, mode });
        }}
      >
        <ToggleGroupItem value="tenant">{t("visibility.tenant")}</ToggleGroupItem>
        <ToggleGroupItem value="projects">{t("visibility.projects")}</ToggleGroupItem>
      </ToggleGroup>
      <FieldDescription>{t(`visibility.${value.mode}Help`)}</FieldDescription>
      {value.mode === "projects" && projects.isPending ? <Skeleton className="h-16" /> : null}
      {value.mode === "projects" && projects.isError ? <ErrorAlert error={projects.error} /> : null}
      {showProjects ? (
        <div className="flex flex-col gap-2">
          {totalOptions > 1 || query.length > 0 ? (
            <InputGroup className="h-8">
              <InputGroupInput
                placeholder={t("common:search.placeholderGeneric")}
                aria-label={t("common:errors.fields.project_ids")}
                disabled={disabled}
                value={query}
                onChange={(e) => {
                  const next = e.target.value;
                  setQuery(next);
                  setLimitState({ key: `${tenant}\u0000${next}`, limit: PAGE_SIZE });
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter") e.preventDefault();
                }}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {query ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    disabled={disabled}
                    aria-label={t("common:actions.clear")}
                    onClick={() => {
                      setQuery("");
                      setLimitState({ key: `${tenant}\u0000`, limit: PAGE_SIZE });
                    }}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
          ) : null}
          <div className="flex max-h-48 flex-col gap-2 overflow-y-auto">
            {totalOptions === 0 ? (
              <FieldDescription>{t("visibility.noProjects")}</FieldDescription>
            ) : visible.total === 0 ? (
              <FieldDescription>{t("common:table.noMatch")}</FieldDescription>
            ) : (
              visible.items.map((p) => (
                <VisibilityProjectRow
                  key={p.id}
                  id={p.id}
                  name={p.name}
                  checked={selectedIds.has(p.id)}
                  disabled={disabled}
                  onToggle={handleToggle}
                />
              ))
            )}
          </div>
          {visible.total > visible.items.length ? (
            <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
              <span className="tabular-nums">
                {t("common:table.showingOf", {
                  shown: visible.items.length,
                  total: visible.total,
                })}
              </span>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                disabled={disabled}
                onClick={() => setLimitState({ key: limitKey, limit: visibleLimit + PAGE_SIZE })}
              >
                {t("common:actions.showMore")}
              </Button>
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
