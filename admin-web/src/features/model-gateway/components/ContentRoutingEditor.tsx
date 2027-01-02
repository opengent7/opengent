import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ChevronDownIcon,
  ChevronUpIcon,
  PlusIcon,
  Trash2Icon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { memo, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allCatalogEntriesQuery,
  allGatewayProvidersQuery,
  type CatalogEntry,
  type GatewayProvider,
  MAX_DECISION_TIMEOUT_MS,
  MIN_DECISION_TIMEOUT_MS,
  POLICY_EFFORTS,
  type Protocol,
  type RouteContentRouting,
  type RouteContentRule,
  type RouteMemberInput,
} from "~/features/model-gateway/api";
import { tenantQuery } from "~/features/tenants/api";

export type ContentRoutingValidationError =
  | { kind: "emptyRule"; ruleName: string }
  | { kind: "charRange"; ruleName: string }
  | { kind: "decisionModel" };

export function validateContentRouting(
  cr: RouteContentRouting | undefined,
): ContentRoutingValidationError | null {
  if (!cr) return null;
  for (const r of cr.rules ?? []) {
    const hasCondition =
      r.has_tools !== undefined ||
      r.has_images !== undefined ||
      r.min_message_chars !== undefined ||
      r.max_message_chars !== undefined ||
      (r.keywords?.some((kw) => kw.trim() !== "") ?? false);
    if (!hasCondition) {
      return { kind: "emptyRule", ruleName: r.name || "rule" };
    }
    if (
      r.min_message_chars !== undefined &&
      r.max_message_chars !== undefined &&
      r.min_message_chars > r.max_message_chars
    ) {
      return { kind: "charRange", ruleName: r.name || "rule" };
    }
  }
  if (cr.decision_model?.provider_id && !cr.decision_model.backend_model?.trim()) {
    return { kind: "decisionModel" };
  }
  return null;
}

type ContentRoutingEditorProps = {
  tenant: string;
  members: readonly RouteMemberInput[];
  providerNames: Map<string, string>;
  value: RouteContentRouting | undefined;
  onChange: (next: RouteContentRouting | undefined) => void;
};

type ConditionKind = "tools" | "images" | "chars" | "keywords";

type SelectOption = { value: string; label: string };

type EnabledDecisionCatalog = {
  options: SelectOption[];
  protocolByModel: Map<string, Protocol>;
};

const enabledCatalogCache = new WeakMap<readonly CatalogEntry[], EnabledDecisionCatalog>();
const nativeProvidersCache = new WeakMap<readonly GatewayProvider[], GatewayProvider[]>();
const memberOptionsCache = new WeakMap<
  readonly RouteMemberInput[],
  WeakMap<Map<string, string>, SelectOption[]>
>();
const memberIndexByIdCache = new WeakMap<readonly RouteMemberInput[], Map<string, number>>();
const effortOptionsCache = new Map<string, SelectOption[]>();
const EMPTY_PROVIDERS: readonly GatewayProvider[] = [];
const RULES_PAGE_SIZE = 20;

function getMemberIndexById(members: readonly RouteMemberInput[]): Map<string, number> {
  const cached = memberIndexByIdCache.get(members);
  if (cached) return cached;
  const map = new Map<string, number>();
  for (let i = 0; i < members.length; i++) {
    const id = members[i]!.id;
    if (id && !map.has(id)) map.set(id, i);
  }
  memberIndexByIdCache.set(members, map);
  return map;
}

function getNativeProviders(
  providers: readonly GatewayProvider[] | undefined,
): readonly GatewayProvider[] {
  if (!providers || providers.length === 0) return EMPTY_PROVIDERS;
  const cached = nativeProvidersCache.get(providers);
  if (cached) return cached;
  const filtered = providers.filter(
    (p) => p.status === "active" && p.provider_kind === "native" && p.plugin_key === "opengent",
  );
  nativeProvidersCache.set(providers, filtered);
  return filtered;
}

function getMemberOptions(
  members: readonly RouteMemberInput[],
  providerNames: Map<string, string>,
): SelectOption[] {
  let byProviderNames = memberOptionsCache.get(members);
  if (!byProviderNames) {
    byProviderNames = new WeakMap();
    memberOptionsCache.set(members, byProviderNames);
  }
  const cached = byProviderNames.get(providerNames);
  if (cached) return cached;
  const computed = members.map((m, i) => ({
    value: String(i),
    label: `#${i + 1} ${providerNames.get(m.provider_id) ?? m.provider_id} / ${m.backend_model}`,
  }));
  byProviderNames.set(providerNames, computed);
  return computed;
}

function getEffortOptions(lang: string, t: (key: never) => string): SelectOption[] {
  const cached = effortOptionsCache.get(lang);
  if (cached) return cached;
  const computed: SelectOption[] = [
    { value: "__default__", label: t("modelGateway:effort.default" as never) },
    ...POLICY_EFFORTS.map((e) => ({
      value: e,
      label: t(`modelGateway:effort.${e}` as never),
    })),
  ];
  effortOptionsCache.set(lang, computed);
  return computed;
}

function getEnabledDecisionCatalog(
  entries: readonly CatalogEntry[] | undefined,
): EnabledDecisionCatalog {
  if (!entries) {
    return { options: [], protocolByModel: new Map() };
  }
  const cached = enabledCatalogCache.get(entries);
  if (cached) return cached;
  const options: SelectOption[] = [];
  const protocolByModel = new Map<string, Protocol>();
  for (const entry of entries) {
    if (!entry.enabled) continue;
    options.push({ value: entry.backend_model, label: entry.backend_model });
    if (!protocolByModel.has(entry.backend_model)) {
      protocolByModel.set(
        entry.backend_model,
        (entry.protocols[0] as Protocol | undefined) ?? "chat",
      );
    }
  }
  const computed = { options, protocolByModel };
  enabledCatalogCache.set(entries, computed);
  return computed;
}

let ruleKeySeq = 0;
function nextRuleKey(): string {
  ruleKeySeq += 1;
  return `cr_${ruleKeySeq}`;
}

function BooleanConditionControl({
  value,
  trueLabel,
  falseLabel,
  groupLabel,
  removeLabel,
  onChange,
  onRemove,
}: {
  value: boolean;
  trueLabel: string;
  falseLabel: string;
  groupLabel: string;
  removeLabel: string;
  onChange: (next: boolean) => void;
  onRemove: () => void;
}) {
  return (
    <div className="inline-flex items-center gap-1 rounded-md border bg-background p-1">
      <ToggleGroup
        variant="outline"
        size="sm"
        aria-label={groupLabel}
        value={[value ? "yes" : "no"]}
        onValueChange={(vals) => {
          if (vals[0] === "yes") onChange(true);
          else if (vals[0] === "no") onChange(false);
        }}
      >
        <ToggleGroupItem value="yes" className="h-6 px-2 text-xs">
          {trueLabel}
        </ToggleGroupItem>
        <ToggleGroupItem value="no" className="h-6 px-2 text-xs">
          {falseLabel}
        </ToggleGroupItem>
      </ToggleGroup>
      <Button
        type="button"
        variant="ghost"
        size="icon-sm"
        className="size-6"
        aria-label={removeLabel}
        onClick={onRemove}
      >
        <XIcon className="size-3" />
      </Button>
    </div>
  );
}

function CharBoundInput({
  id,
  label,
  value,
  onChange,
}: {
  id: string;
  label: string;
  value: number | undefined;
  onChange: (next: number | undefined) => void;
}) {
  return (
    <div className="inline-flex items-center gap-1.5">
      <Label htmlFor={id} className="text-xs text-muted-foreground">
        {label}
      </Label>
      <Input
        id={id}
        type="number"
        min={0}
        className="h-7 w-20 text-xs tabular-nums"
        placeholder="—"
        value={value ?? ""}
        onChange={(e) => {
          if (e.target.value === "") {
            onChange(undefined);
            return;
          }
          const parsed = Number.parseInt(e.target.value, 10);
          if (!Number.isNaN(parsed) && parsed >= 0) {
            onChange(parsed);
          }
        }}
      />
    </div>
  );
}

type RuleActions = {
  updateRule: (idx: number, patch: Partial<RouteContentRule>) => void;
  moveRule: (from: number, to: number) => void;
  removeRule: (idx: number) => void;
  selectMember: (idx: number, memberIdx: number) => void;
};

type ContentRuleCardProps = {
  idx: number;
  isFirst: boolean;
  isLast: boolean;
  rule: RouteContentRule;
  targetIdx: number;
  memberOptions: readonly SelectOption[];
  effortOptions: readonly SelectOption[];
  actionsRef: RefObject<RuleActions>;
};

const ContentRuleCard = memo(function ContentRuleCard({
  idx,
  isFirst,
  isLast,
  rule,
  targetIdx,
  memberOptions,
  effortOptions,
  actionsRef,
}: ContentRuleCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [rawKeywordText, setRawKeywordText] = useState<string | null>(null);
  const [shownChars, setShownChars] = useState(false);
  const [shownKeywords, setShownKeywords] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);

  const hasToolsCond = rule.has_tools !== undefined;
  const hasImagesCond = rule.has_images !== undefined;
  const hasCharsCond =
    shownChars || rule.min_message_chars !== undefined || rule.max_message_chars !== undefined;
  const hasKeywordsCond =
    shownKeywords || rawKeywordText !== null || (rule.keywords?.length ?? 0) > 0;

  const unusedConditions: { kind: ConditionKind; label: string }[] = [
    ...(!hasToolsCond
      ? [{ kind: "tools" as const, label: t("modelGateway:routeEditor.ruleCondTools") }]
      : []),
    ...(!hasImagesCond
      ? [{ kind: "images" as const, label: t("modelGateway:routeEditor.ruleCondImages") }]
      : []),
    ...(!hasCharsCond
      ? [{ kind: "chars" as const, label: t("modelGateway:routeEditor.ruleCondChars") }]
      : []),
    ...(!hasKeywordsCond
      ? [{ kind: "keywords" as const, label: t("modelGateway:routeEditor.ruleCondKeywords") }]
      : []),
  ];

  const anyActiveCondition = hasToolsCond || hasImagesCond || hasCharsCond || hasKeywordsCond;

  const addCondition = (kind: ConditionKind) => {
    setMenuOpen(false);
    if (kind === "tools") {
      actionsRef.current.updateRule(idx, { has_tools: true });
    } else if (kind === "images") {
      actionsRef.current.updateRule(idx, { has_images: true });
    } else if (kind === "chars") {
      setShownChars(true);
      actionsRef.current.updateRule(idx, { min_message_chars: 1000 });
    } else if (kind === "keywords") {
      setShownKeywords(true);
    }
  };

  return (
    <div
      data-testid={`content-rule-row-${idx}`}
      className="flex flex-col gap-2 rounded-lg bg-muted/25 p-3"
    >
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="outline" className="shrink-0 text-xs">
          {t("modelGateway:routeEditor.ruleWhen")}
        </Badge>

        {!anyActiveCondition ? (
          <span className="text-xs text-muted-foreground">
            {t("modelGateway:routeEditor.ruleAnyRequest")}
          </span>
        ) : null}

        {hasToolsCond ? (
          <BooleanConditionControl
            value={Boolean(rule.has_tools)}
            trueLabel={t("modelGateway:routeEditor.ruleHasTools")}
            falseLabel={t("modelGateway:routeEditor.ruleNoTools")}
            groupLabel={t("modelGateway:routeEditor.ruleCondTools")}
            removeLabel={t("modelGateway:routeEditor.ruleRemoveCondition")}
            onChange={(next) => actionsRef.current.updateRule(idx, { has_tools: next })}
            onRemove={() => actionsRef.current.updateRule(idx, { has_tools: undefined })}
          />
        ) : null}

        {hasImagesCond ? (
          <BooleanConditionControl
            value={Boolean(rule.has_images)}
            trueLabel={t("modelGateway:routeEditor.ruleHasImages")}
            falseLabel={t("modelGateway:routeEditor.ruleNoImages")}
            groupLabel={t("modelGateway:routeEditor.ruleCondImages")}
            removeLabel={t("modelGateway:routeEditor.ruleRemoveCondition")}
            onChange={(next) => actionsRef.current.updateRule(idx, { has_images: next })}
            onRemove={() => actionsRef.current.updateRule(idx, { has_images: undefined })}
          />
        ) : null}

        {hasCharsCond ? (
          <div className="inline-flex flex-wrap items-center gap-2 rounded-md border bg-background px-2.5 py-1 text-xs">
            <CharBoundInput
              id={`cr-min-chars-${idx}`}
              label={t("modelGateway:routeEditor.ruleMinChars")}
              value={rule.min_message_chars}
              onChange={(next) => actionsRef.current.updateRule(idx, { min_message_chars: next })}
            />
            <CharBoundInput
              id={`cr-max-chars-${idx}`}
              label={t("modelGateway:routeEditor.ruleMaxChars")}
              value={rule.max_message_chars}
              onChange={(next) => actionsRef.current.updateRule(idx, { max_message_chars: next })}
            />
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              className="size-6"
              aria-label={t("modelGateway:routeEditor.ruleRemoveCondition")}
              onClick={() => {
                setShownChars(false);
                actionsRef.current.updateRule(idx, {
                  min_message_chars: undefined,
                  max_message_chars: undefined,
                });
              }}
            >
              <XIcon className="size-3" />
            </Button>
          </div>
        ) : null}

        {hasKeywordsCond ? (
          <div className="inline-flex items-center gap-1.5 rounded-md border bg-background px-2.5 py-1 text-xs">
            <Label
              htmlFor={`cr-keywords-${idx}`}
              className="shrink-0 text-xs text-muted-foreground"
            >
              {t("modelGateway:routeEditor.ruleKeywords")}
            </Label>
            <Input
              id={`cr-keywords-${idx}`}
              type="text"
              className="h-7 w-40 text-xs"
              placeholder={t("modelGateway:routeEditor.ruleKeywordsPlaceholder")}
              value={rawKeywordText ?? (rule.keywords ?? []).join(", ")}
              onChange={(e) => {
                const raw = e.target.value;
                setRawKeywordText(raw);
                const kws = raw
                  .split(/[,，]/)
                  .map((s) => s.trim())
                  .filter(Boolean);
                actionsRef.current.updateRule(idx, { keywords: kws.length > 0 ? kws : undefined });
              }}
              onBlur={() => setRawKeywordText(null)}
            />
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              className="size-6"
              aria-label={t("modelGateway:routeEditor.ruleRemoveCondition")}
              onClick={() => {
                setShownKeywords(false);
                setRawKeywordText(null);
                actionsRef.current.updateRule(idx, { keywords: undefined });
              }}
            >
              <XIcon className="size-3" />
            </Button>
          </div>
        ) : null}

        {unusedConditions.length > 0 ? (
          <Popover open={menuOpen} onOpenChange={setMenuOpen}>
            <PopoverTrigger
              render={
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 border-dashed px-2 text-xs text-muted-foreground"
                />
              }
            >
              {t("modelGateway:routeEditor.ruleAddCondition")}
            </PopoverTrigger>
            <PopoverContent align="start" className="w-44 p-1">
              <div className="flex flex-col gap-0.5">
                {unusedConditions.map((c) => (
                  <button
                    key={c.kind}
                    type="button"
                    onClick={() => addCondition(c.kind)}
                    className="rounded px-2.5 py-1.5 text-left text-xs transition-colors hover:bg-muted"
                  >
                    {c.label}
                  </button>
                ))}
              </div>
            </PopoverContent>
          </Popover>
        ) : null}

        <div className="ml-auto flex items-center gap-1">
          <Input
            className="h-7 w-28 text-xs"
            value={rule.name}
            placeholder={t("modelGateway:routeEditor.ruleNamePlaceholder")}
            onChange={(e) => actionsRef.current.updateRule(idx, { name: e.target.value })}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={isFirst}
            aria-label={t("modelGateway:routeEditor.moveRuleUp", { n: idx + 1 })}
            onClick={() => actionsRef.current.moveRule(idx, idx - 1)}
          >
            <ChevronUpIcon className="size-3.5" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={isLast}
            aria-label={t("modelGateway:routeEditor.moveRuleDown", { n: idx + 1 })}
            onClick={() => actionsRef.current.moveRule(idx, idx + 1)}
          >
            <ChevronDownIcon className="size-3.5" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={t("common:actions.delete")}
            onClick={() => actionsRef.current.removeRule(idx)}
          >
            <Trash2Icon className="size-3.5 text-muted-foreground hover:text-destructive" />
          </Button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2 pt-0.5">
        <span className="text-xs text-muted-foreground">
          {t("modelGateway:routeEditor.ruleThen")}
        </span>
        <OptionSelect
          label={t("modelGateway:routeEditor.ruleThen")}
          value={String(targetIdx)}
          className="min-w-52 flex-1"
          options={memberOptions as SelectOption[]}
          onChange={(v) => actionsRef.current.selectMember(idx, Number.parseInt(v, 10))}
        />
        <OptionSelect
          label={t("modelGateway:effort.label")}
          value={rule.reasoning_effort ?? "__default__"}
          className="w-32"
          options={effortOptions as SelectOption[]}
          onChange={(v) =>
            actionsRef.current.updateRule(idx, {
              reasoning_effort:
                v === "__default__" ? undefined : (v as RouteContentRule["reasoning_effort"]),
            })
          }
        />
      </div>
      {rule.min_message_chars !== undefined &&
      rule.max_message_chars !== undefined &&
      rule.min_message_chars > rule.max_message_chars ? (
        <p role="alert" className="text-xs text-destructive">
          {t("modelGateway:routeEditor.validationCharRange", {
            name: rule.name || `rule-${idx + 1}`,
          })}
        </p>
      ) : null}
    </div>
  );
});

type DecisionModelSectionProps = {
  tenant: string;
  nativeProviders: readonly GatewayProvider[];
  providersLoaded: boolean;
  decisionModel: RouteContentRouting["decision_model"];
  onDecisionChangeRef: RefObject<(next: RouteContentRouting["decision_model"]) => void>;
};

const DecisionModelSection = memo(function DecisionModelSection({
  tenant,
  nativeProviders,
  providersLoaded,
  decisionModel,
  onDecisionChangeRef,
}: DecisionModelSectionProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [activatedProviderId, setActivatedProviderId] = useState<string | null>(null);
  const [timeoutDraft, setTimeoutDraft] = useState<string | null>(null);
  const lastRetriedErrorCountRef = useRef(0);

  const decisionProviderId = decisionModel?.provider_id ?? "";
  const catalogQueryOpts = allCatalogEntriesQuery(tenant, decisionProviderId);
  const catalogEnabled = Boolean(decisionProviderId) && activatedProviderId === decisionProviderId;
  const decisionCatalogQuery = useQuery({
    ...catalogQueryOpts,
    enabled: catalogEnabled,
  });

  const activateDecisionCatalog = () => {
    if (!decisionProviderId) return;
    if (activatedProviderId !== decisionProviderId) {
      lastRetriedErrorCountRef.current = 0;
      setActivatedProviderId(decisionProviderId);
      return;
    }
    const state = queryClient.getQueryState(catalogQueryOpts.queryKey);
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedErrorCountRef.current
    ) {
      lastRetriedErrorCountRef.current = state.errorUpdateCount;
      void decisionCatalogQuery.refetch();
    }
  };

  const { options: enabledModelOptions, protocolByModel } = getEnabledDecisionCatalog(
    decisionCatalogQuery.data,
  );
  const selectedBackendModel = decisionModel?.backend_model ?? "";
  const hasSelectedInCatalog =
    Boolean(selectedBackendModel) && protocolByModel.has(selectedBackendModel);
  const modelOptions =
    selectedBackendModel && !hasSelectedInCatalog
      ? [{ value: selectedBackendModel, label: selectedBackendModel }, ...enabledModelOptions]
      : enabledModelOptions;

  return (
    <div className="flex flex-col gap-2 border-t pt-3">
      <div className="flex flex-col gap-0.5">
        <Label className="text-xs font-medium">{t("modelGateway:routeEditor.decisionTitle")}</Label>
        <p className="text-xs text-muted-foreground">
          {t("modelGateway:routeEditor.decisionHint")}
        </p>
      </div>
      {providersLoaded && nativeProviders.length === 0 && !decisionModel?.provider_id ? (
        <p className="text-xs text-muted-foreground" data-testid="decision-native-empty">
          {t("modelGateway:routeEditor.decisionNativeOnlyEmpty")}
        </p>
      ) : (
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            label={t("modelGateway:routeEditor.decisionTitle")}
            value={decisionModel?.provider_id ?? "__none__"}
            className="min-w-44"
            options={[
              { value: "__none__", label: t("modelGateway:routeEditor.decisionNone") },
              ...nativeProviders.map((p) => ({ value: p.id, label: p.name })),
            ]}
            onChange={(pid) => {
              if (pid === "__none__") {
                setActivatedProviderId(null);
                lastRetriedErrorCountRef.current = 0;
                onDecisionChangeRef.current(undefined);
              } else {
                onDecisionChangeRef.current({
                  provider_id: pid,
                  backend_model: "",
                  protocol: "chat",
                  timeout_ms: decisionModel?.timeout_ms ?? 3000,
                });
              }
            }}
          />
          {decisionModel?.provider_id ? (
            <>
              <div
                className="min-w-48 flex-1"
                onFocusCapture={activateDecisionCatalog}
                onPointerDown={activateDecisionCatalog}
              >
                <OptionSelect
                  label={t("modelGateway:members.selectModel")}
                  value={decisionModel.backend_model || undefined}
                  className="w-full"
                  searchable
                  loading={catalogEnabled && decisionCatalogQuery.isFetching}
                  onOpenChange={(open) => {
                    if (open) activateDecisionCatalog();
                  }}
                  options={modelOptions}
                  onChange={(m) => {
                    const proto = protocolByModel.get(m) ?? "chat";
                    onDecisionChangeRef.current({
                      ...decisionModel,
                      backend_model: m,
                      protocol: proto,
                    });
                  }}
                />
              </div>
              <div className="flex items-center gap-1.5">
                <Label
                  htmlFor="decision-timeout-ms"
                  className="shrink-0 text-xs text-muted-foreground"
                >
                  {t("modelGateway:routeEditor.decisionTimeoutLabel")}
                </Label>
                <Input
                  id="decision-timeout-ms"
                  type="number"
                  min={MIN_DECISION_TIMEOUT_MS}
                  max={MAX_DECISION_TIMEOUT_MS}
                  className="h-8 w-24 text-xs tabular-nums"
                  placeholder={t("modelGateway:routeEditor.decisionTimeout")}
                  value={timeoutDraft ?? String(decisionModel.timeout_ms ?? 3000)}
                  onChange={(e) => {
                    const raw = e.target.value;
                    setTimeoutDraft(raw);
                    const parsed = Number.parseInt(raw, 10);
                    if (
                      !Number.isNaN(parsed) &&
                      parsed >= MIN_DECISION_TIMEOUT_MS &&
                      parsed <= MAX_DECISION_TIMEOUT_MS
                    ) {
                      onDecisionChangeRef.current({ ...decisionModel, timeout_ms: parsed });
                    }
                  }}
                  onBlur={() => {
                    if (timeoutDraft === null) return;
                    const parsed = Number.parseInt(timeoutDraft, 10);
                    const clamped = Number.isNaN(parsed)
                      ? 3000
                      : Math.min(
                          MAX_DECISION_TIMEOUT_MS,
                          Math.max(MIN_DECISION_TIMEOUT_MS, parsed),
                        );
                    setTimeoutDraft(null);
                    onDecisionChangeRef.current({ ...decisionModel, timeout_ms: clamped });
                  }}
                />
                <span className="text-xs text-muted-foreground">
                  {t("modelGateway:routeEditor.decisionTimeoutUnit")}
                </span>
              </div>
            </>
          ) : null}
        </div>
      )}
      {decisionModel?.provider_id && !decisionModel.backend_model?.trim() ? (
        <p role="alert" className="text-xs text-destructive">
          {t("modelGateway:routeEditor.validationDecisionModel")}
        </p>
      ) : null}
    </div>
  );
});

export function ContentRoutingEditor({
  tenant,
  members,
  providerNames,
  value,
  onChange,
}: ContentRoutingEditorProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const rules = value?.rules ?? [];
  const decisionModel = value?.decision_model;
  const [ruleIds, setRuleIds] = useState<string[]>(() => rules.map(() => nextRuleKey()));
  const [visibleRuleLimit, setVisibleRuleLimit] = useState(RULES_PAGE_SIZE);

  const stableKeys = ruleIds.slice(0, rules.length);
  while (stableKeys.length < rules.length) {
    stableKeys.push(`cr_ext_${stableKeys.length}`);
  }

  const tenantDetail = useQuery(tenantQuery(tenant));
  const contentRoutingOff =
    tenantDetail.data?.security_policy.model_gateway_content_routing === false;
  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const nativeProviders = getNativeProviders(providersQuery.data);

  const emit = (
    nextRules: RouteContentRule[],
    nextDecision: RouteContentRouting["decision_model"],
  ) => {
    if (nextRules.length === 0 && !nextDecision) {
      onChange(undefined);
      return;
    }
    onChange({
      ...(nextRules.length > 0 ? { rules: nextRules } : {}),
      ...(nextDecision ? { decision_model: nextDecision } : {}),
    });
  };

  const updateRule = (idx: number, patch: Partial<RouteContentRule>) => {
    emit(
      rules.map((r, i) => (i === idx ? { ...r, ...patch } : r)),
      decisionModel,
    );
  };

  const moveRule = (from: number, to: number) => {
    if (to < 0 || to >= rules.length) return;
    setRuleIds((prev) => {
      const keys = prev.slice(0, rules.length);
      while (keys.length < rules.length) keys.push(nextRuleKey());
      const [movedKey] = keys.splice(from, 1);
      if (movedKey !== undefined) keys.splice(to, 0, movedKey);
      return keys;
    });
    const nextRules = [...rules];
    const [moved] = nextRules.splice(from, 1);
    if (moved) nextRules.splice(to, 0, moved);
    emit(nextRules, decisionModel);
  };

  const removeRule = (idx: number) => {
    setRuleIds((prev) => prev.filter((_, i) => i !== idx));
    emit(
      rules.filter((_, i) => i !== idx),
      decisionModel,
    );
  };

  const selectMember = (idx: number, memberIdx: number) => {
    const targetMember = members[memberIdx];
    updateRule(idx, {
      target_member_index: memberIdx,
      target_member_ref: targetMember?.id || undefined,
    });
  };

  const ruleActionsRef = useRef<RuleActions>({
    updateRule,
    moveRule,
    removeRule,
    selectMember,
  });
  const decisionChangeRef = useRef<(next: RouteContentRouting["decision_model"]) => void>((next) =>
    emit(rules, next),
  );

  useLayoutEffect(() => {
    ruleActionsRef.current = {
      updateRule,
      moveRule,
      removeRule,
      selectMember,
    };
    decisionChangeRef.current = (next) => emit(rules, next);
  });

  const memberOptions = getMemberOptions(members, providerNames);
  const memberIndexById = getMemberIndexById(members);
  const effortOptions = getEffortOptions(i18n.language, t as unknown as (key: never) => string);

  const resolveRuleMemberIdx = (r: RouteContentRule): number => {
    if (r.target_member_ref) {
      const found = memberIndexById.get(r.target_member_ref);
      if (found !== undefined) return found;
    }
    return Math.min(Math.max(r.target_member_index, 0), Math.max(members.length - 1, 0));
  };

  const addRule = () => {
    const first = members[0];
    setRuleIds((prev) => [...prev.slice(0, rules.length), nextRuleKey()]);
    if (rules.length + 1 > visibleRuleLimit) {
      setVisibleRuleLimit(rules.length + 1);
    }
    emit(
      [
        ...rules,
        {
          name: `rule-${rules.length + 1}`,
          target_member_index: 0,
          ...(first?.id ? { target_member_ref: first.id } : {}),
          has_tools: true,
        },
      ],
      decisionModel,
    );
  };

  const visibleRules = rules.length > visibleRuleLimit ? rules.slice(0, visibleRuleLimit) : rules;

  return (
    <div className="flex flex-col gap-4">
      {contentRoutingOff && (rules.length > 0 || Boolean(decisionModel?.provider_id)) ? (
        <Alert data-testid="content-routing-off-warning">
          <TriangleAlertIcon className="text-warning-foreground" />
          <AlertTitle>{t("modelGateway:routeEditor.contentRoutingOffTitle")}</AlertTitle>
          <AlertDescription>
            {t("modelGateway:routeEditor.contentRoutingOffDesc")}{" "}
            {t("modelGateway:routeEditor.contentRoutingOffHint")}
          </AlertDescription>
        </Alert>
      ) : null}
      <div className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-2">
          <Label className="text-xs font-medium">{t("modelGateway:routeEditor.rulesTitle")}</Label>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={members.length === 0 || rules.length >= 20}
            onClick={addRule}
          >
            <PlusIcon data-icon="inline-start" />
            {t("modelGateway:routeEditor.addRule")}
          </Button>
        </div>

        {rules.length === 0 ? (
          <p className="rounded-lg bg-muted/30 px-3 py-2.5 text-xs text-muted-foreground">
            {t("modelGateway:routeEditor.rulesEmpty")}
          </p>
        ) : (
          <div className="flex flex-col gap-2">
            {visibleRules.map((rule, idx) => (
              <ContentRuleCard
                key={stableKeys[idx]!}
                idx={idx}
                isFirst={idx === 0}
                isLast={idx === rules.length - 1}
                rule={rule}
                targetIdx={resolveRuleMemberIdx(rule)}
                memberOptions={memberOptions}
                effortOptions={effortOptions}
                actionsRef={ruleActionsRef}
              />
            ))}
            {rules.length > visibleRules.length ? (
              <div
                data-testid="content-routing-rules-more"
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
              >
                <span className="tabular-nums">
                  {t("common:table.showingOf", {
                    shown: visibleRules.length,
                    total: rules.length,
                  })}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  onClick={() => setVisibleRuleLimit((n) => n + RULES_PAGE_SIZE)}
                >
                  {t("common:actions.showMore")}
                </Button>
              </div>
            ) : null}
          </div>
        )}
      </div>

      <DecisionModelSection
        tenant={tenant}
        nativeProviders={nativeProviders}
        providersLoaded={providersQuery.isSuccess}
        decisionModel={decisionModel}
        onDecisionChangeRef={decisionChangeRef}
      />
    </div>
  );
}
