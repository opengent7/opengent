import { useQuery } from "@tanstack/react-query";
import { memo, useDeferredValue, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchIcon, XIcon } from "~/components/icons";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { tenantProjectsQuery } from "~/features/tenants/api";

const PAGE_SIZE = 60;

type ProjectItem = {
  id: string;
  name: string;
  slug?: string;
  status?: string;
};

type ProjectDataIndex = {
  active: ProjectItem[];
  activeById: Map<string, number>;
  inactiveById: Map<string, ProjectItem>;
  activeHaystacks?: string[];
};

const projectDataIndexCache = new WeakMap<readonly ProjectItem[], ProjectDataIndex>();
const EMPTY_PROJECT_INDEX: ProjectDataIndex = {
  active: [],
  activeById: new Map(),
  inactiveById: new Map(),
  activeHaystacks: [],
};

function getProjectDataIndex(raw: readonly ProjectItem[] | undefined): ProjectDataIndex {
  if (!raw || raw.length === 0) return EMPTY_PROJECT_INDEX;
  const cached = projectDataIndexCache.get(raw);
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
  const index: ProjectDataIndex = { active, activeById, inactiveById };
  projectDataIndexCache.set(raw, index);
  return index;
}

function getActiveHaystacks(index: ProjectDataIndex): string[] {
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
  index: ProjectDataIndex,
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
  index: ProjectDataIndex,
  extraSelected: readonly ProjectItem[],
  selectedSet: ReadonlySet<string>,
  needle: string,
  limit: number,
): { items: ProjectItem[]; total: number; matchedSelectedCount: number } {
  if (!needle) {
    const total = extraSelected.length + index.active.length;
    const matchedSelectedCount = selectedSet.size;
    if (total === 0) {
      return { items: [], total: 0, matchedSelectedCount: 0 };
    }
    if (total <= limit) {
      return {
        items: extraSelected.length > 0 ? [...extraSelected, ...index.active] : index.active,
        total,
        matchedSelectedCount,
      };
    }

    const fromExtra = extraSelected.length > limit ? extraSelected.slice(0, limit) : extraSelected;
    const activeBudget = limit - fromExtra.length;
    if (activeBudget === 0) {
      return { items: [...fromExtra], total, matchedSelectedCount };
    }

    const baseActive = index.active.slice(0, activeBudget);
    const activeSelectedCount = selectedSet.size - extraSelected.length;
    if (activeSelectedCount <= 0) {
      return {
        items: fromExtra.length > 0 ? [...fromExtra, ...baseActive] : baseActive,
        total,
        matchedSelectedCount,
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
        matchedSelectedCount,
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
    return { items, total, matchedSelectedCount };
  }

  let total = 0;
  let matchedSelectedCount = 0;
  const base: ProjectItem[] = [];
  let selectedInBase = 0;
  const overflow: ProjectItem[] = [];

  for (const p of extraSelected) {
    if (!matchesProjectNeedle(p, needle)) continue;
    total++;
    matchedSelectedCount++;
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
    if (isSel) matchedSelectedCount++;
    if (base.length < limit) {
      base.push(p);
      if (isSel) selectedInBase++;
    } else if (isSel && overflow.length < limit - selectedInBase) {
      overflow.push(p);
    }
  }

  if (overflow.length === 0) {
    return { items: base, total, matchedSelectedCount };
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
  return { items, total, matchedSelectedCount };
}

function collectMatchingIds(
  index: ProjectDataIndex,
  extraSelected: readonly ProjectItem[],
  needle: string,
): string[] {
  const ids: string[] = [];
  if (!needle) {
    for (const p of extraSelected) ids.push(p.id);
    for (const p of index.active) ids.push(p.id);
    return ids;
  }
  for (const p of extraSelected) {
    if (matchesProjectNeedle(p, needle)) ids.push(p.id);
  }
  const haystacks = getActiveHaystacks(index);
  for (let i = 0; i < index.active.length; i++) {
    if (haystacks[i]!.includes(needle)) {
      ids.push(index.active[i]!.id);
    }
  }
  return ids;
}

const ScopeProjectRow = memo(function ScopeProjectRow({
  id,
  idPrefix,
  name,
  checked,
  disabled,
  invalid,
  onToggle,
}: {
  id: string;
  idPrefix: string;
  name: string;
  checked: boolean;
  disabled?: boolean;
  invalid: boolean;
  onToggle: (id: string, checked: boolean) => void;
}) {
  return (
    <Field orientation="horizontal" className="min-h-7">
      <Checkbox
        id={`${idPrefix}-${id}`}
        disabled={disabled}
        checked={checked}
        aria-invalid={invalid || undefined}
        onCheckedChange={(next) => onToggle(id, Boolean(next))}
      />
      <FieldLabel htmlFor={`${idPrefix}-${id}`} className="min-w-0 font-normal">
        <span className="truncate">{name}</span>
      </FieldLabel>
    </Field>
  );
});

type ProjectScopePickerProps = {
  tenant: string;
  value: string[];
  onChange: (ids: string[]) => void;
  onValidChange?: (valid: boolean) => void;
  disabled?: boolean;
  idPrefix: string;
  label: string;
};

export function ProjectScopePicker({
  tenant,
  value,
  onChange,
  onValidChange,
  disabled,
  idPrefix,
  label,
}: ProjectScopePickerProps) {
  const { t } = useTranslation(["projects", "common"]);
  const [selectedMode, setSelectedMode] = useState(value.length > 0);
  const selected = selectedMode || value.length > 0;
  const [query, setQuery] = useState("");
  const deferredQuery = useDeferredValue(query);
  const limitKey = `${tenant}\u0000${deferredQuery}`;
  const [limitState, setLimitState] = useState({ key: limitKey, limit: PAGE_SIZE });
  const visibleLimit = limitState.key === limitKey ? limitState.limit : PAGE_SIZE;

  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: Boolean(tenant) && selected,
  });

  const invalid = selected && value.length === 0;
  useEffect(() => {
    onValidChange?.(!invalid);
  }, [invalid, onValidChange]);
  useEffect(() => {
    return () => {
      onValidChange?.(true);
    };
  }, [onValidChange]);

  const selectedSet: ReadonlySet<string> = new Set(value);
  const latestRef = useRef({ value, selectedSet, onChange });
  useLayoutEffect(() => {
    latestRef.current = { value, selectedSet, onChange };
  });
  const [handleToggle] = useState(() => (projectId: string, checked: boolean) => {
    const { value: cur, selectedSet: curSet, onChange: emit } = latestRef.current;
    setSelectedMode(true);
    if (checked) {
      if (!curSet.has(projectId)) emit([...cur, projectId]);
    } else {
      emit(cur.filter((x) => x !== projectId));
    }
  });
  const dataIndex =
    selected && projects.isSuccess ? getProjectDataIndex(projects.data) : EMPTY_PROJECT_INDEX;
  const extraSelected =
    selected && projects.isSuccess ? collectExtraSelected(dataIndex, selectedSet) : [];
  const totalOptions = dataIndex.active.length + extraSelected.length;
  const needle = deferredQuery.trim().toLowerCase();
  const visible =
    selected && projects.isSuccess
      ? buildVisibleProjects(dataIndex, extraSelected, selectedSet, needle, visibleLimit)
      : { items: [], total: 0, matchedSelectedCount: 0 };

  const handleSelectAllMatching = () => {
    setSelectedMode(true);
    const matchingIds = collectMatchingIds(dataIndex, extraSelected, needle);
    const additions: string[] = [];
    for (const id of matchingIds) {
      if (!selectedSet.has(id)) additions.push(id);
    }
    if (additions.length > 0) {
      onChange([...value, ...additions]);
    }
  };

  const handleClearMatching = () => {
    setSelectedMode(true);
    if (!needle) {
      if (value.length > 0) onChange([]);
      return;
    }
    const matchingSet = new Set(collectMatchingIds(dataIndex, extraSelected, needle));
    onChange(value.filter((id) => !matchingSet.has(id)));
  };

  return (
    <div className="flex flex-col gap-2">
      <ToggleGroup
        variant="outline"
        size="sm"
        aria-label={label}
        disabled={disabled}
        value={[selected ? "selected" : "all"]}
        onValueChange={(v) => {
          const next = v[0];
          if (!next) return;
          const nextSelected = next === "selected";
          setSelectedMode(nextSelected);
          if (!nextSelected) {
            setQuery("");
            setLimitState({ key: `${tenant}\u0000`, limit: PAGE_SIZE });
            onChange([]);
          }
        }}
      >
        <ToggleGroupItem value="all">{t("projects:scope.all")}</ToggleGroupItem>
        <ToggleGroupItem value="selected">{t("projects:scope.selected")}</ToggleGroupItem>
      </ToggleGroup>
      {selected && projects.isPending ? <Skeleton className="h-16" /> : null}
      {selected && projects.isError ? <ErrorAlert error={projects.error} /> : null}
      {selected && projects.isSuccess ? (
        <div className="flex flex-col gap-2">
          {totalOptions > 1 || query.length > 0 ? (
            <div className="flex flex-col gap-1.5">
              <InputGroup className="h-8">
                <InputGroupInput
                  placeholder={t("projects:scope.searchPlaceholder")}
                  aria-label={t("projects:scope.searchPlaceholder")}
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
              <div className="flex items-center justify-end gap-1.5">
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  disabled={
                    disabled || visible.total === 0 || visible.matchedSelectedCount >= visible.total
                  }
                  onClick={handleSelectAllMatching}
                >
                  {t("projects:scope.selectAll")}
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  disabled={disabled || visible.matchedSelectedCount === 0}
                  onClick={handleClearMatching}
                >
                  {t("projects:scope.clearSelection")}
                </Button>
              </div>
            </div>
          ) : null}
          <div className="flex max-h-40 flex-col gap-1 overflow-y-auto">
            {totalOptions === 0 ? (
              <FieldDescription>{t("projects:scope.none")}</FieldDescription>
            ) : visible.total === 0 ? (
              <FieldDescription>{t("common:table.noMatch")}</FieldDescription>
            ) : (
              visible.items.map((p) => (
                <ScopeProjectRow
                  key={p.id}
                  id={p.id}
                  idPrefix={idPrefix}
                  name={p.name}
                  checked={selectedSet.has(p.id)}
                  disabled={disabled}
                  invalid={invalid}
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
          {invalid ? <FieldError>{t("projects:scope.pickOne")}</FieldError> : null}
        </div>
      ) : null}
    </div>
  );
}
