import { useQuery } from "@tanstack/react-query";
import { ArrowRightIcon, PlusIcon, Trash2Icon, TriangleAlertIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allCatalogEntriesQuery,
  allGatewayProvidersQuery,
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

let ruleKeySeq = 0;
function nextRuleKey(): string {
  ruleKeySeq += 1;
  return `cr_${ruleKeySeq}`;
}

export function ContentRoutingEditor({
  tenant,
  members,
  providerNames,
  value,
  onChange,
}: ContentRoutingEditorProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const rules = value?.rules ?? [];
  const decisionModel = value?.decision_model;
  const [ruleIds, setRuleIds] = useState<string[]>(() => rules.map(() => nextRuleKey()));
  const [rawKeywords, setRawKeywords] = useState<Record<string, string>>({});
  const [shownChars, setShownChars] = useState<Record<string, boolean>>({});
  const [shownKeywords, setShownKeywords] = useState<Record<string, boolean>>({});
  const [openMenuKey, setOpenMenuKey] = useState<string | null>(null);
  const [timeoutDraft, setTimeoutDraft] = useState<string | null>(null);

  const stableKeys = ruleIds.slice(0, rules.length);
  while (stableKeys.length < rules.length) {
    stableKeys.push(`cr_ext_${stableKeys.length}`);
  }

  const tenantDetail = useQuery(tenantQuery(tenant));
  const contentRoutingOff =
    tenantDetail.data?.security_policy.model_gateway_content_routing === false;
  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const nativeProviders = (providersQuery.data ?? []).filter(
    (p) => p.status === "active" && p.provider_kind === "native" && p.plugin_key === "opengent",
  );
  const decisionCatalogQuery = useQuery({
    ...allCatalogEntriesQuery(tenant, decisionModel?.provider_id ?? ""),
    enabled: Boolean(decisionModel?.provider_id),
  });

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

  const memberLabel = (m: RouteMemberInput, i: number) =>
    `#${i + 1} ${providerNames.get(m.provider_id) ?? m.provider_id} / ${m.backend_model}`;

  const resolveRuleMemberIdx = (r: RouteContentRule): number => {
    if (r.target_member_ref) {
      const found = members.findIndex((m) => m.id === r.target_member_ref);
      if (found >= 0) return found;
    }
    return Math.min(Math.max(r.target_member_index, 0), Math.max(members.length - 1, 0));
  };

  const addRule = () => {
    const first = members[0];
    setRuleIds((prev) => [...prev.slice(0, rules.length), nextRuleKey()]);
    emit(
      [
        ...rules,
        {
          name: `rule-${rules.length + 1}`,
          target_member_index: 0,
          ...(first?.id ? { target_member_ref: first.id } : {}),
        },
      ],
      decisionModel,
    );
  };

  const removeRule = (idx: number) => {
    const removedKey = stableKeys[idx];
    if (removedKey) {
      setRawKeywords((prev) => {
        if (!(removedKey in prev)) return prev;
        const next = { ...prev };
        delete next[removedKey];
        return next;
      });
      setShownChars((prev) => {
        if (!(removedKey in prev)) return prev;
        const next = { ...prev };
        delete next[removedKey];
        return next;
      });
      setShownKeywords((prev) => {
        if (!(removedKey in prev)) return prev;
        const next = { ...prev };
        delete next[removedKey];
        return next;
      });
    }
    setRuleIds((prev) => prev.filter((_, i) => i !== idx));
    emit(
      rules.filter((_, i) => i !== idx),
      decisionModel,
    );
  };

  const addCondition = (idx: number, ruleKey: string, kind: ConditionKind) => {
    setOpenMenuKey(null);
    if (kind === "tools") {
      updateRule(idx, { has_tools: true });
    } else if (kind === "images") {
      updateRule(idx, { has_images: true });
    } else if (kind === "chars") {
      setShownChars((prev) => ({ ...prev, [ruleKey]: true }));
      updateRule(idx, { min_message_chars: 1000 });
    } else if (kind === "keywords") {
      setShownKeywords((prev) => ({ ...prev, [ruleKey]: true }));
    }
  };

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
          <p className="rounded-lg border border-dashed px-3 py-2.5 text-xs text-muted-foreground">
            {t("modelGateway:routeEditor.rulesEmpty")}
          </p>
        ) : (
          <div className="flex flex-col gap-2">
            {rules.map((rule, idx) => {
              const ruleKey = stableKeys[idx]!;
              const targetIdx = resolveRuleMemberIdx(rule);
              const hasToolsCond = rule.has_tools !== undefined;
              const hasImagesCond = rule.has_images !== undefined;
              const hasCharsCond =
                Boolean(shownChars[ruleKey]) ||
                rule.min_message_chars !== undefined ||
                rule.max_message_chars !== undefined;
              const hasKeywordsCond =
                Boolean(shownKeywords[ruleKey]) ||
                ruleKey in rawKeywords ||
                (rule.keywords?.length ?? 0) > 0;

              const unusedConditions: { kind: ConditionKind; label: string }[] = [
                ...(!hasToolsCond
                  ? [{ kind: "tools" as const, label: t("modelGateway:routeEditor.ruleCondTools") }]
                  : []),
                ...(!hasImagesCond
                  ? [
                      {
                        kind: "images" as const,
                        label: t("modelGateway:routeEditor.ruleCondImages"),
                      },
                    ]
                  : []),
                ...(!hasCharsCond
                  ? [{ kind: "chars" as const, label: t("modelGateway:routeEditor.ruleCondChars") }]
                  : []),
                ...(!hasKeywordsCond
                  ? [
                      {
                        kind: "keywords" as const,
                        label: t("modelGateway:routeEditor.ruleCondKeywords"),
                      },
                    ]
                  : []),
              ];

              const anyActiveCondition =
                hasToolsCond || hasImagesCond || hasCharsCond || hasKeywordsCond;

              return (
                <div
                  key={ruleKey}
                  data-testid={`content-rule-row-${idx}`}
                  className="flex flex-col gap-2 rounded-lg border bg-muted/15 p-3"
                >
                  {/* Magpie progressive single-line sentence: When [pills ×] [+ Add condition] → [member] [effort] */}
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant="outline" className="shrink-0 text-[11px]">
                      {t("modelGateway:routeEditor.ruleWhen")}
                    </Badge>

                    {!anyActiveCondition ? (
                      <span className="text-xs text-muted-foreground">
                        {t("modelGateway:routeEditor.ruleAnyRequest")}
                      </span>
                    ) : null}

                    {hasToolsCond ? (
                      <span className="inline-flex items-center gap-1 rounded-full border border-primary/50 bg-primary/10 px-2 py-0.5 text-xs">
                        <button
                          type="button"
                          onClick={() => updateRule(idx, { has_tools: !rule.has_tools })}
                          className="font-medium text-foreground"
                        >
                          {rule.has_tools
                            ? t("modelGateway:routeEditor.ruleHasTools")
                            : t("modelGateway:routeEditor.ruleNoTools")}
                        </button>
                        <button
                          type="button"
                          aria-label={t("modelGateway:routeEditor.ruleRemoveCondition")}
                          onClick={() => updateRule(idx, { has_tools: undefined })}
                          className="text-muted-foreground hover:text-foreground"
                        >
                          <XIcon className="size-3" />
                        </button>
                      </span>
                    ) : null}

                    {hasImagesCond ? (
                      <span className="inline-flex items-center gap-1 rounded-full border border-primary/50 bg-primary/10 px-2 py-0.5 text-xs">
                        <button
                          type="button"
                          onClick={() => updateRule(idx, { has_images: !rule.has_images })}
                          className="font-medium text-foreground"
                        >
                          {rule.has_images
                            ? t("modelGateway:routeEditor.ruleHasImages")
                            : t("modelGateway:routeEditor.ruleNoImages")}
                        </button>
                        <button
                          type="button"
                          aria-label={t("modelGateway:routeEditor.ruleRemoveCondition")}
                          onClick={() => updateRule(idx, { has_images: undefined })}
                          className="text-muted-foreground hover:text-foreground"
                        >
                          <XIcon className="size-3" />
                        </button>
                      </span>
                    ) : null}

                    {hasCharsCond ? (
                      <span className="inline-flex items-center gap-1 rounded-full border border-primary/50 bg-primary/10 px-2 py-0.5 text-xs">
                        <span className="text-muted-foreground">
                          {t("modelGateway:routeEditor.ruleMinChars")}
                        </span>
                        <input
                          type="number"
                          min={0}
                          aria-label={t("modelGateway:routeEditor.ruleMinChars")}
                          className="w-14 rounded-xs bg-transparent text-xs outline-none tabular-nums focus-visible:ring-2 focus-visible:ring-ring"
                          placeholder="—"
                          value={rule.min_message_chars ?? ""}
                          onChange={(e) => {
                            if (e.target.value === "") {
                              updateRule(idx, { min_message_chars: undefined });
                              return;
                            }
                            const parsed = Number.parseInt(e.target.value, 10);
                            if (!Number.isNaN(parsed) && parsed >= 0) {
                              updateRule(idx, { min_message_chars: parsed });
                            }
                          }}
                        />
                        <span className="text-muted-foreground">–</span>
                        <span className="text-muted-foreground">
                          {t("modelGateway:routeEditor.ruleMaxChars")}
                        </span>
                        <input
                          type="number"
                          min={0}
                          aria-label={t("modelGateway:routeEditor.ruleMaxChars")}
                          className="w-14 rounded-xs bg-transparent text-xs outline-none tabular-nums focus-visible:ring-2 focus-visible:ring-ring"
                          placeholder="—"
                          value={rule.max_message_chars ?? ""}
                          onChange={(e) => {
                            if (e.target.value === "") {
                              updateRule(idx, { max_message_chars: undefined });
                              return;
                            }
                            const parsed = Number.parseInt(e.target.value, 10);
                            if (!Number.isNaN(parsed) && parsed >= 0) {
                              updateRule(idx, { max_message_chars: parsed });
                            }
                          }}
                        />
                        <button
                          type="button"
                          aria-label={t("modelGateway:routeEditor.ruleRemoveCondition")}
                          onClick={() => {
                            setShownChars((prev) => {
                              const next = { ...prev };
                              delete next[ruleKey];
                              return next;
                            });
                            updateRule(idx, {
                              min_message_chars: undefined,
                              max_message_chars: undefined,
                            });
                          }}
                          className="text-muted-foreground hover:text-foreground"
                        >
                          <XIcon className="size-3" />
                        </button>
                      </span>
                    ) : null}

                    {hasKeywordsCond ? (
                      <span className="inline-flex min-w-44 items-center gap-1 rounded-full border border-primary/50 bg-primary/10 px-2.5 py-0.5 text-xs">
                        <span className="shrink-0 text-muted-foreground">
                          {t("modelGateway:routeEditor.ruleKeywords")}
                        </span>
                        <input
                          type="text"
                          aria-label={t("modelGateway:routeEditor.ruleKeywords")}
                          className="w-32 rounded-xs bg-transparent text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          placeholder={t("modelGateway:routeEditor.ruleKeywordsPlaceholder")}
                          value={rawKeywords[ruleKey] ?? (rule.keywords ?? []).join(", ")}
                          onChange={(e) => {
                            const raw = e.target.value;
                            setRawKeywords((prev) => ({ ...prev, [ruleKey]: raw }));
                            const kws = raw
                              .split(/[,，]/)
                              .map((s) => s.trim())
                              .filter(Boolean);
                            updateRule(idx, { keywords: kws.length > 0 ? kws : undefined });
                          }}
                          onBlur={() => {
                            setRawKeywords((prev) => {
                              if (!(ruleKey in prev)) return prev;
                              const next = { ...prev };
                              delete next[ruleKey];
                              return next;
                            });
                          }}
                        />
                        <button
                          type="button"
                          aria-label={t("modelGateway:routeEditor.ruleRemoveCondition")}
                          onClick={() => {
                            setShownKeywords((prev) => {
                              const next = { ...prev };
                              delete next[ruleKey];
                              return next;
                            });
                            setRawKeywords((prev) => {
                              const next = { ...prev };
                              delete next[ruleKey];
                              return next;
                            });
                            updateRule(idx, { keywords: undefined });
                          }}
                          className="text-muted-foreground hover:text-foreground"
                        >
                          <XIcon className="size-3" />
                        </button>
                      </span>
                    ) : null}

                    {unusedConditions.length > 0 ? (
                      <Popover
                        open={openMenuKey === ruleKey}
                        onOpenChange={(o) => setOpenMenuKey(o ? ruleKey : null)}
                      >
                        <PopoverTrigger
                          render={
                            <button
                              type="button"
                              className="rounded-full border border-dashed px-2 py-0.5 text-xs text-muted-foreground transition-colors hover:border-foreground/40 hover:text-foreground"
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
                                onClick={() => addCondition(idx, ruleKey, c.kind)}
                                className="rounded px-2.5 py-1.5 text-left text-xs transition-colors hover:bg-muted"
                              >
                                {c.label}
                              </button>
                            ))}
                          </div>
                        </PopoverContent>
                      </Popover>
                    ) : null}

                    <div className="ml-auto flex items-center gap-1.5">
                      <Input
                        className="h-7 w-28 text-xs"
                        value={rule.name}
                        placeholder={t("modelGateway:routeEditor.ruleNamePlaceholder")}
                        onChange={(e) => updateRule(idx, { name: e.target.value })}
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("common:actions.delete")}
                        onClick={() => removeRule(idx)}
                      >
                        <Trash2Icon className="size-3.5 text-muted-foreground hover:text-destructive" />
                      </Button>
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-2 pt-0.5">
                    <ArrowRightIcon className="size-3.5 text-muted-foreground" />
                    <span className="text-xs text-muted-foreground">
                      {t("modelGateway:routeEditor.ruleThen")}
                    </span>
                    <OptionSelect
                      label={t("modelGateway:routeEditor.ruleThen")}
                      value={String(targetIdx)}
                      className="min-w-52 flex-1"
                      options={members.map((m, i) => ({
                        value: String(i),
                        label: memberLabel(m, i),
                      }))}
                      onChange={(v) => {
                        const nextIdx = Number.parseInt(v, 10);
                        const targetMember = members[nextIdx];
                        updateRule(idx, {
                          target_member_index: nextIdx,
                          target_member_ref: targetMember?.id || undefined,
                        });
                      }}
                    />
                    <OptionSelect
                      label={t("modelGateway:effort.label")}
                      value={rule.reasoning_effort ?? "__default__"}
                      className="w-32"
                      options={[
                        { value: "__default__", label: t("modelGateway:effort.default") },
                        ...POLICY_EFFORTS.map((e) => ({
                          value: e,
                          label: t(`modelGateway:effort.${e}`),
                        })),
                      ]}
                      onChange={(v) =>
                        updateRule(idx, {
                          reasoning_effort:
                            v === "__default__"
                              ? undefined
                              : (v as RouteContentRule["reasoning_effort"]),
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
            })}
          </div>
        )}
      </div>

      <div className="flex flex-col gap-2 border-t pt-3">
        <div className="flex flex-col gap-0.5">
          <Label className="text-xs font-medium">
            {t("modelGateway:routeEditor.decisionTitle")}
          </Label>
          <p className="text-xs text-muted-foreground">
            {t("modelGateway:routeEditor.decisionHint")}
          </p>
        </div>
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
                emit(rules, undefined);
              } else {
                emit(rules, {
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
              <OptionSelect
                label={t("modelGateway:members.selectModel")}
                value={decisionModel.backend_model || undefined}
                className="min-w-48 flex-1"
                options={(decisionCatalogQuery.data ?? [])
                  .filter((e) => e.enabled)
                  .map((e) => ({ value: e.backend_model, label: e.backend_model }))}
                onChange={(m) => {
                  const entry = (decisionCatalogQuery.data ?? []).find(
                    (e) => e.backend_model === m,
                  );
                  const proto = (entry?.protocols[0] as Protocol | undefined) ?? "chat";
                  emit(rules, { ...decisionModel, backend_model: m, protocol: proto });
                }}
              />
              <Input
                type="number"
                min={MIN_DECISION_TIMEOUT_MS}
                max={MAX_DECISION_TIMEOUT_MS}
                className="h-8 w-28 text-xs"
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
                    emit(rules, { ...decisionModel, timeout_ms: parsed });
                  }
                }}
                onBlur={() => {
                  if (timeoutDraft === null) return;
                  const parsed = Number.parseInt(timeoutDraft, 10);
                  const clamped = Number.isNaN(parsed)
                    ? 3000
                    : Math.min(MAX_DECISION_TIMEOUT_MS, Math.max(MIN_DECISION_TIMEOUT_MS, parsed));
                  setTimeoutDraft(null);
                  emit(rules, { ...decisionModel, timeout_ms: clamped });
                }}
              />
            </>
          ) : null}
        </div>
        {decisionModel?.provider_id && !decisionModel.backend_model?.trim() ? (
          <p role="alert" className="text-xs text-destructive">
            {t("modelGateway:routeEditor.validationDecisionModel")}
          </p>
        ) : null}
      </div>
    </div>
  );
}
