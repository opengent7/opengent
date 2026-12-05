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
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
  AFFINITY_MODES,
  allGatewayProvidersQuery,
  FIRST_TOKEN_PRESETS,
  MAX_FIRST_TOKEN_SEC,
  MAX_PATIENCE_SEC,
  MAX_ROUTE_WEIGHT,
  MODEL_SLUG_RE,
  modelGatewayKeys,
  nextDraftMemberId,
  PATIENCE_PRESETS,
  REASONING_EFFORTS,
  ROUTE_STRATEGIES,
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
import { ContentRoutingEditor } from "~/features/model-gateway/components/ContentRoutingEditor";
import { MemberModelPicker } from "~/features/model-gateway/components/MemberModelPicker";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { isSinkableStrategy } from "~/features/model-gateway/modelFamilies";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";
import { cn } from "~/lib/utils";

const MAX_MEMBERS = 20;

type RouteGroupEditorSheetProps = {
  tenant: string;
  initial: RouteGroup | null;
  onClose: () => void;
  onSaved?: (group: RouteGroup) => void;
};

/**
 * Unified Magpie-style Route Group Editor (D-124):
 * combines group metadata, inline searchable member builder (enabled toggle, reorder, weight share,
 * per-member reasoning effort, manual pick), all 11 routing strategies with live hints,
 * visual content routing rules, collapsible Advanced controls (Stays / Rate limited / Slow to start /
 * Every member busy / Projects), and 1-click "Save & Publish" or "Save Draft Only".
 */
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
  const [patienceSec, setPatienceSec] = useState<number>(initial?.patience_sec ?? 0);
  const [manualMemberRef, setManualMemberRef] = useState<string>(initial?.manual_member_ref ?? "");
  const [members, setMembers] = useState<RouteMemberInput[]>(() =>
    (initial?.members ?? []).map(toMemberInput),
  );
  const [contentRouting, setContentRouting] = useState<RouteContentRouting | undefined>(
    initial?.content_routing,
  );
  const [allowedProjectIds, setAllowedProjectIds] = useState<string[]>(
    initial?.allowed_project_ids ?? [],
  );
  const [showAdvanced, setShowAdvanced] = useState(
    Boolean(
      (initial?.affinity_mode && initial.affinity_mode !== "session") ||
      (initial?.sink_mode && initial.sink_mode !== "sink") ||
      (initial?.first_token_timeout_sec ?? 0) > 0 ||
      (initial?.patience_sec ?? 0) > 0 ||
      (initial?.allowed_project_ids.length ?? 0) > 0,
    ),
  );
  const [error, setError] = useState<unknown>(null);

  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const providerNames = useMemo(
    () => new Map((providersQuery.data ?? []).map((p) => [p.id, p.name])),
    [providersQuery.data],
  );

  const renamingPublished =
    Boolean(initial?.published_revision_id) && modelSlug.trim() !== (initial?.model_slug ?? "");

  const enabledMembers = members.filter((m) => m.enabled !== false);
  const totalWeight = enabledMembers.reduce((sum, m) => sum + (m.weight ?? 1), 0);
  const weightsValid =
    strategy !== "weighted" || enabledMembers.every((m) => validWeight(m.weight));

  const moveMember = (from: number, to: number) => {
    setMembers((prev) => {
      const next = [...prev];
      const [item] = next.splice(from, 1);
      if (item) next.splice(to, 0, item);
      return next;
    });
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
        content_routing: contentRouting ?? { rules: [] },
        publish: publishNow,
      };

      if (initial) {
        return api.modelRouteGroups.update({
          path: { route_group: initial.id },
          body: {
            ...commonBody,
            expected_version: expectedVersion,
          },
        });
      }
      return api.modelRouteGroups.create({ body: commonBody });
    },
    invalidate: [
      modelGatewayKeys.routeGroups(tenant),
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
    error: (err) => gatewayErrorMessage(err, "publish"),
    onSuccess: (group) => {
      void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.routeGroups(tenant) });
      onSaved?.(group);
      onClose();
    },
  });

  const sinkable = isSinkableStrategy(strategy);

  return (
    <Sheet open onOpenChange={(o) => !o && !saveMutation.isPending && onClose()}>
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

            {/* Basic Identity */}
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

            {/* Routing Mode (all 11 Magpie strategies + live 1-line hint) */}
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
                {ROUTE_STRATEGIES.map((s) => (
                  <ToggleGroupItem key={s} value={s}>
                    {t(`modelGateway:strategies.${s}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <p className="rounded-md bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                {t(`modelGateway:strategyHints.${strategy}`)}
              </p>
            </div>

            {/* Members Section */}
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
                            onCheckedChange={(checked) =>
                              setMembers((prev) =>
                                prev.map((x, j) => (j === idx ? { ...x, enabled: checked } : x)),
                              )
                            }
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
                                className="h-7 w-16 text-xs tabular-nums"
                                value={weight}
                                onChange={(e) => {
                                  const nextW = Number.parseInt(e.target.value, 10);
                                  setMembers((prev) =>
                                    prev.map((x, j) =>
                                      j === idx
                                        ? { ...x, weight: Number.isNaN(nextW) ? 1 : nextW }
                                        : x,
                                    ),
                                  );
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
                            onClick={() => {
                              const removedId = m.id;
                              setMembers((prev) => prev.filter((_, j) => j !== idx));
                              if (removedId && manualMemberRef === removedId) {
                                setManualMemberRef("");
                              }
                            }}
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

            {/* Content Routing Rules */}
            <div className="border-t pt-4">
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

            {/* Collapsible Advanced Controls (Magpie Stays / Rate limited / Slow to start / Patience / Projects) */}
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
                  {/* Affinity / Stays */}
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

                  {/* Rate-limited sink mode (hidden for rotate/weighted/manual like Magpie) */}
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

                  {/* Slow to start (First-token timeout) */}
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
                        value={firstTokenSec}
                        onChange={(e) =>
                          setFirstTokenSec(
                            Math.min(
                              MAX_FIRST_TOKEN_SEC,
                              Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                            ),
                          )
                        }
                      />
                    </div>
                    <p className="text-xs text-muted-foreground">
                      {t("modelGateway:firstToken.hint")}
                    </p>
                  </div>

                  {/* Every member busy (Patience) */}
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
                          if (vals[0] !== undefined) setPatienceSec(Number.parseInt(vals[0], 10));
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
                        value={patienceSec}
                        onChange={(e) =>
                          setPatienceSec(
                            Math.min(
                              MAX_PATIENCE_SEC,
                              Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                            ),
                          )
                        }
                      />
                    </div>
                    <p className="text-xs text-muted-foreground">
                      {t("modelGateway:patience.hint")}
                    </p>
                  </div>

                  {/* Allowed projects */}
                  <div className="flex flex-col gap-1.5 border-t pt-3">
                    <Label className="text-xs">{t("modelGateway:projects.title")}</Label>
                    <ProjectScopePicker
                      tenant={tenant}
                      idPrefix="mrg-ed-project"
                      label={t("modelGateway:projects.title")}
                      value={allowedProjectIds}
                      onChange={setAllowedProjectIds}
                    />
                  </div>
                </div>
              ) : null}
            </div>
          </div>
        </div>

        {/* Sticky Footer: Save draft only + primary Save & Publish */}
        <SheetFooter className="flex-row items-center justify-end gap-2 border-t px-6 py-3.5">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={saveMutation.isPending}
            onClick={onClose}
          >
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={saveMutation.isPending}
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
            disabled={saveMutation.isPending || enabledMembers.length === 0}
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
    </Sheet>
  );
}
