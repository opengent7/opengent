import type { components } from "@opengent/sdk";
import { AlertTriangleIcon, FlaskConicalIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type EvaluatePoliciesResponse,
  type GatewayPolicyCallerKind,
  POLICY_CALLER_KINDS,
  PROTOCOLS,
  type Protocol,
  type RouteGroup,
} from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type SimulateRoutingResponse = components["schemas"]["SimulateModelGatewayRoutingResponse"];

const ANY = "__any__";
const MAX_REQUEST_BYTES = 104_857_600;
const MAX_MESSAGE_CHARS = 10_000_000;
const MAX_PROMPT_BYTES = 16_384;
const MAX_MATCHED_KEYWORDS = 16;
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

type PolicySimulatorSheetProps = {
  tenant: string;
  canManage: boolean;
  projects: readonly Project[];
  routeGroups: readonly RouteGroup[];
  initialModelSlug?: string;
  onClose: () => void;
};

type SimulationView =
  | { kind: "unified"; data: SimulateRoutingResponse }
  | { kind: "policyOnly"; data: EvaluatePoliciesResponse };

export function PolicySimulatorSheet({
  tenant,
  canManage,
  projects,
  routeGroups,
  initialModelSlug,
  onClose,
}: PolicySimulatorSheetProps) {
  const { t } = useTranslation("modelGateway");
  const [callerKind, setCallerKind] = useState<GatewayPolicyCallerKind>("instance");
  const [protocol, setProtocol] = useState<Protocol>("anthropic");
  const [modelSlug, setModelSlug] = useState(
    initialModelSlug ?? routeGroups[0]?.model_slug ?? "claude-sonnet-4-5",
  );
  const [projectId, setProjectId] = useState("");
  const [routeGroupId, setRouteGroupId] = useState("");
  const [stream, setStream] = useState(true);
  const [requestBytes, setRequestBytes] = useState("2048");
  const [evaluatedAt, setEvaluatedAt] = useState("");
  const [hasTools, setHasTools] = useState(false);
  const [hasImages, setHasImages] = useState(false);
  const [messageChars, setMessageChars] = useState("500");
  const [keywordsInput, setKeywordsInput] = useState("");
  const [promptText, setPromptText] = useState("");
  const [clientErr, setClientErr] = useState<string | null>(null);
  const [simView, setSimView] = useState<SimulationView | null>(null);

  const runMutation = useApiMutation({
    mutationFn: async (payload: {
      modelSlug: string;
      requestBytes: number;
      messageChars: number;
      evaluatedAt?: string;
      projectId?: string;
      routeGroupId?: string;
      matchedKeywords: string[];
      promptText?: string;
    }): Promise<SimulationView> => {
      if (payload.modelSlug) {
        const data = await api.modelGatewayPolicies.simulateModelGatewayRouting({
          headers: { "X-OpenGent-Tenant": tenant },
          body: {
            caller_kind: callerKind,
            protocol,
            model_slug: payload.modelSlug,
            project_id: payload.projectId,
            route_group_id: payload.routeGroupId,
            stream,
            request_bytes: payload.requestBytes,
            evaluated_at: payload.evaluatedAt,
            has_tools: hasTools,
            has_images: hasImages,
            message_chars: payload.messageChars,
            ...(payload.matchedKeywords.length > 0
              ? { matched_keywords: payload.matchedKeywords }
              : {}),
            ...(payload.promptText ? { prompt_text: payload.promptText } : {}),
          },
        });
        return { kind: "unified", data };
      }
      const data = await api.modelGatewayPolicies.evaluate({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          caller_kind: callerKind,
          protocol,
          project_id: payload.projectId,
          route_group_id: payload.routeGroupId,
          stream,
          request_bytes: payload.requestBytes,
          evaluated_at: payload.evaluatedAt,
          has_tools: hasTools,
          has_images: hasImages,
          message_chars: payload.messageChars,
          ...(payload.promptText ? { prompt_text: payload.promptText } : {}),
        },
      });
      return { kind: "policyOnly", data };
    },
    onSuccess: (res) => setSimView(res),
    toastError: false,
  });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    setClientErr(null);
    runMutation.reset();

    const bytesNum = requestBytes.trim() !== "" ? Number(requestBytes) : 0;
    if (!Number.isInteger(bytesNum) || bytesNum < 0 || bytesNum > MAX_REQUEST_BYTES) {
      setSimView(null);
      setClientErr(t("policies.simulator.validationBytes"));
      return;
    }

    const charsNum = messageChars.trim() !== "" ? Number(messageChars) : 0;
    if (!Number.isInteger(charsNum) || charsNum < 0 || charsNum > MAX_MESSAGE_CHARS) {
      setSimView(null);
      setClientErr(t("policies.simulator.validationChars"));
      return;
    }

    const trimmedAt = evaluatedAt.trim();
    if (trimmedAt !== "" && (!RFC3339_RE.test(trimmedAt) || Number.isNaN(Date.parse(trimmedAt)))) {
      setSimView(null);
      setClientErr(t("policies.simulator.validationEvaluatedAt"));
      return;
    }

    const matchedKeywords = keywordsInput
      .split(/[,，]/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (matchedKeywords.length > MAX_MATCHED_KEYWORDS) {
      setSimView(null);
      setClientErr(t("policies.simulator.validationKeywordsMax", { max: MAX_MATCHED_KEYWORDS }));
      return;
    }

    const trimmedPrompt = promptText.trim();
    if (trimmedPrompt !== "" && new TextEncoder().encode(trimmedPrompt).length > MAX_PROMPT_BYTES) {
      setSimView(null);
      setClientErr(t("policies.simulator.validationPromptBytes", { max: MAX_PROMPT_BYTES }));
      return;
    }

    setSimView(null);
    runMutation.mutate({
      modelSlug: modelSlug.trim(),
      requestBytes: bytesNum,
      messageChars: charsNum,
      evaluatedAt: trimmedAt || undefined,
      projectId: projectId.trim() || undefined,
      routeGroupId: routeGroupId.trim() || undefined,
      matchedKeywords,
      promptText: trimmedPrompt || undefined,
    });
  };

  const policyResult =
    simView?.kind === "unified"
      ? simView.data.policy_stage
      : simView?.kind === "policyOnly"
        ? simView.data
        : null;
  const unified = simView?.kind === "unified" ? simView.data : null;
  const effectiveDenied = unified
    ? !unified.effective_outcome.allowed
    : Boolean(policyResult?.denied);
  const blockedByRouteProject = Boolean(
    unified?.overrides.includes("project_not_allowed_on_route_group"),
  );

  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <SheetContent className="w-full overflow-y-auto sm:max-w-xl">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <FlaskConicalIcon className="size-4" />
            {t("policies.simulator.title")}
          </SheetTitle>
          <SheetDescription>{t("policies.simulator.description")}</SheetDescription>
        </SheetHeader>

        <form noValidate onSubmit={handleSubmit} className="mt-6 flex flex-col gap-4">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label>{t("policies.simulator.callerKind")}</Label>
              <OptionSelect
                label={t("policies.simulator.callerKind")}
                value={callerKind}
                onChange={(v) => setCallerKind(v as GatewayPolicyCallerKind)}
                options={POLICY_CALLER_KINDS.map((ck) => ({
                  value: ck,
                  label: t(`policies.callerKinds.${ck}`),
                }))}
              />
            </div>

            <div className="flex flex-col gap-1.5">
              <Label>{t("policies.simulator.protocol")}</Label>
              <OptionSelect
                label={t("policies.simulator.protocol")}
                value={protocol}
                onChange={(v) => setProtocol(v as Protocol)}
                options={PROTOCOLS.map((p) => ({ value: p, label: p }))}
              />
            </div>

            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="sim-model">{t("policies.simulator.modelSlug")}</Label>
              <Input
                id="sim-model"
                value={modelSlug}
                onChange={(e) => setModelSlug(e.target.value)}
                placeholder={t("policies.simulator.modelSlugPlaceholder")}
              />
              {routeGroups.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1 pt-0.5">
                  <span className="text-[11px] text-muted-foreground">
                    {t("policies.simulator.modelSlugQuickPick")}
                  </span>
                  {[...new Set(routeGroups.map((rg) => rg.model_slug).filter(Boolean))].map(
                    (slug) => (
                      <button
                        key={slug}
                        type="button"
                        onClick={() => setModelSlug(slug)}
                        className="rounded border bg-muted/40 px-1.5 py-0.5 font-mono text-[11px] text-foreground transition-colors hover:bg-muted"
                      >
                        {slug}
                      </button>
                    ),
                  )}
                </div>
              ) : null}
            </div>

            {canManage && projects.length > 0 ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("policies.simulator.projectId")}</Label>
                <OptionSelect
                  label={t("policies.simulator.projectId")}
                  value={projectId || ANY}
                  onChange={(v) => setProjectId(v === ANY ? "" : v)}
                  options={[
                    { value: ANY, label: t("policies.simulator.anyOption") },
                    ...projects.map((p) => ({ value: p.id, label: p.name })),
                    ...(projectId && !projects.some((p) => p.id === projectId)
                      ? [{ value: projectId, label: projectId }]
                      : []),
                  ]}
                />
              </div>
            ) : (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="sim-project-id">{t("policies.simulator.projectId")}</Label>
                <Input
                  id="sim-project-id"
                  value={projectId}
                  onChange={(e) => setProjectId(e.target.value)}
                  placeholder={t("policies.simulator.projectIdPlaceholder")}
                />
                {projects.length > 0 ? (
                  <div className="flex flex-wrap items-center gap-1 pt-0.5">
                    <span className="text-[11px] text-muted-foreground">
                      {t("policies.simulator.projectQuickPick")}
                    </span>
                    {projects.map((p) => (
                      <button
                        key={p.id}
                        type="button"
                        onClick={() => setProjectId(p.id)}
                        className="rounded border bg-muted/40 px-1.5 py-0.5 text-[11px] text-foreground transition-colors hover:bg-muted"
                      >
                        {p.name}
                      </button>
                    ))}
                  </div>
                ) : null}
              </div>
            )}

            {canManage && routeGroups.length > 0 ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("policies.simulator.routeGroupId")}</Label>
                <OptionSelect
                  label={t("policies.simulator.routeGroupId")}
                  value={routeGroupId || ANY}
                  onChange={(v) => {
                    const nextId = v === ANY ? "" : v;
                    setRouteGroupId(nextId);
                    const picked = routeGroups.find((rg) => rg.id === nextId);
                    if (picked) setModelSlug(picked.model_slug);
                  }}
                  options={[
                    { value: ANY, label: t("policies.simulator.anyOption") },
                    ...routeGroups.map((rg) => ({ value: rg.id, label: rg.name })),
                    ...(routeGroupId && !routeGroups.some((rg) => rg.id === routeGroupId)
                      ? [{ value: routeGroupId, label: routeGroupId }]
                      : []),
                  ]}
                />
              </div>
            ) : (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="sim-route-group-id">{t("policies.simulator.routeGroupId")}</Label>
                <Input
                  id="sim-route-group-id"
                  value={routeGroupId}
                  onChange={(e) => setRouteGroupId(e.target.value)}
                  placeholder={t("policies.simulator.routeGroupIdPlaceholder")}
                />
                {!canManage ? (
                  <p className="text-[11px] text-muted-foreground">
                    {t("policies.simulator.routeGroupReadOnlyHint")}
                  </p>
                ) : null}
              </div>
            )}

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="sim-bytes">{t("policies.simulator.requestBytes")}</Label>
              <Input
                id="sim-bytes"
                type="number"
                min={0}
                max={MAX_REQUEST_BYTES}
                step={1}
                value={requestBytes}
                onChange={(e) => setRequestBytes(e.target.value)}
              />
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="sim-chars">{t("policies.simulator.messageChars")}</Label>
              <Input
                id="sim-chars"
                type="number"
                min={0}
                max={MAX_MESSAGE_CHARS}
                step={1}
                value={messageChars}
                onChange={(e) => setMessageChars(e.target.value)}
              />
            </div>

            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="sim-keywords">{t("policies.simulator.matchedKeywords")}</Label>
              <Input
                id="sim-keywords"
                value={keywordsInput}
                onChange={(e) => setKeywordsInput(e.target.value)}
                placeholder={t("policies.simulator.matchedKeywordsPlaceholder")}
              />
            </div>

            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="sim-prompt-text">{t("policies.simulator.promptText")}</Label>
              <Textarea
                id="sim-prompt-text"
                rows={2}
                value={promptText}
                onChange={(e) => setPromptText(e.target.value)}
                placeholder={t("policies.simulator.promptTextPlaceholder")}
              />
            </div>

            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="sim-at">{t("policies.simulator.evaluatedAt")}</Label>
              <Input
                id="sim-at"
                value={evaluatedAt}
                onChange={(e) => setEvaluatedAt(e.target.value)}
                placeholder="2026-12-07T23:00:00Z"
              />
            </div>

            <div className="flex items-center gap-2">
              <Switch id="sim-stream" checked={stream} onCheckedChange={setStream} />
              <Label htmlFor="sim-stream">{t("policies.simulator.stream")}</Label>
            </div>

            <div className="flex items-center gap-2">
              <Switch id="sim-tools" checked={hasTools} onCheckedChange={setHasTools} />
              <Label htmlFor="sim-tools">{t("policies.simulator.hasTools")}</Label>
            </div>

            <div className="flex items-center gap-2">
              <Switch id="sim-images" checked={hasImages} onCheckedChange={setHasImages} />
              <Label htmlFor="sim-images">{t("policies.simulator.hasImages")}</Label>
            </div>
          </div>

          <Button type="submit" disabled={runMutation.isPending}>
            <FlaskConicalIcon className="mr-1.5 size-4" />
            {t("policies.simulator.run")}
          </Button>

          {clientErr ? (
            <Alert variant="destructive">
              <AlertDescription>{clientErr}</AlertDescription>
            </Alert>
          ) : null}

          {!clientErr && runMutation.isError ? <ErrorAlert error={runMutation.error} /> : null}

          {policyResult ? (
            <div
              className="flex flex-col gap-3 rounded-lg border border-border bg-card p-4"
              data-testid="simulator-result"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h4 className="text-sm font-medium text-foreground">
                  {t("policies.simulator.resultHeading")}
                </h4>
                <Badge variant={policyResult.content_inspection_enabled ? "secondary" : "outline"}>
                  {t(
                    policyResult.content_inspection_enabled
                      ? "policies.simulator.contentOn"
                      : "policies.simulator.contentOff",
                  )}
                </Badge>
              </div>

              <Alert variant={effectiveDenied ? "destructive" : "default"}>
                <AlertTitle>
                  {t(
                    policyResult.denied
                      ? "policies.simulator.outcomeDenied"
                      : blockedByRouteProject
                        ? "policies.simulator.outcomeBlockedProject"
                        : effectiveDenied
                          ? "policies.simulator.outcomeDenied"
                          : "policies.simulator.outcomeAllowed",
                  )}
                </AlertTitle>
                {policyResult.denied && policyResult.denied_by_policy_name ? (
                  <AlertDescription>
                    {t("policies.simulator.deniedBy", {
                      name: policyResult.denied_by_policy_name,
                      id: policyResult.denied_by_policy_id ?? "",
                    })}
                  </AlertDescription>
                ) : blockedByRouteProject ? (
                  <AlertDescription>
                    {t("policies.simulator.overrides.project_not_allowed_on_route_group")}
                  </AlertDescription>
                ) : null}
              </Alert>

              {unified && unified.overrides.length > 0 ? (
                <div className="flex flex-col gap-1.5 rounded-md border border-warning/40 bg-warning/10 p-3 text-xs">
                  <div className="flex items-center gap-1.5 font-medium text-warning-foreground">
                    <AlertTriangleIcon className="size-3.5" />
                    <span>{t("policies.simulator.overridesHeading")}</span>
                  </div>
                  <ul className="flex list-disc flex-col gap-0.5 pl-4 text-muted-foreground">
                    {unified.overrides.map((ov) => (
                      <li key={ov}>{t(`policies.simulator.overrides.${ov}` as never)}</li>
                    ))}
                  </ul>
                </div>
              ) : null}

              {unified && !effectiveDenied ? (
                <div className="flex flex-col gap-2 border-t border-border pt-3 text-xs">
                  <span className="font-medium text-muted-foreground">
                    {t("policies.simulator.stageOutcome")}
                  </span>
                  {unified.effective_outcome.selected_provider_name ? (
                    <div className="rounded-md border bg-muted/30 px-3 py-2 font-mono text-xs">
                      {t("policies.simulator.selectedUpstream", {
                        provider: unified.effective_outcome.selected_provider_name,
                        model: unified.effective_outcome.selected_backend_model ?? "",
                        protocol: unified.effective_outcome.selected_protocol ?? "",
                      })}
                    </div>
                  ) : null}
                  <div className="flex flex-wrap gap-1.5">
                    {unified.effective_outcome.effective_reasoning_effort ? (
                      <Badge variant="secondary">
                        {t("policies.simulator.effectiveEffort", {
                          effort: t(
                            `policies.efforts.${unified.effective_outcome.effective_reasoning_effort}` as never,
                          ),
                        })}
                      </Badge>
                    ) : null}
                    {unified.effective_outcome.cap_max_tokens !== undefined ? (
                      <Badge variant="secondary">
                        {t("policies.summary.capTokens", {
                          tokens: unified.effective_outcome.cap_max_tokens,
                        })}
                      </Badge>
                    ) : null}
                    {unified.effective_outcome.pii_masking_effective ? (
                      <Badge variant="secondary">{t("policies.simulator.piiEffectiveOn")}</Badge>
                    ) : null}
                    {unified.effective_outcome.inject_system_prompt ? (
                      <Badge variant="secondary">
                        {t("policies.summary.injectSystemPrompt", {
                          mode: t(
                            `policies.summary.injectModes.${unified.effective_outcome.inject_system_prompt.mode}`,
                          ),
                        })}
                      </Badge>
                    ) : null}
                  </div>
                </div>
              ) : null}

              {unified && !effectiveDenied ? (
                <div className="flex flex-col gap-1.5 border-t border-border pt-3 text-xs">
                  <span className="font-medium text-muted-foreground">
                    {t("policies.simulator.stageContentRoute")}
                  </span>
                  {unified.content_route_stage.matched ? (
                    <span className="text-foreground">
                      {t("policies.simulator.contentRouteMatched", {
                        name: unified.content_route_stage.rule_name || "rule",
                        index: (unified.content_route_stage.target_member_index ?? 0) + 1,
                      })}
                    </span>
                  ) : (
                    <span className="text-muted-foreground">
                      {t("policies.simulator.contentRouteNoMatch")}
                    </span>
                  )}
                </div>
              ) : null}

              {unified ? (
                <div className="flex flex-col gap-1.5 border-t border-border pt-3 text-xs">
                  <span className="font-medium text-muted-foreground">
                    {t("policies.simulator.stageCandidates")}
                  </span>
                  {unified.candidate_order.length === 0 ? (
                    <span className="text-muted-foreground">
                      {t("policies.simulator.noCandidates")}
                    </span>
                  ) : (
                    <div className="flex flex-col gap-1.5">
                      {unified.candidate_order.map((c, idx) => (
                        <div
                          key={`${c.member_index}-${c.provider_id}-${c.backend_model}`}
                          className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-muted/20 px-3 py-1.5"
                        >
                          <div className="flex items-center gap-2 font-mono">
                            <span className="text-muted-foreground">#{idx + 1}</span>
                            <span className="font-medium text-foreground">{c.provider_name}</span>
                            <span>/</span>
                            <span>{c.backend_model}</span>
                            <Badge variant="outline" className="text-[10px]">
                              {c.protocol}
                            </Badge>
                          </div>
                          <div className="flex items-center gap-1">
                            {c.promoted_by === "content_rule" ? (
                              <Badge variant="secondary" className="text-[10px]">
                                {t("policies.simulator.promotedByRule")}
                              </Badge>
                            ) : c.promoted_by === "policy_prefer" ? (
                              <Badge variant="default" className="text-[10px]">
                                {t("policies.simulator.promotedByPolicy")}
                              </Badge>
                            ) : null}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              ) : null}

              {policyResult.skipped_content_policies > 0 ? (
                <p className="text-xs text-muted-foreground">
                  {t("policies.simulator.skippedContent", {
                    count: policyResult.skipped_content_policies,
                  })}
                </p>
              ) : null}

              {!unified && !policyResult.denied ? (
                <div className="flex flex-col gap-1.5">
                  <span className="text-xs font-medium text-muted-foreground">
                    {t("policies.simulator.effectiveActions")}
                  </span>
                  {policyResult.cap_max_tokens === undefined &&
                  !policyResult.set_reasoning_effort &&
                  !policyResult.prefer_provider_ids?.length &&
                  !policyResult.require_pii_redaction &&
                  !policyResult.inject_system_prompt ? (
                    <span className="text-xs text-muted-foreground">
                      {t("policies.simulator.noEffectiveActions")}
                    </span>
                  ) : (
                    <div className="flex flex-wrap gap-1.5">
                      {policyResult.cap_max_tokens !== undefined ? (
                        <Badge variant="secondary">
                          {t("policies.summary.capTokens", { tokens: policyResult.cap_max_tokens })}
                        </Badge>
                      ) : null}
                      {policyResult.set_reasoning_effort ? (
                        <Badge variant="secondary">
                          {t("policies.summary.effort", {
                            effort: t(`policies.efforts.${policyResult.set_reasoning_effort}`),
                          })}
                        </Badge>
                      ) : null}
                      {policyResult.prefer_provider_ids?.length ? (
                        <Badge variant="secondary">
                          {t("policies.summary.preferProviders", {
                            count: policyResult.prefer_provider_ids.length,
                          })}
                        </Badge>
                      ) : null}
                      {policyResult.require_pii_redaction ? (
                        <Badge variant="secondary">{t("policies.summary.requirePii")}</Badge>
                      ) : null}
                      {policyResult.inject_system_prompt ? (
                        <Badge variant="secondary">
                          {t("policies.summary.injectSystemPrompt", {
                            mode: t(
                              `policies.summary.injectModes.${policyResult.inject_system_prompt.mode}`,
                            ),
                          })}
                        </Badge>
                      ) : null}
                    </div>
                  )}
                </div>
              ) : null}

              <div className="flex flex-col gap-1.5 border-t border-border pt-3">
                <span className="text-xs font-medium text-muted-foreground">
                  {t("policies.simulator.matchedHeading")}
                </span>
                {policyResult.matched.length === 0 ? (
                  <span className="text-xs text-muted-foreground">
                    {t("policies.simulator.noMatched")}
                  </span>
                ) : (
                  <div className="flex flex-col gap-2">
                    {policyResult.matched.map((m) => (
                      <div
                        key={m.policy_id}
                        className="flex items-center justify-between rounded-md border border-border bg-muted/40 px-3 py-2 text-xs"
                      >
                        <div className="flex items-center gap-2">
                          <Badge variant="outline" className="font-mono">
                            {t("policies.table.priorityBadge", { priority: m.priority })}
                          </Badge>
                          <span className="font-medium text-foreground">{m.name}</span>
                        </div>
                        <Badge variant={m.mode === "enforce" ? "default" : "secondary"}>
                          {t(`policies.modes.${m.mode}`)}
                        </Badge>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </div>
          ) : null}
        </form>
      </SheetContent>
    </Sheet>
  );
}
