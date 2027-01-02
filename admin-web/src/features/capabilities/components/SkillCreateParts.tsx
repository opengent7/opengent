import type { components } from "@opengent/sdk";
import { CircleCheckIcon, CircleXIcon, TriangleAlertIcon } from "~/components/icons";
import { type KeyboardEvent, useDeferredValue, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import type { ProbeSkillCandidate } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { computeVirtualWindow } from "~/lib/virtualWindow";

type ImportItemResult = components["schemas"]["ImportSkillItemResult"];

const SKILL_VIRTUAL_THRESHOLD = 40;
const SKILL_VIEWPORT_HEIGHT = 240;
const SKILL_ROW_HEIGHT = 84;
const SKILL_OVERSCAN = 6;

function resolveSkillVirtualScroll(
  scrollTop: number,
  clientHeight: number,
  scrollHeight: number,
  totalCount: number,
  rowHeight: number,
  defaultViewportHeight: number,
): { clampedDomScrollTop: number | null; logicalScrollTop: number; viewportHeight: number } {
  const viewportHeight = clientHeight > 0 ? clientHeight : defaultViewportHeight;
  const maxLogicalScroll = Math.max(0, totalCount * rowHeight - viewportHeight);
  const safeScrollTop = Math.max(0, scrollTop);

  if (scrollHeight > viewportHeight) {
    const maxDomScroll = scrollHeight - viewportHeight;
    const clampedDomScrollTop = safeScrollTop > maxDomScroll ? maxDomScroll : null;
    const effectiveDomScrollTop = Math.min(safeScrollTop, maxDomScroll);
    const logicalScrollTop =
      maxDomScroll > 0 ? (effectiveDomScrollTop / maxDomScroll) * maxLogicalScroll : 0;
    return { clampedDomScrollTop, logicalScrollTop, viewportHeight };
  }

  return {
    clampedDomScrollTop: null,
    logicalScrollTop: Math.min(safeScrollTop, maxLogicalScroll),
    viewportHeight,
  };
}

function skillLogicalToDomScrollTop(
  logicalScrollTop: number,
  viewportHeight: number,
  scrollHeight: number,
  maxLogicalScroll: number,
): number {
  if (scrollHeight > viewportHeight && maxLogicalScroll > 0) {
    const maxDomScroll = scrollHeight - viewportHeight;
    return (logicalScrollTop / maxLogicalScroll) * maxDomScroll;
  }
  return logicalScrollTop;
}

function findFocusableCandidateIndex(
  candidates: readonly ProbeSkillCandidate[],
  results: Record<string, ImportItemResult>,
  start: number,
  direction: 1 | -1,
): number {
  for (let i = start; i >= 0 && i < candidates.length; i += direction) {
    if (results[candidates[i]!.path]?.status !== "created") return i;
  }
  for (let i = start - direction; i >= 0 && i < candidates.length; i -= direction) {
    if (results[candidates[i]!.path]?.status !== "created") return i;
  }
  return -1;
}

export function DeliveryFields({
  tenant,
  idPrefix,
  agents,
  mode,
  onAgentsChange,
  onModeChange,
}: {
  tenant: string;
  idPrefix: string;
  agents: AgentKind[];
  mode: "default" | "optional";
  onAgentsChange: (a: AgentKind[]) => void;
  onModeChange: (m: "default" | "optional") => void;
}) {
  const { t } = useTranslation(["capabilities"]);
  return (
    <>
      <AgentPicker
        tenant={tenant}
        capability="skill"
        idPrefix={idPrefix}
        value={agents}
        onChange={onAgentsChange}
      />
      <Field>
        <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("capabilities:fields.mode")}
          value={[mode]}
          onValueChange={(v) => v[0] && onModeChange(v[0] as "default" | "optional")}
        >
          <ToggleGroupItem value="default">{t("capabilities:modes.default")}</ToggleGroupItem>
          <ToggleGroupItem value="optional">{t("capabilities:modes.optional")}</ToggleGroupItem>
        </ToggleGroup>
        <FieldDescription>{t("capabilities:modeHelp")}</FieldDescription>
      </Field>
    </>
  );
}

const candidateByPathCache = new WeakMap<
  readonly ProbeSkillCandidate[],
  Map<string, ProbeSkillCandidate>
>();

function getCandidateByPath(
  candidates: readonly ProbeSkillCandidate[],
): Map<string, ProbeSkillCandidate> {
  const cached = candidateByPathCache.get(candidates);
  if (cached) return cached;
  const byPath = new Map<string, ProbeSkillCandidate>();
  for (const c of candidates) {
    byPath.set(c.path, c);
  }
  candidateByPathCache.set(candidates, byPath);
  return byPath;
}

type IndexedCandidate = { candidate: ProbeSkillCandidate; haystack: string };
const candidateIndexCache = new WeakMap<readonly ProbeSkillCandidate[], IndexedCandidate[]>();

function getIndexedCandidates(candidates: readonly ProbeSkillCandidate[]): IndexedCandidate[] {
  const cached = candidateIndexCache.get(candidates);
  if (cached) return cached;
  const indexed = candidates.map((candidate) => ({
    candidate,
    haystack:
      `${candidate.name} ${candidate.suggested_name} ${candidate.description} ${candidate.path}`.toLowerCase(),
  }));
  candidateIndexCache.set(candidates, indexed);
  return indexed;
}

export function validateSelection(
  candidates: readonly ProbeSkillCandidate[],
  selectedPaths: ReadonlySet<string>,
  customNames: Record<string, string>,
): { valid: boolean; duplicates: Set<string> } {
  const duplicates = new Set<string>();
  if (selectedPaths.size === 0 || candidates.length === 0) {
    return { valid: false, duplicates };
  }
  const byPath = getCandidateByPath(candidates);
  const counts = new Map<string, number>();
  let allValid = true;
  let matchedCount = 0;
  for (const path of selectedPaths) {
    const c = byPath.get(path);
    if (!c) continue;
    matchedCount += 1;
    const name = (customNames[path] ?? c.suggested_name).trim();
    if (!CAPABILITY_NAME_RE.test(name)) {
      allValid = false;
    } else {
      const nextCount = (counts.get(name) ?? 0) + 1;
      counts.set(name, nextCount);
      if (nextCount > 1) {
        duplicates.add(name);
        allValid = false;
      }
    }
  }
  return { valid: allValid && matchedCount > 0, duplicates };
}

function SkillCandidateRows({
  idPrefix,
  candidates,
  filterKey,
  selectedPaths,
  customNames,
  duplicateNames,
  results,
  disabled,
  onToggle,
  onNameChange,
}: {
  idPrefix: string;
  candidates: readonly ProbeSkillCandidate[];
  filterKey: string;
  selectedPaths: ReadonlySet<string>;
  customNames: Record<string, string>;
  duplicateNames: ReadonlySet<string>;
  results: Record<string, ImportItemResult>;
  disabled?: boolean;
  onToggle: (path: string, checked: boolean) => void;
  onNameChange: (path: string, name: string) => void;
}) {
  const { t } = useTranslation(["capabilities"]);
  const scrollerRef = useRef<HTMLDivElement>(null);
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const pendingFocusIndexRef = useRef<number | null>(null);
  const [scrollMetrics, setScrollMetrics] = useState({
    scopeKey: "",
    scrollTop: 0,
    viewportHeight: SKILL_VIEWPORT_HEIGHT,
  });
  const totalCount = candidates.length;
  const scopeKey = `${filterKey}\0${totalCount}`;
  const isVirtualized = totalCount > SKILL_VIRTUAL_THRESHOLD;

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    scroller.scrollTop = 0;
    lastWindowRef.current = { startIndex: -1, endIndex: -1 };
    pendingFocusIndexRef.current = null;
    if (!isVirtualized) return;
    let rafId: number | null = null;
    const sync = () => {
      const { clampedDomScrollTop, logicalScrollTop, viewportHeight } = resolveSkillVirtualScroll(
        scroller.scrollTop,
        scroller.clientHeight,
        scroller.scrollHeight,
        totalCount,
        SKILL_ROW_HEIGHT,
        SKILL_VIEWPORT_HEIGHT,
      );
      if (clampedDomScrollTop !== null) {
        scroller.scrollTop = clampedDomScrollTop;
      }
      const next = computeVirtualWindow(
        logicalScrollTop,
        viewportHeight,
        totalCount,
        SKILL_ROW_HEIGHT,
        SKILL_OVERSCAN,
      );
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        setScrollMetrics({
          scopeKey,
          scrollTop: logicalScrollTop,
          viewportHeight,
        });
      }
    };
    const onScroll = () => {
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        sync();
      });
    };
    sync();
    scroller.addEventListener("scroll", onScroll, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(sync) : null;
    observer?.observe(scroller);
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", onScroll);
      observer?.disconnect();
    };
  }, [isVirtualized, totalCount, scopeKey]);

  const effectiveScrollTop = scrollMetrics.scopeKey === scopeKey ? scrollMetrics.scrollTop : 0;
  const virtualWindow = isVirtualized
    ? computeVirtualWindow(
        effectiveScrollTop,
        scrollMetrics.viewportHeight,
        totalCount,
        SKILL_ROW_HEIGHT,
        SKILL_OVERSCAN,
      )
    : null;
  const startIndex = virtualWindow?.startIndex ?? 0;
  const endIndex = virtualWindow?.endIndex ?? totalCount;
  const visibleCandidates = virtualWindow ? candidates.slice(startIndex, endIndex) : candidates;

  useEffect(() => {
    const targetIndex = pendingFocusIndexRef.current;
    if (targetIndex === null || targetIndex < startIndex || targetIndex >= endIndex) return;
    const scroller = scrollerRef.current;
    const target = scroller?.querySelector<HTMLElement>(
      `[data-virtual-index="${targetIndex}"] [role="checkbox"]`,
    );
    if (!target) return;
    pendingFocusIndexRef.current = null;
    target.focus();
    if (typeof target.scrollIntoView === "function") {
      target.scrollIntoView({ block: "nearest" });
    }
  }, [startIndex, endIndex]);

  const handleItemKeyDown = (event: KeyboardEvent<HTMLElement>, itemIndex: number) => {
    if (disabled || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    const scroller = scrollerRef.current;
    const viewportHeight = scroller?.clientHeight || scrollMetrics.viewportHeight;
    const pageStep = Math.max(1, Math.floor(viewportHeight / SKILL_ROW_HEIGHT));
    let rawNext: number | null = null;
    let direction: 1 | -1 = 1;
    switch (event.key) {
      case "ArrowDown":
        rawNext = Math.min(totalCount - 1, itemIndex + 1);
        direction = 1;
        break;
      case "ArrowUp":
        rawNext = Math.max(0, itemIndex - 1);
        direction = -1;
        break;
      case "PageDown":
        rawNext = Math.min(totalCount - 1, itemIndex + pageStep);
        direction = 1;
        break;
      case "PageUp":
        rawNext = Math.max(0, itemIndex - pageStep);
        direction = -1;
        break;
      case "Home":
        rawNext = 0;
        direction = 1;
        break;
      case "End":
        rawNext = totalCount - 1;
        direction = -1;
        break;
      default:
        return;
    }
    event.preventDefault();
    if (!scroller) return;
    const nextIndex = findFocusableCandidateIndex(candidates, results, rawNext, direction);
    if (nextIndex < 0 || nextIndex === itemIndex) return;

    if (isVirtualized) {
      const maxLogicalScroll = Math.max(0, totalCount * SKILL_ROW_HEIGHT - viewportHeight);
      const itemTop = nextIndex * SKILL_ROW_HEIGHT;
      const itemBottom = itemTop + SKILL_ROW_HEIGHT;
      let targetLogicalScroll = effectiveScrollTop;
      if (nextIndex === 0) {
        targetLogicalScroll = 0;
      } else if (nextIndex === totalCount - 1) {
        targetLogicalScroll = maxLogicalScroll;
      } else if (itemTop < effectiveScrollTop) {
        targetLogicalScroll = itemTop;
      } else if (itemBottom > effectiveScrollTop + viewportHeight) {
        targetLogicalScroll = Math.min(maxLogicalScroll, itemBottom - viewportHeight);
      }

      if (
        targetLogicalScroll !== effectiveScrollTop ||
        viewportHeight !== scrollMetrics.viewportHeight ||
        scrollMetrics.scopeKey !== scopeKey
      ) {
        scroller.scrollTop = skillLogicalToDomScrollTop(
          targetLogicalScroll,
          viewportHeight,
          scroller.scrollHeight,
          maxLogicalScroll,
        );
        const nextWindow = computeVirtualWindow(
          targetLogicalScroll,
          viewportHeight,
          totalCount,
          SKILL_ROW_HEIGHT,
          SKILL_OVERSCAN,
        );
        lastWindowRef.current = {
          startIndex: nextWindow.startIndex,
          endIndex: nextWindow.endIndex,
        };
        setScrollMetrics({
          scopeKey,
          scrollTop: targetLogicalScroll,
          viewportHeight,
        });
      }
    }

    const existing = scroller.querySelector<HTMLElement>(
      `[data-virtual-index="${nextIndex}"] [role="checkbox"]`,
    );
    if (existing) {
      pendingFocusIndexRef.current = null;
      existing.focus();
      if (typeof existing.scrollIntoView === "function") {
        existing.scrollIntoView({ block: "nearest" });
      }
    } else {
      pendingFocusIndexRef.current = nextIndex;
    }
  };

  return (
    <div ref={scrollerRef} className="max-h-60 overflow-y-auto rounded-lg border">
      {virtualWindow && virtualWindow.topSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: virtualWindow.topSpacer }} />
      ) : null}
      <div
        role="list"
        aria-label={t("capabilities:tabs.skills")}
        className="flex flex-col divide-y"
      >
        {visibleCandidates.map((c, offset) => {
          const itemIndex = startIndex + offset;
          const checked = selectedPaths.has(c.path);
          const targetName = customNames[c.path] ?? c.suggested_name;
          const trimmed = targetName.trim();
          const nameInvalid =
            checked && (!CAPABILITY_NAME_RE.test(trimmed) || duplicateNames.has(trimmed));
          const result = results[c.path];
          const isCreated = result?.status === "created";
          return (
            <div
              key={c.path}
              role="listitem"
              aria-setsize={totalCount}
              aria-posinset={itemIndex + 1}
              data-virtual-index={itemIndex}
              className="flex items-start gap-3 p-3"
            >
              <Checkbox
                id={`${idPrefix}-${c.path}`}
                checked={checked}
                disabled={disabled || isCreated}
                onKeyDown={(e) => handleItemKeyDown(e, itemIndex)}
                onCheckedChange={(on) => onToggle(c.path, Boolean(on))}
              />
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <label
                    htmlFor={`${idPrefix}-${c.path}`}
                    className="cursor-pointer text-sm font-medium"
                  >
                    {c.name || c.suggested_name}
                  </label>
                  {c.path && c.path !== "." ? (
                    <span className="truncate font-mono text-xs text-muted-foreground">
                      {c.path}
                    </span>
                  ) : null}
                  {c.conflict && !isCreated ? (
                    <Badge variant="outline" className="text-xs">
                      {t("capabilities:skill.import.conflictBadge")}
                    </Badge>
                  ) : null}
                  {c.frontmatter_error ? (
                    <Badge variant="outline" className="text-xs">
                      {t("capabilities:skill.import.frontmatterWarning")}
                    </Badge>
                  ) : null}
                  {result?.status === "created" ? (
                    <Badge variant="secondary" className="gap-1 text-xs">
                      <CircleCheckIcon className="size-3" />
                      {t("capabilities:skill.import.statusCreated")}
                    </Badge>
                  ) : result ? (
                    <Badge variant="destructive" className="gap-1 text-xs">
                      <CircleXIcon className="size-3" />
                      {result.error ||
                        (result.status === "exists"
                          ? t("capabilities:skill.import.statusExists")
                          : t("capabilities:skill.import.statusFailed"))}
                    </Badge>
                  ) : null}
                </div>
                {c.description ? (
                  <p className="line-clamp-2 text-xs text-muted-foreground">{c.description}</p>
                ) : null}
                {checked && !isCreated ? (
                  <Input
                    aria-label={t("capabilities:skill.import.targetName", {
                      name: c.name || c.suggested_name,
                    })}
                    className="mt-1 h-7 max-w-64 font-mono text-xs"
                    aria-invalid={nameInvalid}
                    value={targetName}
                    disabled={disabled}
                    onChange={(e) => onNameChange(c.path, e.target.value)}
                  />
                ) : null}
              </div>
            </div>
          );
        })}
      </div>
      {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: virtualWindow.bottomSpacer }} />
      ) : null}
    </div>
  );
}

export function SkillCandidateList({
  idPrefix,
  candidates,
  selectedPaths,
  customNames,
  duplicateNames,
  results,
  disabled,
  onToggle,
  onSelectAll,
  onClearAll,
  onNameChange,
}: {
  idPrefix: string;
  candidates: readonly ProbeSkillCandidate[];
  selectedPaths: ReadonlySet<string>;
  customNames: Record<string, string>;
  duplicateNames: ReadonlySet<string>;
  results: Record<string, ImportItemResult>;
  disabled?: boolean;
  onToggle: (path: string, checked: boolean) => void;
  onSelectAll: () => void;
  onClearAll: () => void;
  onNameChange: (path: string, name: string) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [filter, setFilter] = useState("");
  const deferredFilter = useDeferredValue(filter);

  const filterTerm = deferredFilter.trim().toLowerCase();
  let filtered: readonly ProbeSkillCandidate[];
  if (!filterTerm) {
    filtered = candidates;
  } else {
    const indexed = getIndexedCandidates(candidates);
    const matched: ProbeSkillCandidate[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(filterTerm)) matched.push(entry.candidate);
    }
    filtered = matched;
  }

  if (candidates.length === 0) {
    return (
      <Alert>
        <TriangleAlertIcon />
        <AlertDescription>{t("capabilities:skill.import.noCandidates")}</AlertDescription>
      </Alert>
    );
  }

  let hasFresh = false;
  let allFreshSelected = true;
  for (const c of candidates) {
    if (c.conflict || results[c.path]?.status === "created") continue;
    hasFresh = true;
    if (!selectedPaths.has(c.path)) {
      allFreshSelected = false;
      break;
    }
  }
  allFreshSelected = hasFresh && allFreshSelected;

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {t("capabilities:skill.import.foundCount", {
            selected: selectedPaths.size,
            total: candidates.length,
          })}
        </span>
        {candidates.length > 1 ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={disabled}
            onClick={allFreshSelected ? onClearAll : onSelectAll}
          >
            {allFreshSelected
              ? t("capabilities:skill.import.selectNone")
              : t("capabilities:skill.import.selectAll")}
          </Button>
        ) : null}
      </div>

      {candidates.length > 8 ? (
        <Input
          placeholder={t("capabilities:skill.import.filterPlaceholder")}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
      ) : null}

      {duplicateNames.size > 0 ? (
        <Alert variant="destructive">
          <TriangleAlertIcon />
          <AlertDescription>
            {t("capabilities:skill.import.duplicateNames", {
              names: [...duplicateNames].join(", "),
            })}
          </AlertDescription>
        </Alert>
      ) : null}

      {filtered.length === 0 ? (
        <div className="rounded-lg border p-3 text-xs text-muted-foreground">
          {t("common:table.noMatch")}
        </div>
      ) : (
        <SkillCandidateRows
          idPrefix={idPrefix}
          candidates={filtered}
          filterKey={filterTerm}
          selectedPaths={selectedPaths}
          customNames={customNames}
          duplicateNames={duplicateNames}
          results={results}
          disabled={disabled}
          onToggle={onToggle}
          onNameChange={onNameChange}
        />
      )}
    </div>
  );
}
