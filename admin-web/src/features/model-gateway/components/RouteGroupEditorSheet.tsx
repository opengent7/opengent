import { useQuery } from "@tanstack/react-query";
import {
  CheckIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  ChevronUpIcon,
  PlusIcon,
  RouteIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { memo, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "~/components/ui/sheet";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  ADVANCED_ROUTE_STRATEGIES,
  AFFINITY_MODES,
  allGatewayProvidersQuery,
  CORE_ROUTE_STRATEGIES,
  type GatewayProvider,
  MAX_FIRST_TOKEN_SEC,
  MAX_PATIENCE_SEC,
  MAX_ROUTE_WEIGHT,
  MODEL_SLUG_RE,
  modelGatewayKeys,
  nextDraftMemberId,
  REASONING_EFFORTS,
  type RouteAffinityMode,
  type RouteContentRouting,
  type RouteContentRule,
  type RouteGroup,
  type RouteMemberInput,
  type RouteSinkMode,
  type RouteStrategy,
  SINK_MODES,
  toMemberInput,
  validWeight,
} from "~/features/model-gateway/api";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { validateContentRouting } from "~/features/model-gateway/contentRoutingValidation";
import { modelKeyKeys } from "~/features/model-keys/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { isSinkableStrategy } from "~/features/model-gateway/modelFamilies";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { cn } from "~/lib/utils";

const MAX_MEMBERS = 20;
const MEMBERS_PAGE_SIZE = 30;

const loadContentRoutingEditor = () =>
  import("~/features/model-gateway/components/ContentRoutingEditor").then((m) => ({
    default: m.ContentRoutingEditor,
  }));

const loadMemberModelPicker = () =>
  import("~/features/model-gateway/components/MemberModelPicker").then((m) => ({
    default: m.MemberModelPicker,
  }));
const EMPTY_PROVIDER_NAMES = new Map<string, string>();
const providerNamesMapCache = new WeakMap<readonly GatewayProvider[], Map<string, string>>();
const memberEffortOptionsCache = new Map<string, { value: string; label: string }[]>();

function getProviderNamesMap(
  providers: readonly GatewayProvider[] | undefined,
): Map<string, string> {
  if (!providers || providers.length === 0) return EMPTY_PROVIDER_NAMES;
  const cached = providerNamesMapCache.get(providers);
  if (cached) return cached;
  const map = new Map(providers.map((p) => [p.id, p.name]));
  providerNamesMapCache.set(providers, map);
  return map;
}

function getMemberEffortOptions(
  lang: string,
  t: (key: never) => string,
): { value: string; label: string }[] {
  const cached = memberEffortOptionsCache.get(lang);
  if (cached) return cached;
  const options = [
    { value: "__default__", label: t("modelGateway:effort.default" as never) },
    ...REASONING_EFFORTS.map((e) => ({
      value: e,
      label: t(`modelGateway:effort.${e}` as never),
    })),
  ];
  memberEffortOptionsCache.set(lang, options);
  return options;
}

export type RouteGroupDraft = {
  name: string;
  modelSlug: string;
  description: string;
  strategy: RouteStrategy;
  affinityMode: RouteAffinityMode;
  sinkMode: RouteSinkMode;
  firstTokenSec: number;
  patienceSec: number;
  manualMemberRef: string;
  members: RouteMemberInput[];
  contentRouting: RouteContentRouting | undefined;
  allowedProjectIds: string[];
  piiMaskingOverride: string;
};

function areStringListsEqualOrdered(
  a: readonly string[] | undefined,
  b: readonly string[] | undefined,
): boolean {
  const la = a?.length ?? 0;
  const lb = b?.length ?? 0;
  if (la !== lb) return false;
  if (la === 0 || a === b) return true;
  for (let i = 0; i < la; i++) {
    if (a![i] !== b![i]) return false;
  }
  return true;
}

function areStringListsEqualUnordered(a: readonly string[], b: readonly string[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  if (a.length === 0) return true;
  let sameOrder = true;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) {
      sameOrder = false;
      break;
    }
  }
  if (sameOrder) return true;
  const counts = new Map<string, number>();
  for (const item of a) counts.set(item, (counts.get(item) ?? 0) + 1);
  for (const item of b) {
    const left = counts.get(item);
    if (!left) return false;
    if (left === 1) counts.delete(item);
    else counts.set(item, left - 1);
  }
  return counts.size === 0;
}

function areDraftMembersEqual(
  a: readonly RouteMemberInput[],
  b: readonly RouteMemberInput[],
): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const ma = a[i]!;
    const mb = b[i]!;
    if (ma === mb) continue;
    if (
      (ma.id ?? "") !== (mb.id ?? "") ||
      ma.provider_id !== mb.provider_id ||
      ma.backend_model !== mb.backend_model ||
      (ma.backend_route_ref || "") !== (mb.backend_route_ref || "") ||
      ma.protocol !== mb.protocol ||
      (ma.weight ?? 1) !== (mb.weight ?? 1) ||
      (ma.enabled !== false) !== (mb.enabled !== false) ||
      (ma.reasoning_effort ?? "") !== (mb.reasoning_effort ?? "")
    ) {
      return false;
    }
  }
  return true;
}

function areContentRulesEqual(
  a: readonly RouteContentRule[] | undefined,
  b: readonly RouteContentRule[] | undefined,
): boolean {
  if (a === b) return true;
  const la = a?.length ?? 0;
  const lb = b?.length ?? 0;
  if (la !== lb) return false;
  for (let i = 0; i < la; i++) {
    const ra = a![i]!;
    const rb = b![i]!;
    if (ra === rb) continue;
    if (
      ra.name !== rb.name ||
      ra.target_member_index !== rb.target_member_index ||
      ra.target_member_ref !== rb.target_member_ref ||
      ra.has_tools !== rb.has_tools ||
      ra.has_images !== rb.has_images ||
      ra.min_message_chars !== rb.min_message_chars ||
      ra.max_message_chars !== rb.max_message_chars ||
      ra.reasoning_effort !== rb.reasoning_effort ||
      !areStringListsEqualOrdered(ra.keywords, rb.keywords)
    ) {
      return false;
    }
  }
  return true;
}

function hasActiveContentRouting(cr: RouteContentRouting | undefined): cr is RouteContentRouting {
  return Boolean(cr && ((cr.rules?.length ?? 0) > 0 || cr.decision_model));
}

function isContentRoutingEqual(
  a: RouteContentRouting | undefined,
  b: RouteContentRouting | undefined,
): boolean {
  if (a === b) return true;
  const activeA = hasActiveContentRouting(a);
  const activeB = hasActiveContentRouting(b);
  if (!activeA && !activeB) return true;
  if (!activeA || !activeB) return false;
  const da = a.decision_model;
  const db = b.decision_model;
  if (da !== db) {
    if (
      !da ||
      !db ||
      da.provider_id !== db.provider_id ||
      da.backend_model !== db.backend_model ||
      da.protocol !== db.protocol ||
      da.timeout_ms !== db.timeout_ms
    ) {
      return false;
    }
  }
  return areContentRulesEqual(a.rules, b.rules);
}

export function isRouteGroupDraftEqual(a: RouteGroupDraft, b: RouteGroupDraft): boolean {
  if (a === b) return true;
  if (
    a.name.trim() !== b.name.trim() ||
    a.modelSlug.trim() !== b.modelSlug.trim() ||
    a.description.trim() !== b.description.trim() ||
    a.strategy !== b.strategy ||
    a.affinityMode !== b.affinityMode ||
    a.sinkMode !== b.sinkMode ||
    a.firstTokenSec !== b.firstTokenSec ||
    a.patienceSec !== b.patienceSec ||
    (a.strategy === "manual" ? a.manualMemberRef : "") !==
      (b.strategy === "manual" ? b.manualMemberRef : "") ||
    a.piiMaskingOverride !== b.piiMaskingOverride
  ) {
    return false;
  }
  return (
    areDraftMembersEqual(a.members, b.members) &&
    isContentRoutingEqual(a.contentRouting, b.contentRouting) &&
    areStringListsEqualUnordered(a.allowedProjectIds, b.allowedProjectIds)
  );
}

type MemberRowActions = {
  toggleEnabled: (idx: number, checked: boolean) => void;
  pickManual: (memberId: string) => void;
  changeWeightDraft: (idx: number, key: string, raw: string) => void;
  changeEffort: (idx: number, value: string) => void;
  moveMember: (from: number, to: number) => void;
  removeMemberAt: (idx: number) => void;
};

type MemberEditorRowProps = {
  idx: number;
  isFirst: boolean;
  isLast: boolean;
  member: RouteMemberInput;
  memberRowKey: string;
  providerName: string;
  strategy: RouteStrategy;
  weightDraft: string | undefined;
  weightInvalid: boolean;
  weightPct: number | null;
  isManualSelected: boolean;
  effortOptions: readonly { value: string; label: string }[];
  actionsRef: RefObject<MemberRowActions>;
};

const MemberEditorRow = memo(function MemberEditorRow({
  idx,
  isFirst,
  isLast,
  member: m,
  memberRowKey,
  providerName,
  strategy,
  weightDraft,
  weightInvalid,
  weightPct,
  isManualSelected,
  effortOptions,
  actionsRef,
}: MemberEditorRowProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const isEnabled = m.enabled !== false;
  const weight = m.weight ?? 1;

  return (
    <div
      className={cn(
        "flex flex-wrap items-center justify-between gap-2 px-3 py-2.5",
        !isEnabled && "opacity-55",
      )}
    >
      <div className="flex min-w-0 items-center gap-2.5">
        <Switch
          aria-label={`${m.backend_model} ${t("modelGateway:models.fields.enabled")}`}
          checked={isEnabled}
          onCheckedChange={(checked) => actionsRef.current.toggleEnabled(idx, checked)}
        />
        <div className="flex min-w-0 flex-col">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="truncate font-mono text-xs font-medium">{m.backend_model}</span>
            <Badge variant="secondary" className="h-4 px-1.5 text-xs">
              {m.protocol}
            </Badge>
            {!isEnabled ? (
              <Badge variant="outline" className="h-4 px-1.5 text-xs">
                {t("modelGateway:routeEditor.memberDisabledTag")}
              </Badge>
            ) : null}
          </div>
          <span className="truncate text-xs text-muted-foreground">
            {providerName}
            {m.backend_route_ref ? ` / ${m.backend_route_ref}` : ""}
          </span>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-1.5">
        {strategy === "manual" && isEnabled ? (
          <Button
            type="button"
            size="sm"
            variant={isManualSelected ? "default" : "outline"}
            className="h-7 px-2 text-xs"
            disabled={!m.id}
            onClick={() => m.id && actionsRef.current.pickManual(m.id)}
          >
            {isManualSelected ? <CheckIcon data-icon="inline-start" /> : null}
            {isManualSelected
              ? t("modelGateway:routeEditor.manualActive")
              : t("modelGateway:routeEditor.manualPick")}
          </Button>
        ) : null}

        {strategy === "weighted" ? (
          <div className="flex items-center gap-1">
            <Input
              type="number"
              min={1}
              max={MAX_ROUTE_WEIGHT}
              aria-label={t("modelGateway:members.weightLabel", { n: idx + 1 })}
              aria-invalid={isEnabled && weightInvalid}
              className="h-7 w-16 text-xs tabular-nums"
              value={weightDraft ?? String(weight)}
              onChange={(e) =>
                actionsRef.current.changeWeightDraft(idx, memberRowKey, e.target.value)
              }
            />
            {weightPct !== null ? (
              <span className="w-11 text-right text-xs text-muted-foreground tabular-nums">
                {t("modelGateway:routeEditor.weightShare", { pct: weightPct })}
              </span>
            ) : null}
          </div>
        ) : null}

        <OptionSelect
          label={t("modelGateway:effort.label")}
          value={m.reasoning_effort ?? "__default__"}
          className="h-7 w-28 text-xs"
          options={effortOptions as { value: string; label: string }[]}
          onChange={(v) => actionsRef.current.changeEffort(idx, v)}
        />

        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={t("modelGateway:members.moveUp", { n: idx + 1 })}
          disabled={isFirst}
          onClick={() => actionsRef.current.moveMember(idx, idx - 1)}
        >
          <ChevronUpIcon className="size-3.5" />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={t("modelGateway:members.moveDown", { n: idx + 1 })}
          disabled={isLast}
          onClick={() => actionsRef.current.moveMember(idx, idx + 1)}
        >
          <ChevronDownIcon className="size-3.5" />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={t("modelGateway:members.remove", { n: idx + 1 })}
          onClick={() => actionsRef.current.removeMemberAt(idx)}
        >
          <XIcon className="size-3.5" />
        </Button>
      </div>
    </div>
  );
});

function TimeoutPresetField({
  id,
  label,
  hint,
  presets,
  max,
  value,
  draft,
  placeholder,
  unitLabel,
  onValueChange,
  onDraftChange,
}: {
  id: string;
  label: string;
  hint: string;
  presets: readonly { value: number; label: string }[];
  max: number;
  value: number;
  draft: string | null;
  placeholder: string;
  unitLabel: string;
  onValueChange: (next: number) => void;
  onDraftChange: (next: string | null) => void;
}) {
  return (
    <div className="flex flex-col gap-1.5">
      <Label htmlFor={id} className="text-xs">
        {label}
      </Label>
      <div className="flex flex-wrap items-center gap-2">
        <ToggleGroup
          value={presets.some((p) => p.value === value) ? [String(value)] : []}
          onValueChange={(vals) => {
            if (vals[0] !== undefined) {
              onValueChange(Number.parseInt(vals[0], 10));
              onDraftChange(null);
            }
          }}
          variant="outline"
          size="sm"
          spacing={1}
        >
          {presets.map((p) => (
            <ToggleGroupItem key={p.value} value={String(p.value)}>
              {p.label}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <div className="flex items-center gap-1.5">
          <Input
            id={id}
            type="number"
            min={0}
            max={max}
            aria-label={`${label} (${unitLabel})`}
            className="h-8 w-24 text-xs tabular-nums"
            placeholder={placeholder}
            value={draft ?? String(value)}
            onChange={(e) => {
              const raw = e.target.value;
              onDraftChange(raw);
              const parsed = Number.parseInt(raw, 10);
              if (!Number.isNaN(parsed)) {
                onValueChange(Math.min(max, Math.max(0, parsed)));
              }
            }}
            onBlur={() => {
              if (draft === null) return;
              const parsed = Number.parseInt(draft, 10);
              onValueChange(Number.isNaN(parsed) ? 0 : Math.min(max, Math.max(0, parsed)));
              onDraftChange(null);
            }}
          />
          <span className="text-xs text-muted-foreground">{unitLabel}</span>
        </div>
      </div>
      <p className="text-xs text-muted-foreground">{hint}</p>
    </div>
  );
}

type RouteGroupEditorSheetProps = {
  tenant: string;
  initial: RouteGroup | null;
  onClose: () => void;
  onSaved?: (group: RouteGroup) => void;
};

export function RouteGroupEditorSheet({
  tenant,
  initial,
  onClose,
  onSaved,
}: RouteGroupEditorSheetProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const editing = initial !== null;
  const [expectedVersion] = useState(initial?.draft_version ?? 0);

  const [name, setName] = useState(initial?.name ?? "");
  const [modelSlug, setModelSlug] = useState(initial?.model_slug ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [strategy, setStrategy] = useState<RouteStrategy>(initial?.strategy ?? "order");
  const [affinityMode, setAffinityMode] = useState<RouteAffinityMode>(
    initial?.affinity_mode ?? "session",
  );
  const [sinkMode, setSinkMode] = useState<RouteSinkMode>(initial?.sink_mode ?? "sink");
  const [firstTokenSec, setFirstTokenSec] = useState<number>(initial?.first_token_timeout_sec ?? 0);
  const [firstTokenDraft, setFirstTokenDraft] = useState<string | null>(null);
  const [patienceSec, setPatienceSec] = useState<number>(initial?.patience_sec ?? 0);
  const [patienceDraft, setPatienceDraft] = useState<string | null>(null);
  const [manualMemberRef, setManualMemberRef] = useState<string>(initial?.manual_member_ref ?? "");
  const [members, setMembers] = useState<RouteMemberInput[]>(() =>
    (initial?.members ?? []).map((m) => {
      const inp = toMemberInput(m);
      return inp.id ? inp : { ...inp, id: nextDraftMemberId() };
    }),
  );
  const [weightDrafts, setWeightDrafts] = useState<Record<string, string>>({});
  const [droppedRulesCount, setDroppedRulesCount] = useState(0);
  const [contentRouting, setContentRouting] = useState<RouteContentRouting | undefined>(
    initial?.content_routing,
  );
  const [allowedProjectIds, setAllowedProjectIds] = useState<string[]>(
    initial?.allowed_project_ids ?? [],
  );
  const [scopeValid, setScopeValid] = useState(true);
  const [piiMaskingOverride, setPiiMaskingOverride] = useState<"inherit" | "force_on" | "bypass">(
    initial?.pii_masking_override ?? "inherit",
  );
  const [showMoreStrategies, setShowMoreStrategies] = useState(() =>
    ADVANCED_ROUTE_STRATEGIES.includes(initial?.strategy ?? "order"),
  );
  const visibleStrategies = showMoreStrategies
    ? [...CORE_ROUTE_STRATEGIES, ...ADVANCED_ROUTE_STRATEGIES]
    : CORE_ROUTE_STRATEGIES;
  const [showAdvanced, setShowAdvanced] = useState(
    Boolean(
      (initial?.affinity_mode && initial.affinity_mode !== "session") ||
      (initial?.sink_mode && initial.sink_mode !== "sink") ||
      (initial?.first_token_timeout_sec ?? 0) > 0 ||
      (initial?.patience_sec ?? 0) > 0 ||
      (initial?.allowed_project_ids.length ?? 0) > 0 ||
      (initial?.pii_masking_override && initial.pii_masking_override !== "inherit"),
    ),
  );
  const [error, setError] = useState<unknown>(null);
  const [visibleMemberLimit, setVisibleMemberLimit] = useState(MEMBERS_PAGE_SIZE);
  const [memberPickerMounted, setMemberPickerMounted] = useState(false);

  const draft: RouteGroupDraft = {
    name,
    modelSlug,
    description,
    strategy,
    affinityMode,
    sinkMode,
    firstTokenSec,
    patienceSec,
    manualMemberRef,
    members,
    contentRouting,
    allowedProjectIds,
    piiMaskingOverride,
  };
  const [baselineDraft] = useState<RouteGroupDraft>(() => draft);
  const isDirty = !isRouteGroupDraftEqual(draft, baselineDraft);

  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const tenantDetail = useQuery(tenantQuery(tenant));
  const contentRoutingOff =
    tenantDetail.isSuccess && !tenantDetail.data?.security_policy.model_gateway_content_routing;
  const providerNames = getProviderNamesMap(providersQuery.data);
  const effortOptions = getMemberEffortOptions(
    i18n.language,
    t as unknown as (key: never) => string,
  );
  const hasContentRouting = Boolean(
    contentRouting?.rules?.length || contentRouting?.decision_model?.provider_id,
  );

  const renamingPublished =
    Boolean(initial?.published_revision_id) && modelSlug.trim() !== (initial?.model_slug ?? "");

  const memberKey = (m: RouteMemberInput, idx: number) =>
    m.id || `${idx}:${m.provider_id}:${m.backend_model}:${m.protocol}`;

  const enabledMembers = members.filter((m) => m.enabled !== false);
  const totalWeight = enabledMembers.reduce((sum, m) => sum + (m.weight ?? 1), 0);
  const memberWeightValid = (m: RouteMemberInput, idx: number): boolean => {
    const raw = weightDrafts[memberKey(m, idx)];
    if (raw !== undefined) {
      const trimmed = raw.trim();
      if (!/^\d+$/.test(trimmed)) return false;
      return validWeight(Number.parseInt(trimmed, 10));
    }
    return validWeight(m.weight);
  };
  const weightsValid =
    strategy !== "weighted" ||
    members.every((m, idx) => m.enabled === false || memberWeightValid(m, idx));

  const syncRulesAfterReorder = (
    prevMembers: RouteMemberInput[],
    nextMembers: RouteMemberInput[],
  ) => {
    if (!contentRouting?.rules?.length) return;
    const nextRules = contentRouting.rules.map((r) => {
      const refId = r.target_member_ref || prevMembers[r.target_member_index]?.id;
      if (refId) {
        const newIdx = nextMembers.findIndex((m) => m.id === refId);
        if (newIdx >= 0) return { ...r, target_member_index: newIdx, target_member_ref: refId };
      }
      return r;
    });
    setContentRouting({ ...contentRouting, rules: nextRules });
  };

  const moveMember = (from: number, to: number) => {
    const prev = members;
    const next = [...members];
    const [item] = next.splice(from, 1);
    if (item) next.splice(to, 0, item);
    setMembers(next);
    syncRulesAfterReorder(prev, next);
  };

  const removeMemberAt = (idx: number) => {
    const removed = members[idx];
    const removedId = removed?.id;
    const nextMembers = members.filter((_, j) => j !== idx);
    setMembers(nextMembers);
    if (removed) {
      const k = memberKey(removed, idx);
      setWeightDrafts((prev) => {
        if (!(k in prev)) return prev;
        const copy = { ...prev };
        delete copy[k];
        return copy;
      });
    }
    if (removedId && manualMemberRef === removedId) {
      setManualMemberRef("");
    }
    if (contentRouting?.rules?.length) {
      let dropped = 0;
      const nextRules = contentRouting.rules
        .filter((r) => {
          const matches =
            removedId && r.target_member_ref
              ? r.target_member_ref === removedId
              : r.target_member_index === idx;
          if (matches) dropped += 1;
          return !matches;
        })
        .map((r) => {
          if (r.target_member_ref) {
            const newIdx = nextMembers.findIndex((m) => m.id === r.target_member_ref);
            if (newIdx >= 0) return { ...r, target_member_index: newIdx };
          }
          if (r.target_member_index > idx) {
            const newIdx = r.target_member_index - 1;
            return {
              ...r,
              target_member_index: newIdx,
              ...(nextMembers[newIdx]?.id ? { target_member_ref: nextMembers[newIdx].id } : {}),
            };
          }
          return r;
        });
      if (dropped > 0) {
        setDroppedRulesCount((c) => c + dropped);
      }
      if (nextRules.length === 0 && !contentRouting.decision_model) {
        setContentRouting(undefined);
      } else {
        setContentRouting({
          ...(nextRules.length > 0 ? { rules: nextRules } : {}),
          ...(contentRouting.decision_model
            ? { decision_model: contentRouting.decision_model }
            : {}),
        });
      }
    }
  };

  const toggleMemberEnabled = (idx: number, checked: boolean) => {
    const target = members[idx];
    const nextMembers = members.map((x, j) => (j === idx ? { ...x, enabled: checked } : x));
    setMembers(nextMembers);
    if (!checked && strategy === "manual" && target?.id && manualMemberRef === target.id) {
      const fallback = nextMembers.find((x) => x.enabled !== false);
      setManualMemberRef(fallback?.id ?? "");
    }
  };

  const changeWeightDraft = (idx: number, key: string, raw: string) => {
    setWeightDrafts((prev) => ({ ...prev, [key]: raw }));
    const trimmed = raw.trim();
    if (/^\d+$/.test(trimmed)) {
      const nextW = Number.parseInt(trimmed, 10);
      if (validWeight(nextW)) {
        setMembers((prev) => prev.map((x, j) => (j === idx ? { ...x, weight: nextW } : x)));
      }
    }
  };

  const changeMemberEffort = (idx: number, value: string) => {
    setMembers((prev) =>
      prev.map((x, j) =>
        j === idx
          ? {
              ...x,
              reasoning_effort:
                value === "__default__"
                  ? undefined
                  : (value as RouteMemberInput["reasoning_effort"]),
            }
          : x,
      ),
    );
  };

  const memberActionsRef = useRef<MemberRowActions>({
    toggleEnabled: toggleMemberEnabled,
    pickManual: setManualMemberRef,
    changeWeightDraft,
    changeEffort: changeMemberEffort,
    moveMember,
    removeMemberAt,
  });

  useLayoutEffect(() => {
    memberActionsRef.current = {
      toggleEnabled: toggleMemberEnabled,
      pickManual: setManualMemberRef,
      changeWeightDraft,
      changeEffort: changeMemberEffort,
      moveMember,
      removeMemberAt,
    };
  });

  const visibleMembers =
    members.length > visibleMemberLimit ? members.slice(0, visibleMemberLimit) : members;

  const saveMutation = useApiMutation({
    mutationFn: async (publishNow: boolean) => {
      const trimmedName = name.trim();
      const trimmedSlug = modelSlug.trim();
      if (!trimmedName || trimmedName.length > 100) {
        throw new Error(t("modelGateway:validation.name"));
      }
      if (!MODEL_SLUG_RE.test(trimmedSlug)) {
        throw new Error(t("modelGateway:validation.modelSlug"));
      }
      if (!weightsValid) {
        throw new Error(t("modelGateway:validation.weight"));
      }
      if (strategy !== "manual") {
        const crErr = validateContentRouting(contentRouting);
        if (crErr?.kind === "emptyRule") {
          throw new Error(
            t("modelGateway:routeEditor.validationEmptyRule", { name: crErr.ruleName }),
          );
        }
        if (crErr?.kind === "charRange") {
          throw new Error(
            t("modelGateway:routeEditor.validationCharRange", { name: crErr.ruleName }),
          );
        }
        if (crErr?.kind === "decisionModel") {
          throw new Error(t("modelGateway:routeEditor.validationDecisionModel"));
        }
      }
      const cleanMembers: RouteMemberInput[] = members.map((m) => ({
        ...(m.id ? { id: m.id } : {}),
        provider_id: m.provider_id,
        backend_model: m.backend_model,
        backend_route_ref: m.backend_route_ref || undefined,
        protocol: m.protocol,
        weight: m.weight ?? 1,
        enabled: m.enabled !== false,
        ...(m.reasoning_effort ? { reasoning_effort: m.reasoning_effort } : {}),
      }));

      const commonBody = {
        name: trimmedName,
        model_slug: trimmedSlug,
        description: description.trim(),
        strategy,
        affinity_mode: affinityMode,
        sink_mode: sinkMode,
        first_token_timeout_sec: firstTokenSec,
        patience_sec: patienceSec,
        manual_member_ref: strategy === "manual" ? manualMemberRef : "",
        members: cleanMembers,
        allowed_project_ids: allowedProjectIds,
        pii_masking_override: piiMaskingOverride,
        ...(strategy !== "manual" ? { content_routing: contentRouting ?? { rules: [] } } : {}),
        publish: publishNow,
      };

      if (initial) {
        return api.modelRouteGroups.update({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { route_group: initial.id },
          body: {
            ...commonBody,
            expected_version: expectedVersion,
          },
        });
      }
      return api.modelRouteGroups.create({
        headers: { "X-OpenGent-Tenant": tenant },
        body: commonBody,
      });
    },
    invalidate: [
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
      modelGatewayKeys.policies(tenant),
      modelKeyKeys.tenantAll(tenant),
      ...(initial
        ? [
            modelGatewayKeys.routeGroup(tenant, initial.id),
            modelGatewayKeys.revisions(tenant, initial.id),
          ]
        : []),
    ],
    success: (_res, publishNow) =>
      publishNow
        ? t("modelGateway:routeEditor.publishedSuccess")
        : initial
          ? t("modelGateway:routeGroups.updated")
          : t("modelGateway:routeGroups.created"),
    toastError: false,
    onSuccess: (group) => {
      onSaved?.(group);
      onClose();
    },
  });

  const sinkable = isSinkableStrategy(strategy);
  const closeGuard = useDirtyGuard({ dirty: isDirty, onClose, blocked: saveMutation.isPending });

  return (
    <Sheet open onOpenChange={closeGuard.onOpenChange}>
      <SheetContent
        showCloseButton={false}
        className="flex h-full w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-3xl"
      >
        <SheetHeader className="border-b px-6 py-4">
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-2.5">
              <div className="flex size-8 items-center justify-center rounded-lg border bg-muted/50">
                <RouteIcon className="size-4" />
              </div>
              <SheetTitle className="text-sm font-medium">
                {editing
                  ? t("modelGateway:routeEditor.editTitle", { name: initial.name })
                  : t("modelGateway:routeEditor.createTitle")}
              </SheetTitle>
            </div>
            {editing ? (
              <Badge variant="outline" className="font-mono tabular-nums">
                {t("modelGateway:routeGroups.version", { n: expectedVersion })}
              </Badge>
            ) : null}
          </div>
        </SheetHeader>

        <div className="flex-1 overflow-y-auto px-6 py-5">
          <div className="flex flex-col gap-6">
            {error ? (
              <ErrorAlert
                error={error}
                message={
                  error instanceof Error && !("code" in error)
                    ? error.message
                    : gatewayErrorMessage(error, "publish")
                }
              />
            ) : null}

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mrg-ed-name">{t("modelGateway:routeGroups.fields.name")}</Label>
                <Input
                  id="mrg-ed-name"
                  autoFocus={!editing}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder={t("modelGateway:routeEditor.namePlaceholder")}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mrg-ed-slug">{t("modelGateway:routeGroups.fields.slug")}</Label>
                <Input
                  id="mrg-ed-slug"
                  className="font-mono"
                  value={modelSlug}
                  onChange={(e) => setModelSlug(e.target.value)}
                  placeholder="claude-sonnet"
                />
              </div>
            </div>

            {renamingPublished ? (
              <Alert data-testid="route-group-rename-warning">
                <TriangleAlertIcon />
                <AlertTitle>{t("modelGateway:routeGroups.renameWarningTitle")}</AlertTitle>
                <AlertDescription>
                  {t("modelGateway:routeGroups.renameWarning", { slug: initial?.model_slug })}
                </AlertDescription>
              </Alert>
            ) : null}

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="mrg-ed-desc">
                {t("modelGateway:routeGroups.fields.description")}
              </Label>
              <Textarea
                id="mrg-ed-desc"
                rows={2}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </div>

            <div className="flex flex-col gap-2">
              <Label>{t("modelGateway:routeEditor.routingMode")}</Label>
              <ToggleGroup
                value={[strategy]}
                onValueChange={(vals) => {
                  const next = vals[0] as RouteStrategy | undefined;
                  if (next) {
                    setStrategy(next);
                    if (next === "manual" && !manualMemberRef && enabledMembers[0]?.id) {
                      setManualMemberRef(enabledMembers[0].id);
                    }
                  }
                }}
                variant="outline"
                size="sm"
                spacing={1}
                className="w-full flex-wrap"
              >
                {visibleStrategies.map((s) => (
                  <ToggleGroupItem key={s} value={s}>
                    {t(`modelGateway:strategies.${s}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <div>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="-ml-2 h-7 text-xs text-muted-foreground"
                  onClick={() => setShowMoreStrategies((v) => !v)}
                >
                  {showMoreStrategies ? (
                    <ChevronDownIcon data-icon="inline-start" />
                  ) : (
                    <ChevronRightIcon data-icon="inline-start" />
                  )}
                  {showMoreStrategies
                    ? t("modelGateway:routeEditor.hideMoreStrategies")
                    : t("modelGateway:routeEditor.showMoreStrategies")}
                </Button>
              </div>
              <p className="rounded-md bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                {t(`modelGateway:strategyHints.${strategy}`)}
              </p>
            </div>

            <div className="flex flex-col gap-2.5">
              <div className="flex items-center justify-between gap-2">
                <Label>
                  {t("modelGateway:routeEditor.membersTitle")} ({members.length}/{MAX_MEMBERS})
                </Label>
                {memberPickerMounted ? (
                  <LazyPanelBoundary
                    load={loadMemberModelPicker}
                    fallback={
                      <Button type="button" variant="outline" size="sm" disabled>
                        <Spinner data-icon="inline-start" />
                        {t("modelGateway:members.add")}
                      </Button>
                    }
                    componentProps={{
                      tenant,
                      existing: members,
                      disabled: members.length >= MAX_MEMBERS,
                      defaultOpen: true,
                      onAdd: (m) => {
                        const withId: RouteMemberInput = m.id
                          ? m
                          : { ...m, id: nextDraftMemberId() };
                        setMembers((prev) => {
                          const next = [...prev, withId];
                          if (next.length > visibleMemberLimit) {
                            setVisibleMemberLimit(next.length);
                          }
                          return next;
                        });
                        if (strategy === "manual" && !manualMemberRef && withId.id) {
                          setManualMemberRef(withId.id);
                        }
                      },
                    }}
                  />
                ) : (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={members.length >= MAX_MEMBERS}
                    onClick={() => setMemberPickerMounted(true)}
                  >
                    <PlusIcon data-icon="inline-start" />
                    {t("modelGateway:members.add")}
                  </Button>
                )}
              </div>

              {members.length === 0 ? (
                <p className="rounded-lg bg-muted/30 px-3 py-5 text-center text-xs text-muted-foreground">
                  {t("modelGateway:members.emptyDescription")}
                </p>
              ) : (
                <div className="flex flex-col gap-2">
                  <div className="divide-y rounded-lg bg-muted/25">
                    {visibleMembers.map((m, idx) => {
                      const isEnabled = m.enabled !== false;
                      const weight = m.weight ?? 1;
                      const pct =
                        strategy === "weighted" && isEnabled && totalWeight > 0
                          ? Math.round((weight / totalWeight) * 100)
                          : null;
                      const isManualSelected =
                        strategy === "manual" &&
                        isEnabled &&
                        ((manualMemberRef && m.id === manualMemberRef) ||
                          (!manualMemberRef && enabledMembers[0] === m));
                      const rowKey = memberKey(m, idx);
                      return (
                        <MemberEditorRow
                          key={`${m.id ?? idx}-${m.provider_id}-${m.backend_model}-${m.protocol}`}
                          idx={idx}
                          isFirst={idx === 0}
                          isLast={idx === members.length - 1}
                          member={m}
                          memberRowKey={rowKey}
                          providerName={providerNames.get(m.provider_id) ?? m.provider_id}
                          strategy={strategy}
                          weightDraft={weightDrafts[rowKey]}
                          weightInvalid={!memberWeightValid(m, idx)}
                          weightPct={pct}
                          isManualSelected={Boolean(isManualSelected)}
                          effortOptions={effortOptions}
                          actionsRef={memberActionsRef}
                        />
                      );
                    })}
                  </div>
                  {members.length > visibleMembers.length ? (
                    <div
                      data-testid="route-editor-members-more"
                      className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
                    >
                      <span className="tabular-nums">
                        {t("common:table.showingOf", {
                          shown: visibleMembers.length,
                          total: members.length,
                        })}
                      </span>
                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        onClick={() => setVisibleMemberLimit((n) => n + MEMBERS_PAGE_SIZE)}
                      >
                        {t("common:actions.showMore")}
                      </Button>
                    </div>
                  ) : null}
                </div>
              )}
            </div>

            <div className="border-t pt-4">
              {droppedRulesCount > 0 ? (
                <Alert className="mb-3">
                  <TriangleAlertIcon className="text-warning-foreground" />
                  <AlertDescription>
                    {t("modelGateway:routeEditor.droppedRulesNotice", {
                      count: droppedRulesCount,
                    })}
                  </AlertDescription>
                </Alert>
              ) : null}
              {strategy === "manual" ? (
                <p className="rounded-md bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                  {t("modelGateway:routeEditor.manualPausedNotice")}
                </p>
              ) : contentRoutingOff && !hasContentRouting ? (
                <div
                  data-testid="content-routing-disabled-notice"
                  className="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-muted/30 px-3.5 py-2.5 text-xs"
                >
                  <div className="flex min-w-0 flex-col gap-0.5">
                    <span className="font-medium text-foreground">
                      {t("modelGateway:routeEditor.contentRoutingOffTitle")}
                    </span>
                    <span className="text-muted-foreground">
                      {t("modelGateway:routeEditor.contentRoutingOffDesc")}
                    </span>
                  </div>
                  <GatewaySettingsButton
                    tenant={tenant}
                    focusSection="protection"
                    label={t("modelGateway:policyOffNotice.action")}
                    variant="outline"
                    size="sm"
                  />
                </div>
              ) : (
                <AdvancedSection
                  title={t("modelGateway:routeEditor.contentRoutingSectionTitle")}
                  badge={
                    contentRouting?.rules?.length
                      ? t("modelGateway:routeEditor.rulesCount", {
                          count: contentRouting.rules.length,
                        })
                      : undefined
                  }
                  borderless
                  defaultOpen={hasContentRouting}
                  testId="route-content-routing-section"
                >
                  <LazyPanelBoundary
                    load={loadContentRoutingEditor}
                    componentProps={{
                      tenant,
                      members,
                      providerNames,
                      value: contentRouting,
                      onChange: setContentRouting,
                    }}
                  />
                </AdvancedSection>
              )}
            </div>

            <div className="border-t pt-3">
              <button
                type="button"
                className="flex items-center gap-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
                onClick={() => setShowAdvanced((v) => !v)}
              >
                <span>{t("modelGateway:routeEditor.advanced")}</span>
                {showAdvanced ? (
                  <ChevronDownIcon className="size-3.5" />
                ) : (
                  <ChevronRightIcon className="size-3.5" />
                )}
              </button>

              {showAdvanced ? (
                <div className="mt-3 flex flex-col gap-5 rounded-lg bg-muted/25 p-4">
                  <div className="flex flex-col gap-1.5">
                    <Label className="text-xs">{t("modelGateway:affinity.label")}</Label>
                    <ToggleGroup
                      value={[affinityMode]}
                      onValueChange={(vals) => {
                        const next = vals[0] as RouteAffinityMode | undefined;
                        if (next) setAffinityMode(next);
                      }}
                      variant="outline"
                      size="sm"
                      spacing={1}
                      className="flex-wrap"
                    >
                      {AFFINITY_MODES.map((m) => (
                        <ToggleGroupItem key={m} value={m}>
                          {t(`modelGateway:affinity.${m}`)}
                        </ToggleGroupItem>
                      ))}
                    </ToggleGroup>
                    <p className="text-xs text-muted-foreground">
                      {t(`modelGateway:affinityHints.${affinityMode}`)}
                    </p>
                  </div>

                  {sinkable ? (
                    <div className="flex flex-col gap-1.5">
                      <Label className="text-xs">{t("modelGateway:sink.label")}</Label>
                      <ToggleGroup
                        value={[sinkMode]}
                        onValueChange={(vals) => {
                          const next = vals[0] as RouteSinkMode | undefined;
                          if (next) setSinkMode(next);
                        }}
                        variant="outline"
                        size="sm"
                        spacing={1}
                      >
                        {SINK_MODES.map((s) => (
                          <ToggleGroupItem key={s} value={s}>
                            {t(`modelGateway:sink.${s}`)}
                          </ToggleGroupItem>
                        ))}
                      </ToggleGroup>
                      <p className="text-xs text-muted-foreground">
                        {t(`modelGateway:sinkHints.${sinkMode}`)}
                      </p>
                    </div>
                  ) : null}

                  <TimeoutPresetField
                    id="mrg-first-token-sec"
                    label={t("modelGateway:firstToken.label")}
                    hint={t("modelGateway:firstToken.hint")}
                    presets={[
                      { value: 0, label: t("modelGateway:firstToken.wait") },
                      { value: 30, label: t("modelGateway:firstToken.s30") },
                      { value: 60, label: t("modelGateway:firstToken.m1") },
                      { value: 120, label: t("modelGateway:firstToken.m2") },
                    ]}
                    max={MAX_FIRST_TOKEN_SEC}
                    value={firstTokenSec}
                    draft={firstTokenDraft}
                    placeholder={t("modelGateway:firstToken.custom")}
                    unitLabel={t("modelGateway:routeEditor.unitSeconds")}
                    onValueChange={setFirstTokenSec}
                    onDraftChange={setFirstTokenDraft}
                  />

                  <TimeoutPresetField
                    id="mrg-patience-sec"
                    label={t("modelGateway:patience.label")}
                    hint={t("modelGateway:patience.hint")}
                    presets={[
                      { value: 0, label: t("modelGateway:patience.off") },
                      { value: 60, label: t("modelGateway:patience.m1") },
                      { value: 120, label: t("modelGateway:patience.m2") },
                      { value: 240, label: t("modelGateway:patience.m4") },
                    ]}
                    max={MAX_PATIENCE_SEC}
                    value={patienceSec}
                    draft={patienceDraft}
                    placeholder={t("modelGateway:patience.custom")}
                    unitLabel={t("modelGateway:routeEditor.unitSeconds")}
                    onValueChange={setPatienceSec}
                    onDraftChange={setPatienceDraft}
                  />

                  <div className="flex flex-col gap-1.5 border-t pt-3">
                    <Label className="text-xs">{t("modelGateway:piiOverride.label")}</Label>
                    <OptionSelect
                      label={t("modelGateway:piiOverride.label")}
                      value={piiMaskingOverride}
                      options={[
                        { value: "inherit", label: t("modelGateway:piiOverride.inherit") },
                        { value: "force_on", label: t("modelGateway:piiOverride.force_on") },
                        { value: "bypass", label: t("modelGateway:piiOverride.bypass") },
                      ]}
                      onChange={(v) =>
                        setPiiMaskingOverride(v as "inherit" | "force_on" | "bypass")
                      }
                    />
                    <p className="text-xs text-muted-foreground">
                      {t("modelGateway:piiOverride.hint")}
                    </p>
                  </div>

                  <div className="flex flex-col gap-1.5 border-t pt-3">
                    <Label className="text-xs">{t("modelGateway:projects.title")}</Label>
                    <ProjectScopePicker
                      tenant={tenant}
                      idPrefix="mrg-ed-project"
                      label={t("modelGateway:projects.title")}
                      value={allowedProjectIds}
                      onChange={setAllowedProjectIds}
                      onValidChange={setScopeValid}
                    />
                  </div>
                </div>
              ) : null}
            </div>
          </div>
        </div>

        <SheetFooter className="flex-row items-center justify-end gap-2 border-t px-6 py-3.5">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={saveMutation.isPending}
            onClick={closeGuard.requestClose}
          >
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={!scopeValid || saveMutation.isPending}
            onClick={() => {
              setError(null);
              saveMutation.mutate(false, { onError: setError });
            }}
          >
            {t("modelGateway:routeEditor.saveDraftOnly")}
          </Button>
          <Button
            type="button"
            size="sm"
            title={
              initial?.status === "disabled"
                ? t("modelGateway:routeEditor.disabledPublishHint")
                : undefined
            }
            disabled={
              !scopeValid ||
              saveMutation.isPending ||
              enabledMembers.length === 0 ||
              initial?.status === "disabled"
            }
            onClick={() => {
              setError(null);
              saveMutation.mutate(true, { onError: setError });
            }}
          >
            {saveMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("modelGateway:routeEditor.saveAndPublish")}
          </Button>
        </SheetFooter>
      </SheetContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Sheet>
  );
}
