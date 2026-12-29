import type { TFunction } from "i18next";
import { memo, type ReactNode, useDeferredValue, useLayoutEffect, useRef, useState } from "react";
import type { FieldErrors, UseFormRegisterReturn } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { SearchIcon, XIcon } from "~/components/icons";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { parseModelPatterns } from "~/features/model-keys/patterns";

const INACTIVE_INSTANCE_STATES = new Set(["archived", "purged", "delete_pending", "deleting"]);
const MIN_POSITIVE_BUDGET_USD = 0.0001;
const PICKER_PAGE_SIZE = 60;
const PICKER_SEARCH_THRESHOLD = 12;
const PATTERN_META_RE = /[*?[\\]/;
export const MAX_BUDGET_USD_DAILY = 1_000_000;
export const MAX_BUDGET_USD_MONTHLY = 10_000_000;
export const MAX_BUDGET_TOKENS_DAILY = 100_000_000_000;
export const MAX_CONCURRENCY = 1000;
export const MAX_ROUTE_GROUPS = 20;

export type ModelKeySharedFormValues = {
  name: string;
  model_patterns: string;
  route_group_ids: string[];
  instance_id: string;
  budget_usd_daily: string;
  budget_usd_monthly: string;
  budget_tokens_daily: string;
  max_concurrency: string;
};

export type ModelOption = { slug: string; name?: string };
export type RouteGroupOption = { id: string; slug: string; name?: string };
export type BindableInstance = { id: string; name: string; state: string };

export function parseNonNegativeFloat(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0 || n > max || (n > 0 && n < MIN_POSITIVE_BUDGET_USD)) {
    return null;
  }
  return n;
}

export function parseNonNegativeInt(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  if (!/^\d+$/.test(s)) return null;
  const n = Number.parseInt(s, 10);
  if (!Number.isSafeInteger(n) || n < 0 || n > max) return null;
  return n;
}

export function parseOptionalPositiveFloat(raw: string, max: number): number | undefined | null {
  const n = parseNonNegativeFloat(raw, max);
  if (n === null) return null;
  return n === 0 ? undefined : n;
}

export function parseOptionalPositiveInt(raw: string, max: number): number | undefined | null {
  const n = parseNonNegativeInt(raw, max);
  if (n === null) return null;
  return n === 0 ? undefined : n;
}

export function modelKeySharedSchemaFields(t: TFunction<["modelKeys", "common"]>) {
  return {
    name: z.string().trim().max(100, t("modelKeys:validation.name")),
    model_patterns: z
      .string()
      .refine((v) => parseModelPatterns(v) !== null, t("modelKeys:validation.patterns")),
    route_group_ids: z
      .array(z.string())
      .max(MAX_ROUTE_GROUPS, t("modelKeys:validation.routeGroupsMax", { max: MAX_ROUTE_GROUPS })),
    instance_id: z.string(),
    budget_usd_daily: z
      .string()
      .refine(
        (v) => parseNonNegativeFloat(v, MAX_BUDGET_USD_DAILY) !== null,
        t("modelKeys:validation.budget"),
      ),
    budget_usd_monthly: z
      .string()
      .refine(
        (v) => parseNonNegativeFloat(v, MAX_BUDGET_USD_MONTHLY) !== null,
        t("modelKeys:validation.budget"),
      ),
    budget_tokens_daily: z
      .string()
      .refine(
        (v) => parseNonNegativeInt(v, MAX_BUDGET_TOKENS_DAILY) !== null,
        t("modelKeys:validation.budget"),
      ),
    max_concurrency: z
      .string()
      .refine(
        (v) => parseNonNegativeInt(v, MAX_CONCURRENCY) !== null,
        t("modelKeys:validation.concurrency"),
      ),
  };
}

export function collectModelAndRouteGroupOptions(
  items: ReadonlyArray<{ slug: string; name?: string; route_group_id?: string }>,
  extraRouteGroupIds: readonly string[] = [],
): { availableModels: ModelOption[]; availableRouteGroups: RouteGroupOption[] } {
  const uniqueModels = new Map<string, ModelOption>();
  const uniqueRouteGroups = new Map<string, RouteGroupOption>();
  for (const item of items) {
    if (!uniqueModels.has(item.slug)) {
      uniqueModels.set(item.slug, { slug: item.slug, name: item.name });
    }
    if (item.route_group_id && !uniqueRouteGroups.has(item.route_group_id)) {
      uniqueRouteGroups.set(item.route_group_id, {
        id: item.route_group_id,
        slug: item.slug,
        name: item.name,
      });
    }
  }
  for (const existingId of extraRouteGroupIds) {
    if (!uniqueRouteGroups.has(existingId)) {
      uniqueRouteGroups.set(existingId, { id: existingId, slug: existingId });
    }
  }
  return {
    availableModels: [...uniqueModels.values()],
    availableRouteGroups: [...uniqueRouteGroups.values()],
  };
}

export function filterBindableInstances<T extends BindableInstance>(items: readonly T[]): T[] {
  return items.filter((inst) => !INACTIVE_INSTANCE_STATES.has(inst.state));
}

export function toggleStringItem(items: readonly string[], value: string): string[] {
  return items.includes(value) ? items.filter((item) => item !== value) : [...items, value];
}

type PathToken =
  | { kind: "star" }
  | { kind: "any" }
  | { kind: "lit"; char: string }
  | { kind: "class"; negated: boolean; ranges: Array<[number, number]> };

function parsePathPatternTokens(pattern: string): PathToken[] | null {
  const chars = [...pattern];
  const tokens: PathToken[] = [];
  let i = 0;
  const readClassChar = (): string | null => {
    let c = chars[i];
    if (c === undefined || c === "-" || c === "]") return null;
    if (c === "\\") {
      i++;
      c = chars[i];
      if (c === undefined) return null;
    }
    i++;
    return c;
  };
  while (i < chars.length) {
    const c = chars[i]!;
    if (c === "*") {
      if (tokens.length === 0 || tokens[tokens.length - 1]!.kind !== "star") {
        tokens.push({ kind: "star" });
      }
      i++;
    } else if (c === "?") {
      tokens.push({ kind: "any" });
      i++;
    } else if (c === "\\") {
      i++;
      const escaped = chars[i];
      if (escaped === undefined) return null;
      tokens.push({ kind: "lit", char: escaped });
      i++;
    } else if (c === "[") {
      i++;
      let negated = false;
      if (chars[i] === "^") {
        negated = true;
        i++;
      }
      const ranges: Array<[number, number]> = [];
      let count = 0;
      while (!(chars[i] === "]" && count > 0)) {
        const lo = readClassChar();
        if (lo === null) return null;
        let hi = lo;
        if (chars[i] === "-") {
          i++;
          const end = readClassChar();
          if (end === null) return null;
          hi = end;
        }
        ranges.push([lo.codePointAt(0)!, hi.codePointAt(0)!]);
        count++;
      }
      i++;
      tokens.push({ kind: "class", negated, ranges });
    } else {
      tokens.push({ kind: "lit", char: c });
      i++;
    }
  }
  return tokens;
}

function matchSingleToken(tok: PathToken, ch: string): boolean {
  if (tok.kind === "lit") return ch === tok.char;
  if (tok.kind === "any") return ch !== "/";
  if (tok.kind === "class") {
    if (ch === "/") return false;
    const cp = ch.codePointAt(0)!;
    let matched = false;
    for (const [lo, hi] of tok.ranges) {
      if (cp >= lo && cp <= hi) {
        matched = true;
        break;
      }
    }
    return tok.negated ? !matched : matched;
  }
  return false;
}

function matchTokens(tokens: readonly PathToken[], slug: string): boolean {
  const chars = [...slug];
  let ti = 0;
  let ni = 0;
  let starTi = -1;
  let starNi = -1;
  while (ni < chars.length) {
    const tok = tokens[ti];
    const ch = chars[ni]!;
    if (tok && tok.kind === "star") {
      starTi = ti;
      starNi = ni;
      ti++;
    } else if (tok && matchSingleToken(tok, ch)) {
      ti++;
      ni++;
    } else if (starTi !== -1 && chars[starNi] !== "/") {
      starNi++;
      ni = starNi;
      ti = starTi + 1;
    } else {
      return false;
    }
  }
  while (ti < tokens.length && tokens[ti]!.kind === "star") {
    ti++;
  }
  return ti === tokens.length;
}

function compileSingleWildcard(pattern: string): ((slug: string) => boolean) | null {
  if (pattern === "*") {
    return (slug) => !slug.includes("/");
  }
  if (pattern.endsWith("*")) {
    const prefix = pattern.slice(0, -1);
    if (!PATTERN_META_RE.test(prefix)) {
      return (slug) => slug.startsWith(prefix) && slug.indexOf("/", prefix.length) === -1;
    }
  }
  if (pattern.startsWith("*")) {
    const suffix = pattern.slice(1);
    if (!PATTERN_META_RE.test(suffix)) {
      return (slug) => {
        const prefixLen = slug.length - suffix.length;
        return prefixLen >= 0 && slug.endsWith(suffix) && !slug.slice(0, prefixLen).includes("/");
      };
    }
  }
  const tokens = parsePathPatternTokens(pattern);
  if (!tokens) return null;
  return (slug) => matchTokens(tokens, slug);
}

export function matchModelPattern(pattern: string, slug: string): boolean {
  if (!PATTERN_META_RE.test(pattern)) return pattern === slug;
  const matcher = compileSingleWildcard(pattern);
  return matcher ? matcher(slug) : false;
}

export type ModelPatternMatcher = {
  literalSet: ReadonlySet<string>;
  hasWildcards: boolean;
  wildcardCount: number;
  matchesWildcard: (slug: string) => boolean;
};

const EMPTY_PATTERN_MATCHER: ModelPatternMatcher = {
  literalSet: new Set(),
  hasWildcards: false,
  wildcardCount: 0,
  matchesWildcard: () => false,
};

export function compileModelPatternMatcher(patterns: readonly string[]): ModelPatternMatcher {
  if (patterns.length === 0) return EMPTY_PATTERN_MATCHER;
  const literalSet = new Set<string>();
  const wildcards: Array<(slug: string) => boolean> = [];
  for (const raw of patterns) {
    if (!raw || literalSet.has(raw)) continue;
    literalSet.add(raw);
    if (PATTERN_META_RE.test(raw)) {
      const fn = compileSingleWildcard(raw);
      if (fn) wildcards.push(fn);
    }
  }
  if (wildcards.length === 0) {
    return {
      literalSet,
      hasWildcards: false,
      wildcardCount: 0,
      matchesWildcard: () => false,
    };
  }
  return {
    literalSet,
    hasWildcards: true,
    wildcardCount: wildcards.length,
    matchesWildcard: (slug) => {
      for (const fn of wildcards) {
        if (fn(slug)) return true;
      }
      return false;
    },
  };
}

type ListIndex = {
  indexByKey?: Map<string, number>;
  haystacks?: string[];
};

const modelListIndexCache = new WeakMap<readonly ModelOption[], ListIndex>();
const routeGroupListIndexCache = new WeakMap<readonly RouteGroupOption[], ListIndex>();

function getOrCreateCache<T>(
  cache: WeakMap<readonly T[], ListIndex>,
  items: readonly T[],
): ListIndex {
  let entry = cache.get(items);
  if (!entry) {
    entry = {};
    cache.set(items, entry);
  }
  return entry;
}

function getModelIndexBySlug(models: readonly ModelOption[]): Map<string, number> {
  const entry = getOrCreateCache(modelListIndexCache, models);
  if (entry.indexByKey) return entry.indexByKey;
  const map = new Map<string, number>();
  for (let i = 0; i < models.length; i++) {
    map.set(models[i]!.slug, i);
  }
  entry.indexByKey = map;
  return map;
}

function getModelHaystacks(models: readonly ModelOption[]): string[] {
  const entry = getOrCreateCache(modelListIndexCache, models);
  if (entry.haystacks) return entry.haystacks;
  const haystacks = new Array<string>(models.length);
  for (let i = 0; i < models.length; i++) {
    const m = models[i]!;
    haystacks[i] = `${m.slug}\u0000${m.name ?? ""}`.toLowerCase();
  }
  entry.haystacks = haystacks;
  return haystacks;
}

function getRouteGroupIndexById(groups: readonly RouteGroupOption[]): Map<string, number> {
  const entry = getOrCreateCache(routeGroupListIndexCache, groups);
  if (entry.indexByKey) return entry.indexByKey;
  const map = new Map<string, number>();
  for (let i = 0; i < groups.length; i++) {
    map.set(groups[i]!.id, i);
  }
  entry.indexByKey = map;
  return map;
}

function getRouteGroupHaystacks(groups: readonly RouteGroupOption[]): string[] {
  const entry = getOrCreateCache(routeGroupListIndexCache, groups);
  if (entry.haystacks) return entry.haystacks;
  const haystacks = new Array<string>(groups.length);
  for (let i = 0; i < groups.length; i++) {
    const g = groups[i]!;
    haystacks[i] = `${g.slug}\u0000${g.name ?? ""}\u0000${g.id}`.toLowerCase();
  }
  entry.haystacks = haystacks;
  return haystacks;
}

function selectVisibleItems<T>(
  items: readonly T[],
  getKey: (item: T) => string,
  selectedSet: ReadonlySet<string>,
  needle: string,
  limit: number,
  getIndexByKey: () => Map<string, number>,
  getHaystacks: () => string[],
): { items: readonly T[]; total: number } {
  if (!needle) {
    const total = items.length;
    if (total <= limit) return { items, total };
    const base = items.slice(0, limit);
    if (selectedSet.size === 0) return { items: base, total };

    let selectedInBase = 0;
    for (const item of base) {
      if (selectedSet.has(getKey(item))) selectedInBase++;
    }
    const overflowBudget = limit - selectedInBase;
    if (overflowBudget <= 0) return { items: base, total };

    const indexByKey = getIndexByKey();
    const overflowEntries: Array<{ idx: number; item: T }> = [];
    for (const key of selectedSet) {
      const idx = indexByKey.get(key);
      if (idx !== undefined && idx >= limit) {
        overflowEntries.push({ idx, item: items[idx]! });
        if (overflowEntries.length >= overflowBudget) break;
      }
    }
    if (overflowEntries.length === 0) return { items: base, total };
    overflowEntries.sort((a, b) => a.idx - b.idx);

    const unselectedBudget = Math.max(0, limit - selectedInBase - overflowEntries.length);
    const result: T[] = [];
    for (const entry of overflowEntries) result.push(entry.item);
    let unselectedKept = 0;
    for (const item of base) {
      if (selectedSet.has(getKey(item))) {
        result.push(item);
      } else if (unselectedKept < unselectedBudget) {
        result.push(item);
        unselectedKept++;
      }
    }
    return { items: result, total };
  }

  const haystacks = getHaystacks();
  let total = 0;
  const base: T[] = [];
  let selectedInBase = 0;
  const overflow: T[] = [];
  for (let i = 0; i < items.length; i++) {
    if (!haystacks[i]!.includes(needle)) continue;
    const item = items[i]!;
    const isSel = selectedSet.has(getKey(item));
    total++;
    if (base.length < limit) {
      base.push(item);
      if (isSel) selectedInBase++;
    } else if (isSel && overflow.length < limit - selectedInBase) {
      overflow.push(item);
    }
  }
  if (overflow.length === 0) return { items: base, total };

  const unselectedBudget = Math.max(0, limit - selectedInBase - overflow.length);
  const result: T[] = [...overflow];
  let unselectedKept = 0;
  for (const item of base) {
    if (selectedSet.has(getKey(item))) {
      result.push(item);
    } else if (unselectedKept < unselectedBudget) {
      result.push(item);
      unselectedKept++;
    }
  }
  return { items: result, total };
}

const ModelQuickPickChip = memo(function ModelQuickPickChip({
  slug,
  picked,
  wildcardMatched,
  disabled,
  onToggle,
}: {
  slug: string;
  picked: boolean;
  wildcardMatched: boolean;
  disabled: boolean;
  onToggle: (slug: string) => void;
}) {
  return (
    <Button
      type="button"
      variant={picked ? "default" : wildcardMatched ? "secondary" : "outline"}
      size="xs"
      className="h-6 font-mono text-xs"
      aria-pressed={picked}
      data-pattern-matched={wildcardMatched ? "true" : undefined}
      disabled={disabled}
      onClick={() => onToggle(slug)}
    >
      {slug}
    </Button>
  );
});

const RouteGroupCheckboxRow = memo(function RouteGroupCheckboxRow({
  id,
  slug,
  name,
  checked,
  disabled,
  onToggle,
}: {
  id: string;
  slug: string;
  name?: string;
  checked: boolean;
  disabled: boolean;
  onToggle: (groupId: string) => void;
}) {
  return (
    <label className="flex cursor-pointer items-center justify-between gap-2 text-xs">
      <span className="flex items-center gap-2">
        <Checkbox checked={checked} disabled={disabled} onCheckedChange={() => onToggle(id)} />
        <span className="font-mono">{slug}</span>
        {name && name !== slug ? <span className="text-muted-foreground">{name}</span> : null}
      </span>
      <Badge variant="outline" className="font-mono text-xs">
        {id}
      </Badge>
    </label>
  );
});

type ModelKeyFormFieldsProps = {
  id: string;
  disabled: boolean;
  errors: FieldErrors<ModelKeySharedFormValues>;
  register: (name: keyof ModelKeySharedFormValues) => UseFormRegisterReturn;
  afterName?: ReactNode;
  modelsLoading?: boolean;
  availableModels: ModelOption[];
  availableRouteGroups: RouteGroupOption[];
  selectedPatterns: string[];
  selectedRouteGroupIds: string[];
  onToggleModelSlug: (slug: string) => void;
  onToggleRouteGroup: (groupId: string) => void;
  instancePicker?: {
    value: string;
    loading: boolean;
    instances: BindableInstance[];
    onChange: (value: string) => void;
  };
};

export function ModelKeyFormFields({
  id,
  disabled,
  errors,
  register,
  afterName,
  modelsLoading = false,
  availableModels,
  availableRouteGroups,
  selectedPatterns,
  selectedRouteGroupIds,
  onToggleModelSlug,
  onToggleRouteGroup,
  instancePicker,
}: ModelKeyFormFieldsProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const [modelSearch, setModelSearch] = useState("");
  const deferredModelSearch = useDeferredValue(modelSearch);
  const [modelLimitState, setModelLimitState] = useState({
    query: "",
    limit: PICKER_PAGE_SIZE,
  });
  const modelLimit =
    modelLimitState.query === deferredModelSearch ? modelLimitState.limit : PICKER_PAGE_SIZE;

  const [routeGroupSearch, setRouteGroupSearch] = useState("");
  const deferredRouteGroupSearch = useDeferredValue(routeGroupSearch);
  const [routeGroupLimitState, setRouteGroupLimitState] = useState({
    query: "",
    limit: PICKER_PAGE_SIZE,
  });
  const routeGroupLimit =
    routeGroupLimitState.query === deferredRouteGroupSearch
      ? routeGroupLimitState.limit
      : PICKER_PAGE_SIZE;

  const toggleCallbacksRef = useRef({ onToggleModelSlug, onToggleRouteGroup });
  useLayoutEffect(() => {
    toggleCallbacksRef.current = { onToggleModelSlug, onToggleRouteGroup };
  });
  const [handleToggleModelSlug] = useState(() => (slug: string) => {
    toggleCallbacksRef.current.onToggleModelSlug(slug);
  });
  const [handleToggleRouteGroup] = useState(() => (groupId: string) => {
    toggleCallbacksRef.current.onToggleRouteGroup(groupId);
  });

  const patternMatcher = compileModelPatternMatcher(selectedPatterns);
  const selectedRouteGroupSet: ReadonlySet<string> = new Set(selectedRouteGroupIds);

  const modelNeedle = deferredModelSearch.trim().toLowerCase();
  const visibleModels = selectVisibleItems(
    availableModels,
    (m) => m.slug,
    patternMatcher.literalSet,
    modelNeedle,
    modelLimit,
    () => getModelIndexBySlug(availableModels),
    () => getModelHaystacks(availableModels),
  );

  const routeGroupNeedle = deferredRouteGroupSearch.trim().toLowerCase();
  const visibleRouteGroups = selectVisibleItems(
    availableRouteGroups,
    (g) => g.id,
    selectedRouteGroupSet,
    routeGroupNeedle,
    routeGroupLimit,
    () => getRouteGroupIndexById(availableRouteGroups),
    () => getRouteGroupHaystacks(availableRouteGroups),
  );

  return (
    <>
      <Field data-invalid={Boolean(errors.name)}>
        <FieldLabel htmlFor={`${id}-name`}>{t("fields.name")}</FieldLabel>
        <Input
          id={`${id}-name`}
          autoComplete="off"
          disabled={disabled}
          aria-invalid={Boolean(errors.name)}
          {...register("name")}
        />
        <FieldError errors={[errors.name]} />
      </Field>
      {afterName}
      <Field data-invalid={Boolean(errors.model_patterns)}>
        <FieldLabel htmlFor={`${id}-patterns`}>{t("fields.modelPatterns")}</FieldLabel>
        <Input
          id={`${id}-patterns`}
          autoComplete="off"
          spellCheck={false}
          className="font-mono"
          placeholder="claude-*"
          disabled={disabled}
          {...register("model_patterns")}
        />
        {modelsLoading ? (
          <p className="text-xs text-muted-foreground">{t("modelsLoading")}</p>
        ) : availableModels.length > 0 ? (
          <div className="flex flex-col gap-1.5 pt-1">
            <span className="text-xs text-muted-foreground">{t("quickPickModels")}</span>
            {availableModels.length > PICKER_SEARCH_THRESHOLD || modelSearch.length > 0 ? (
              <InputGroup className="h-8">
                <InputGroupInput
                  id={`${id}-models-search`}
                  placeholder={t("common:search.placeholderGeneric")}
                  aria-label={t("common:errors.fields.models")}
                  disabled={disabled}
                  value={modelSearch}
                  onChange={(e) => {
                    const next = e.target.value;
                    setModelSearch(next);
                    setModelLimitState({ query: next, limit: PICKER_PAGE_SIZE });
                  }}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") e.preventDefault();
                  }}
                />
                <InputGroupAddon>
                  <SearchIcon />
                </InputGroupAddon>
                {modelSearch ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      disabled={disabled}
                      aria-label={t("common:actions.clear")}
                      onClick={() => {
                        setModelSearch("");
                        setModelLimitState({ query: "", limit: PICKER_PAGE_SIZE });
                      }}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
            ) : null}
            {visibleModels.total === 0 ? (
              <p className="text-xs text-muted-foreground">{t("common:table.noMatch")}</p>
            ) : (
              <div className="flex max-h-40 flex-wrap gap-1.5 overflow-y-auto">
                {visibleModels.items.map((m) => {
                  const picked = patternMatcher.literalSet.has(m.slug);
                  const wildcardMatched =
                    !picked &&
                    patternMatcher.hasWildcards &&
                    patternMatcher.matchesWildcard(m.slug);
                  return (
                    <ModelQuickPickChip
                      key={m.slug}
                      slug={m.slug}
                      picked={picked}
                      wildcardMatched={wildcardMatched}
                      disabled={disabled}
                      onToggle={handleToggleModelSlug}
                    />
                  );
                })}
              </div>
            )}
            {visibleModels.total > visibleModels.items.length ? (
              <div className="flex items-center justify-between gap-2 pt-0.5 text-xs text-muted-foreground">
                <span className="tabular-nums">
                  {t("common:table.showingOf", {
                    shown: visibleModels.items.length,
                    total: visibleModels.total,
                  })}
                </span>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  disabled={disabled}
                  onClick={() =>
                    setModelLimitState({
                      query: deferredModelSearch,
                      limit: modelLimit + PICKER_PAGE_SIZE,
                    })
                  }
                >
                  {t("common:actions.showMore")}
                </Button>
              </div>
            ) : null}
          </div>
        ) : null}
        <FieldDescription>{t("patternsHelp")}</FieldDescription>
        <FieldError errors={[errors.model_patterns]} />
      </Field>
      {availableRouteGroups.length > 0 ? (
        <Field data-invalid={Boolean(errors.route_group_ids)}>
          <FieldLabel>{t("fields.routeGroups")}</FieldLabel>
          {availableRouteGroups.length > PICKER_SEARCH_THRESHOLD || routeGroupSearch.length > 0 ? (
            <InputGroup className="h-8">
              <InputGroupInput
                id={`${id}-route-groups-search`}
                placeholder={t("common:search.placeholderGeneric")}
                aria-label={t("common:errors.fields.route_group_ids")}
                disabled={disabled}
                value={routeGroupSearch}
                onChange={(e) => {
                  const next = e.target.value;
                  setRouteGroupSearch(next);
                  setRouteGroupLimitState({ query: next, limit: PICKER_PAGE_SIZE });
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter") e.preventDefault();
                }}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {routeGroupSearch ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    disabled={disabled}
                    aria-label={t("common:actions.clear")}
                    onClick={() => {
                      setRouteGroupSearch("");
                      setRouteGroupLimitState({ query: "", limit: PICKER_PAGE_SIZE });
                    }}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
          ) : null}
          <div className="flex max-h-40 flex-col gap-1.5 overflow-y-auto rounded-md border p-2">
            {visibleRouteGroups.total === 0 ? (
              <p className="text-xs text-muted-foreground">{t("common:table.noMatch")}</p>
            ) : (
              visibleRouteGroups.items.map((g) => (
                <RouteGroupCheckboxRow
                  key={g.id}
                  id={g.id}
                  slug={g.slug}
                  name={g.name}
                  checked={selectedRouteGroupSet.has(g.id)}
                  disabled={disabled}
                  onToggle={handleToggleRouteGroup}
                />
              ))
            )}
          </div>
          {visibleRouteGroups.total > visibleRouteGroups.items.length ? (
            <div className="flex items-center justify-between gap-2 pt-0.5 text-xs text-muted-foreground">
              <span className="tabular-nums">
                {t("common:table.showingOf", {
                  shown: visibleRouteGroups.items.length,
                  total: visibleRouteGroups.total,
                })}
              </span>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                disabled={disabled}
                onClick={() =>
                  setRouteGroupLimitState({
                    query: deferredRouteGroupSearch,
                    limit: routeGroupLimit + PICKER_PAGE_SIZE,
                  })
                }
              >
                {t("common:actions.showMore")}
              </Button>
            </div>
          ) : null}
          <FieldDescription>{t("routeGroupsHelp")}</FieldDescription>
          <FieldError errors={[errors.route_group_ids]} />
        </Field>
      ) : null}
      {instancePicker ? (
        <Field>
          <FieldLabel>{t("fields.instance")}</FieldLabel>
          <OptionSelect
            label={t("fields.instance")}
            value={instancePicker.value || "__none__"}
            disabled={disabled || instancePicker.loading}
            options={[
              { value: "__none__", label: t("noInstanceBinding") },
              ...(instancePicker.value &&
              !instancePicker.instances.some((inst) => inst.id === instancePicker.value)
                ? [{ value: instancePicker.value, label: instancePicker.value }]
                : []),
              ...instancePicker.instances.map((inst) => ({
                value: inst.id,
                label: `${inst.name} (${inst.id.slice(-6)})`,
              })),
            ]}
            onChange={(v) => instancePicker.onChange(v === "__none__" ? "" : v)}
          />
          <FieldDescription>{t("instanceHelp")}</FieldDescription>
        </Field>
      ) : null}
      <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3">
        <p className="text-xs font-medium text-muted-foreground">{t("budgetSection")}</p>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field data-invalid={Boolean(errors.budget_usd_daily)}>
            <FieldLabel htmlFor={`${id}-usd-daily`}>{t("fields.budgetUsdDaily")}</FieldLabel>
            <Input
              id={`${id}-usd-daily`}
              type="number"
              min={0}
              step="0.01"
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("budget_usd_daily")}
            />
            <FieldError errors={[errors.budget_usd_daily]} />
          </Field>
          <Field data-invalid={Boolean(errors.budget_usd_monthly)}>
            <FieldLabel htmlFor={`${id}-usd-monthly`}>{t("fields.budgetUsdMonthly")}</FieldLabel>
            <Input
              id={`${id}-usd-monthly`}
              type="number"
              min={0}
              step="0.01"
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("budget_usd_monthly")}
            />
            <FieldError errors={[errors.budget_usd_monthly]} />
          </Field>
          <Field data-invalid={Boolean(errors.budget_tokens_daily)}>
            <FieldLabel htmlFor={`${id}-tok-daily`}>{t("fields.budgetTokensDaily")}</FieldLabel>
            <Input
              id={`${id}-tok-daily`}
              type="number"
              min={0}
              step={1}
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("budget_tokens_daily")}
            />
            <FieldError errors={[errors.budget_tokens_daily]} />
          </Field>
          <Field data-invalid={Boolean(errors.max_concurrency)}>
            <FieldLabel htmlFor={`${id}-max-conc`}>{t("fields.maxConcurrency")}</FieldLabel>
            <Input
              id={`${id}-max-conc`}
              type="number"
              min={0}
              max={MAX_CONCURRENCY}
              step={1}
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("max_concurrency")}
            />
            <FieldError errors={[errors.max_concurrency]} />
          </Field>
        </div>
      </div>
    </>
  );
}
