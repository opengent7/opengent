import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  CheckIcon,
  RouteIcon,
  TriangleAlertIcon,
  XIcon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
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
  FIRST_TOKEN_PRESETS,
  MAX_FIRST_TOKEN_SEC,
  MAX_PATIENCE_SEC,
  MAX_ROUTE_WEIGHT,
  MODEL_SLUG_RE,
  modelGatewayKeys,
  nextDraftMemberId,
  PATIENCE_PRESETS,
  REASONING_EFFORTS,
  type RouteAffinityMode,
  type RouteContentRouting,
  type RouteGroup,
  type RouteMemberInput,
  type RouteSinkMode,
  type RouteStrategy,
  SINK_MODES,
  toMemberInput,
  validWeight,
} from "~/features/model-gateway/api";
import {
  ContentRoutingEditor,
  validateContentRouting,
} from "~/features/model-gateway/components/ContentRoutingEditor";
import { MemberModelPicker } from "~/features/model-gateway/components/MemberModelPicker";
import { modelKeyKeys } from "~/features/model-keys/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { isSinkableStrategy } from "~/features/model-gateway/modelFamilies";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { cn } from "~/lib/utils";

const MAX_MEMBERS = 20;

type RouteGroupDraft = {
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

/** 规范化后的草稿签名：只包含会被保存的字段，用于判断是否存在未保存修改。 */
function routeGroupDraftSignature(d: RouteGroupDraft): string {
  return JSON.stringify({
    name: d.name.trim(),
    modelSlug: d.modelSlug.trim(),
    description: d.description.trim(),
    strategy: d.strategy,
    affinityMode: d.affinityMode,
    sinkMode: d.sinkMode,
    firstTokenSec: d.firstTokenSec,
    patienceSec: d.patienceSec,
    manualMemberRef: d.strategy === "manual" ? d.manualMemberRef : "",
    members: d.members.map((m) => [
      m.id ?? "",
      m.provider_id,
      m.backend_model,
      m.backend_route_ref || "",
      m.protocol,
      m.weight ?? 1,
      m.enabled !== false,
      m.reasoning_effort ?? "",
    ]),
    contentRouting:
      d.contentRouting?.rules?.length || d.contentRouting?.decision_model ? d.contentRouting : null,
    allowedProjectIds: [...d.allowedProjectIds].sort(),
    piiMaskingOverride: d.piiMaskingOverride,
  });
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
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const editing = initial !== null;
  // Snapshot draft_version on open so background refetches cannot silently clobber concurrent edits.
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
  // 以初始化后（成员已规范化并补齐草稿 id）的快照作为未保存修改的基线。
  const [baselineSignature] = useState(() => routeGroupDraftSignature(draft));
  const isDirty = routeGroupDraftSignature(draft) !== baselineSignature;

  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const providerNames = new Map((providersQuery.data ?? []).map((p) => [p.id, p.name]));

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
      void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.routeGroups(tenant) });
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
              <SheetTitle className="text-base font-semibold">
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
                <MemberModelPicker
                  tenant={tenant}
                  existing={members}
                  disabled={members.length >= MAX_MEMBERS}
                  onAdd={(m) => {
                    const withId: RouteMemberInput = m.id ? m : { ...m, id: nextDraftMemberId() };
                    setMembers((prev) => [...prev, withId]);
                    if (strategy === "manual" && !manualMemberRef && withId.id) {
                      setManualMemberRef(withId.id);
                    }
                  }}
                />
              </div>

              {members.length === 0 ? (
                <p className="rounded-lg border border-dashed px-3 py-5 text-center text-xs text-muted-foreground">
                  {t("modelGateway:members.emptyDescription")}
                </p>
              ) : (
                <div className="divide-y rounded-lg border bg-muted/15">
                  {members.map((m, idx) => {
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
                    return (
                      <div
                        key={`${m.id ?? idx}-${m.provider_id}-${m.backend_model}-${m.protocol}`}
                        className={cn(
                          "flex flex-wrap items-center justify-between gap-2 px-3 py-2.5",
                          !isEnabled && "opacity-55",
                        )}
                      >
                        <div className="flex min-w-0 items-center gap-2.5">
                          <Switch
                            aria-label={`${m.backend_model} ${t("modelGateway:models.fields.enabled")}`}
                            checked={isEnabled}
                            onCheckedChange={(checked) => {
                              const nextMembers = members.map((x, j) =>
                                j === idx ? { ...x, enabled: checked } : x,
                              );
                              setMembers(nextMembers);
                              if (
                                !checked &&
                                strategy === "manual" &&
                                m.id &&
                                manualMemberRef === m.id
                              ) {
                                const fallback = nextMembers.find((x) => x.enabled !== false);
                                setManualMemberRef(fallback?.id ?? "");
                              }
                            }}
                          />
                          <div className="flex min-w-0 flex-col">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="truncate font-mono text-xs font-medium">
                                {m.backend_model}
                              </span>
                              <Badge variant="secondary" className="h-4 px-1.5 text-[10px]">
                                {m.protocol}
                              </Badge>
                              {!isEnabled ? (
                                <Badge variant="outline" className="h-4 px-1.5 text-[10px]">
                                  {t("modelGateway:routeEditor.memberDisabledTag")}
                                </Badge>
                              ) : null}
                            </div>
                            <span className="truncate text-[11px] text-muted-foreground">
                              {providerNames.get(m.provider_id) ?? m.provider_id}
                              {m.backend_route_ref ? ` · ${m.backend_route_ref}` : ""}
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
                              onClick={() => m.id && setManualMemberRef(m.id)}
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
                                aria-invalid={isEnabled && !memberWeightValid(m, idx)}
                                className="h-7 w-16 text-xs tabular-nums"
                                value={weightDrafts[memberKey(m, idx)] ?? String(weight)}
                                onChange={(e) => {
                                  const raw = e.target.value;
                                  const k = memberKey(m, idx);
                                  setWeightDrafts((prev) => ({ ...prev, [k]: raw }));
                                  const trimmed = raw.trim();
                                  if (/^\d+$/.test(trimmed)) {
                                    const nextW = Number.parseInt(trimmed, 10);
                                    if (validWeight(nextW)) {
                                      setMembers((prev) =>
                                        prev.map((x, j) =>
                                          j === idx ? { ...x, weight: nextW } : x,
                                        ),
                                      );
                                    }
                                  }
                                }}
                              />
                              {pct !== null ? (
                                <span className="w-11 text-right text-[11px] text-muted-foreground tabular-nums">
                                  {t("modelGateway:routeEditor.weightShare", { pct })}
                                </span>
                              ) : null}
                            </div>
                          ) : null}

                          <OptionSelect
                            label={t("modelGateway:effort.label")}
                            value={m.reasoning_effort ?? "__default__"}
                            className="h-7 w-28 text-xs"
                            options={[
                              { value: "__default__", label: t("modelGateway:effort.default") },
                              ...REASONING_EFFORTS.map((e) => ({
                                value: e,
                                label: t(`modelGateway:effort.${e}`),
                              })),
                            ]}
                            onChange={(v) =>
                              setMembers((prev) =>
                                prev.map((x, j) =>
                                  j === idx
                                    ? {
                                        ...x,
                                        reasoning_effort:
                                          v === "__default__"
                                            ? undefined
                                            : (v as RouteMemberInput["reasoning_effort"]),
                                      }
                                    : x,
                                ),
                              )
                            }
                          />

                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={t("modelGateway:members.moveUp", { n: idx + 1 })}
                            disabled={idx === 0}
                            onClick={() => moveMember(idx, idx - 1)}
                          >
                            <ArrowUpIcon className="size-3.5" />
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={t("modelGateway:members.moveDown", { n: idx + 1 })}
                            disabled={idx === members.length - 1}
                            onClick={() => moveMember(idx, idx + 1)}
                          >
                            <ArrowDownIcon className="size-3.5" />
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={t("modelGateway:members.remove", { n: idx + 1 })}
                            onClick={() => removeMemberAt(idx)}
                          >
                            <XIcon className="size-3.5" />
                          </Button>
                        </div>
                      </div>
                    );
                  })}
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
              ) : (
                <ContentRoutingEditor
                  tenant={tenant}
                  members={members}
                  providerNames={providerNames}
                  value={contentRouting}
                  onChange={setContentRouting}
                />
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
                <div className="mt-3 flex flex-col gap-5 rounded-lg border bg-muted/15 p-4">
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

                  <div className="flex flex-col gap-1.5">
                    <Label className="text-xs">{t("modelGateway:firstToken.label")}</Label>
                    <div className="flex flex-wrap items-center gap-2">
                      <ToggleGroup
                        value={
                          FIRST_TOKEN_PRESETS.includes(firstTokenSec as 0 | 30 | 60 | 120)
                            ? [String(firstTokenSec)]
                            : []
                        }
                        onValueChange={(vals) => {
                          if (vals[0] !== undefined) setFirstTokenSec(Number.parseInt(vals[0], 10));
                        }}
                        variant="outline"
                        size="sm"
                        spacing={1}
                      >
                        <ToggleGroupItem value="0">
                          {t("modelGateway:firstToken.wait")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="30">
                          {t("modelGateway:firstToken.s30")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="60">
                          {t("modelGateway:firstToken.m1")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="120">
                          {t("modelGateway:firstToken.m2")}
                        </ToggleGroupItem>
                      </ToggleGroup>
                      <Input
                        type="number"
                        min={0}
                        max={MAX_FIRST_TOKEN_SEC}
                        className="h-8 w-28 text-xs tabular-nums"
                        placeholder={t("modelGateway:firstToken.custom")}
                        value={firstTokenDraft ?? String(firstTokenSec)}
                        onChange={(e) => {
                          const raw = e.target.value;
                          setFirstTokenDraft(raw);
                          const parsed = Number.parseInt(raw, 10);
                          if (!Number.isNaN(parsed)) {
                            setFirstTokenSec(Math.min(MAX_FIRST_TOKEN_SEC, Math.max(0, parsed)));
                          }
                        }}
                        onBlur={() => {
                          if (firstTokenDraft === null) return;
                          const parsed = Number.parseInt(firstTokenDraft, 10);
                          setFirstTokenSec(
                            Number.isNaN(parsed)
                              ? 0
                              : Math.min(MAX_FIRST_TOKEN_SEC, Math.max(0, parsed)),
                          );
                          setFirstTokenDraft(null);
                        }}
                      />
                    </div>
                    <p className="text-xs text-muted-foreground">
                      {t("modelGateway:firstToken.hint")}
                    </p>
                  </div>

                  <div className="flex flex-col gap-1.5">
                    <Label className="text-xs">{t("modelGateway:patience.label")}</Label>
                    <div className="flex flex-wrap items-center gap-2">
                      <ToggleGroup
                        value={
                          PATIENCE_PRESETS.includes(patienceSec as 0 | 60 | 120 | 240)
                            ? [String(patienceSec)]
                            : []
                        }
                        onValueChange={(vals) => {
                          if (vals[0] !== undefined) {
                            setPatienceSec(Number.parseInt(vals[0], 10));
                            setPatienceDraft(null);
                          }
                        }}
                        variant="outline"
                        size="sm"
                        spacing={1}
                      >
                        <ToggleGroupItem value="0">
                          {t("modelGateway:patience.off")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="60">
                          {t("modelGateway:patience.m1")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="120">
                          {t("modelGateway:patience.m2")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="240">
                          {t("modelGateway:patience.m4")}
                        </ToggleGroupItem>
                      </ToggleGroup>
                      <Input
                        type="number"
                        min={0}
                        max={MAX_PATIENCE_SEC}
                        className="h-8 w-28 text-xs tabular-nums"
                        placeholder={t("modelGateway:patience.custom")}
                        value={patienceDraft ?? String(patienceSec)}
                        onChange={(e) => {
                          const raw = e.target.value;
                          setPatienceDraft(raw);
                          const parsed = Number.parseInt(raw, 10);
                          if (!Number.isNaN(parsed)) {
                            setPatienceSec(Math.min(MAX_PATIENCE_SEC, Math.max(0, parsed)));
                          }
                        }}
                        onBlur={() => {
                          if (patienceDraft === null) return;
                          const parsed = Number.parseInt(patienceDraft, 10);
                          setPatienceSec(
                            Number.isNaN(parsed)
                              ? 0
                              : Math.min(MAX_PATIENCE_SEC, Math.max(0, parsed)),
                          );
                          setPatienceDraft(null);
                        }}
                      />
                    </div>
                    <p className="text-xs text-muted-foreground">
                      {t("modelGateway:patience.hint")}
                    </p>
                  </div>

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
