import { useQuery } from "@tanstack/react-query";
import { ArrowRightIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allCatalogEntriesQuery,
  allGatewayProvidersQuery,
  MAX_DECISION_TIMEOUT_MS,
  MIN_DECISION_TIMEOUT_MS,
  type Protocol,
  REASONING_EFFORTS,
  type RouteContentRouting,
  type RouteContentRule,
  type RouteMemberInput,
} from "~/features/model-gateway/api";
import { cn } from "~/lib/utils";

type ContentRoutingEditorProps = {
  tenant: string;
  members: readonly RouteMemberInput[];
  providerNames: Map<string, string>;
  value: RouteContentRouting | undefined;
  onChange: (next: RouteContentRouting | undefined) => void;
};

/**
 * Magpie-style visual sentence-pill Content Routing Rules & optional native Decision Model editor.
 * Preserves stable `target_member_ref` (member ID) whenever available so reordering or disabling
 * members does not silently retarget rules (D-124).
 */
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
  // Ensure every rendered rule has a stable key even when value changes externally.
  const stableKeys = useMemo(() => {
    const out = ruleIds.slice(0, rules.length);
    while (out.length < rules.length) {
      out.push(`cr_ext_${out.length}`);
    }
    return out;
  }, [ruleIds, rules.length]);

  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const nativeProviders = useMemo(
    () =>
      (providersQuery.data ?? []).filter(
        (p) => p.status === "active" && p.provider_kind === "native" && p.plugin_key === "opengent",
      ),
    [providersQuery.data],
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
    }
    setRuleIds((prev) => prev.filter((_, i) => i !== idx));
    emit(
      rules.filter((_, i) => i !== idx),
      decisionModel,
    );
  };

  return (
    <div className="flex flex-col gap-4">
      {/* Rules list */}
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
              const targetIdx = resolveRuleMemberIdx(rule);
              return (
                <div
                  key={stableKeys[idx]}
                  className="flex flex-col gap-2 rounded-lg border bg-muted/15 p-3"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <Badge variant="outline" className="text-[11px]">
                        {t("modelGateway:routeEditor.ruleWhen")}
                      </Badge>
                      <Input
                        className="h-7 w-40 text-xs"
                        value={rule.name}
                        placeholder={t("modelGateway:routeEditor.ruleNamePlaceholder")}
                        onChange={(e) => updateRule(idx, { name: e.target.value })}
                      />
                    </div>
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

                  {/* Condition pills row */}
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() =>
                        updateRule(idx, {
                          has_tools:
                            rule.has_tools === true
                              ? false
                              : rule.has_tools === false
                                ? undefined
                                : true,
                        })
                      }
                      className={cn(
                        "rounded-full border px-2.5 py-0.5 text-xs transition-colors",
                        rule.has_tools !== undefined
                          ? "border-primary/60 bg-primary/10 font-medium text-foreground"
                          : "border-border text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {rule.has_tools === false
                        ? t("modelGateway:routeEditor.ruleNoTools")
                        : t("modelGateway:routeEditor.ruleHasTools")}
                    </button>

                    <button
                      type="button"
                      onClick={() =>
                        updateRule(idx, {
                          has_images: rule.has_images === true ? undefined : true,
                        })
                      }
                      className={cn(
                        "rounded-full border px-2.5 py-0.5 text-xs transition-colors",
                        rule.has_images === true
                          ? "border-primary/60 bg-primary/10 font-medium text-foreground"
                          : "border-border text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {t("modelGateway:routeEditor.ruleHasImages")}
                    </button>

                    <div className="inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs">
                      <span className="text-muted-foreground">
                        {t("modelGateway:routeEditor.ruleMinChars")}
                      </span>
                      <input
                        type="number"
                        min={0}
                        className="w-16 bg-transparent text-xs outline-none tabular-nums"
                        placeholder="—"
                        value={rule.min_message_chars ?? ""}
                        onChange={(e) =>
                          updateRule(idx, {
                            min_message_chars:
                              e.target.value === ""
                                ? undefined
                                : Number.parseInt(e.target.value, 10),
                          })
                        }
                      />
                    </div>

                    <div className="inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs">
                      <span className="text-muted-foreground">
                        {t("modelGateway:routeEditor.ruleMaxChars")}
                      </span>
                      <input
                        type="number"
                        min={0}
                        className="w-16 bg-transparent text-xs outline-none tabular-nums"
                        placeholder="—"
                        value={rule.max_message_chars ?? ""}
                        onChange={(e) =>
                          updateRule(idx, {
                            max_message_chars:
                              e.target.value === ""
                                ? undefined
                                : Number.parseInt(e.target.value, 10),
                          })
                        }
                      />
                    </div>

                    <div className="inline-flex min-w-44 flex-1 items-center gap-1 rounded-full border px-2.5 py-0.5 text-xs">
                      <span className="shrink-0 text-muted-foreground">
                        {t("modelGateway:routeEditor.ruleKeywords")}
                      </span>
                      <input
                        type="text"
                        className="w-full bg-transparent text-xs outline-none"
                        placeholder={t("modelGateway:routeEditor.ruleKeywordsPlaceholder")}
                        value={rawKeywords[stableKeys[idx]!] ?? (rule.keywords ?? []).join(", ")}
                        onChange={(e) => {
                          const raw = e.target.value;
                          const ruleKey = stableKeys[idx]!;
                          setRawKeywords((prev) => ({ ...prev, [ruleKey]: raw }));
                          const kws = raw
                            .split(/[,，]/)
                            .map((s) => s.trim())
                            .filter(Boolean);
                          updateRule(idx, { keywords: kws.length > 0 ? kws : undefined });
                        }}
                        onBlur={() => {
                          const ruleKey = stableKeys[idx]!;
                          setRawKeywords((prev) => {
                            if (!(ruleKey in prev)) return prev;
                            const next = { ...prev };
                            delete next[ruleKey];
                            return next;
                          });
                        }}
                      />
                    </div>
                  </div>

                  {/* Action row: -> target member + reasoning effort */}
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
                        ...REASONING_EFFORTS.map((e) => ({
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
                </div>
              );
            })}
          </div>
        )}
      </div>

      {/* Optional native-only Decision Model */}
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
                value={decisionModel.timeout_ms ?? 3000}
                onChange={(e) => {
                  const parsed = Number.parseInt(e.target.value, 10);
                  const clamped = Number.isNaN(parsed)
                    ? 3000
                    : Math.min(MAX_DECISION_TIMEOUT_MS, Math.max(MIN_DECISION_TIMEOUT_MS, parsed));
                  emit(rules, {
                    ...decisionModel,
                    timeout_ms: clamped,
                  });
                }}
              />
            </>
          ) : null}
        </div>
      </div>
    </div>
  );
}
