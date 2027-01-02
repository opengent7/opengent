import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { FlaskConicalIcon, TriangleAlertIcon } from "~/components/icons";
import { memo, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchPicker } from "~/components/SearchPicker";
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
  allRouteGroupsQuery,
  type EvaluatePoliciesResponse,
  type GatewayPolicyCallerKind,
  POLICY_CALLER_KINDS,
  PROTOCOLS,
  type Protocol,
  type RouteGroup,
} from "~/features/model-gateway/api";
import { PolicyActionBadges } from "~/features/model-gateway/components/PolicyActionBadges";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

type Project = components["schemas"]["Project"];
type SimulateRoutingResponse = components["schemas"]["SimulateModelGatewayRoutingResponse"];

const ANY = "__any__";
const MAX_QUICK_PICKS = 12;
const MAX_REQUEST_BYTES = 104_857_600;
const MAX_MESSAGE_CHARS = 10_000_000;
const MAX_PROMPT_BYTES = 16_384;
const MAX_MATCHED_KEYWORDS = 16;
const SIM_LIST_VIRTUAL_THRESHOLD = 40;
const SIM_CANDIDATE_ROW_HEIGHT = 40;
const SIM_MATCHED_ROW_HEIGHT = 46;
const SIM_LIST_VIEWPORT_HEIGHT = 288;
const SIM_LIST_OVERSCAN = 6;
const EMPTY_PROJECTS: readonly Project[] = [];
const EMPTY_ROUTE_GROUPS: readonly RouteGroup[] = [];
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const PROTOCOL_OPTIONS = PROTOCOLS.map((p) => ({ value: p, label: p }));

type QuickPickItem = { value: string; label: string };

const CallerKindSelect = memo(function CallerKindSelect({
  value,
  onChange,
}: {
  value: GatewayPolicyCallerKind;
  onChange: (v: GatewayPolicyCallerKind) => void;
}) {
  const { t } = useTranslation("modelGateway");
  const options = POLICY_CALLER_KINDS.map((ck) => ({
    value: ck,
    label: t(`policies.callerKinds.${ck}`),
  }));
  return (
    <OptionSelect
      label={t("policies.simulator.callerKind")}
      value={value}
      onChange={(v) => onChange(v as GatewayPolicyCallerKind)}
      options={options}
    />
  );
});

const ProtocolSelect = memo(function ProtocolSelect({
  value,
  onChange,
}: {
  value: Protocol;
  onChange: (v: Protocol) => void;
}) {
  const { t } = useTranslation("modelGateway");
  return (
    <OptionSelect
      label={t("policies.simulator.protocol")}
      value={value}
      onChange={(v) => onChange(v as Protocol)}
      options={PROTOCOL_OPTIONS}
    />
  );
});

const ProjectIdSelect = memo(function ProjectIdSelect({
  projects,
  value,
  loading = false,
  onRequestLoadRef,
  onChange,
}: {
  projects: readonly Project[];
  value: string;
  loading?: boolean;
  onRequestLoadRef?: RefObject<(() => void) | null>;
  onChange: (v: string) => void;
}) {
  const { t } = useTranslation("modelGateway");
  const projectIdSet = new Set(projects.map((p) => p.id));
  const options = [
    { value: ANY, label: t("policies.simulator.anyOption") },
    ...projects.map((p) => ({ value: p.id, label: p.name })),
    ...(value && !projectIdSet.has(value) ? [{ value, label: value }] : []),
  ];
  return (
    <OptionSelect
      label={t("policies.simulator.projectId")}
      value={value || ANY}
      searchable
      loading={loading}
      onOpenChange={(open) => {
        if (open) onRequestLoadRef?.current?.();
      }}
      onChange={(v) => onChange(v === ANY ? "" : v)}
      options={options}
    />
  );
});

const RouteGroupSelect = memo(function RouteGroupSelect({
  routeGroups,
  value,
  loading = false,
  onRequestLoadRef,
  onRouteGroupChange,
  onModelSlugPick,
}: {
  routeGroups: readonly RouteGroup[];
  value: string;
  loading?: boolean;
  onRequestLoadRef?: RefObject<(() => void) | null>;
  onRouteGroupChange: (v: string) => void;
  onModelSlugPick: (slug: string) => void;
}) {
  const { t } = useTranslation("modelGateway");
  const routeGroupById = new Map(routeGroups.map((rg) => [rg.id, rg]));
  const options = [
    { value: ANY, label: t("policies.simulator.anyOption") },
    ...routeGroups.map((rg) => ({ value: rg.id, label: rg.name })),
    ...(value && !routeGroupById.has(value) ? [{ value, label: value }] : []),
  ];
  return (
    <OptionSelect
      label={t("policies.simulator.routeGroupId")}
      value={value || ANY}
      searchable
      loading={loading}
      onOpenChange={(open) => {
        if (open) onRequestLoadRef?.current?.();
      }}
      onChange={(v) => {
        const nextId = v === ANY ? "" : v;
        onRouteGroupChange(nextId);
        const picked = routeGroupById.get(nextId);
        if (picked) onModelSlugPick(picked.model_slug);
      }}
      options={options}
    />
  );
});

function QuickPickChipBar({
  label,
  items,
  mono = false,
  onPick,
}: {
  label: string;
  items: readonly QuickPickItem[];
  mono?: boolean;
  onPick: (value: string) => void;
}) {
  const { t } = useTranslation("common");
  const [search, setSearch] = useState("");
  if (items.length === 0) return null;
  const capped = items.length > MAX_QUICK_PICKS;
  const visible = capped ? items.slice(0, MAX_QUICK_PICKS) : items;
  return (
    <div className="flex flex-wrap items-center gap-1 pt-0.5">
      <span className="text-xs text-muted-foreground">{label}</span>
      {visible.map((item) => (
        <button
          key={item.value}
          type="button"
          onClick={() => onPick(item.value)}
          className={
            mono
              ? "rounded border bg-muted/40 px-1.5 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-muted"
              : "rounded border bg-muted/40 px-1.5 py-0.5 text-xs text-foreground transition-colors hover:bg-muted"
          }
        >
          {item.label}
        </button>
      ))}
      {capped ? (
        <SearchPicker
          label={label}
          triggerLabel={`${label} (${t("actions.showMore")})`}
          triggerClassName="h-6 w-auto gap-1 px-2 text-xs font-normal"
          placeholder={t("actions.showMore")}
          searchPlaceholder={t("search.placeholderGeneric")}
          emptyText={t("table.noMatch")}
          value={null}
          options={items as QuickPickItem[]}
          search={search}
          onSearchChange={setSearch}
          clientFilter
          onChange={(opt) => onPick(opt.value)}
        />
      ) : null}
    </div>
  );
}

const ModelSlugQuickPick = memo(function ModelSlugQuickPick({
  routeGroups,
  onPick,
}: {
  routeGroups: readonly RouteGroup[];
  onPick: (slug: string) => void;
}) {
  const { t } = useTranslation("modelGateway");
  const items: QuickPickItem[] = [
    ...new Set(routeGroups.map((rg) => rg.model_slug).filter(Boolean)),
  ].map((slug) => ({ value: slug, label: slug }));
  return (
    <QuickPickChipBar
      label={t("policies.simulator.modelSlugQuickPick")}
      items={items}
      mono
      onPick={onPick}
    />
  );
});

const ProjectQuickPick = memo(function ProjectQuickPick({
  projects,
  onPick,
}: {
  projects: readonly Project[];
  onPick: (id: string) => void;
}) {
  const { t } = useTranslation("modelGateway");
  const items: QuickPickItem[] = projects.map((p) => ({ value: p.id, label: p.name }));
  return (
    <QuickPickChipBar
      label={t("policies.simulator.projectQuickPick")}
      items={items}
      onPick={onPick}
    />
  );
});

type PolicySimulatorSheetProps = {
  tenant: string;
  canManage: boolean;
  projects?: readonly Project[];
  routeGroups?: readonly RouteGroup[];
  quickPickRouteGroups?: readonly RouteGroup[];
  initialModelSlug?: string;
  onClose: () => void;
};

type SimulationView =
  | { kind: "unified"; data: SimulateRoutingResponse }
  | { kind: "policyOnly"; data: EvaluatePoliciesResponse };

const CandidateOrderList = memo(function CandidateOrderList({
  candidates,
}: {
  candidates: SimulateRoutingResponse["candidate_order"];
}) {
  const { t } = useTranslation("modelGateway");
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLDivElement>({
      totalCount: candidates.length,
      estimatedRowHeight: SIM_CANDIDATE_ROW_HEIGHT,
      defaultViewportHeight: SIM_LIST_VIEWPORT_HEIGHT,
      threshold: SIM_LIST_VIRTUAL_THRESHOLD,
      overscan: SIM_LIST_OVERSCAN,
      resetKey: candidates,
      hasHeader: false,
    });
  const startOffset = virtualWindow?.startIndex ?? 0;
  const visibleCandidates = virtualWindow
    ? candidates.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : candidates;

  const renderRow = (c: SimulateRoutingResponse["candidate_order"][number], idx: number) => (
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-1.5">
      <div className="flex items-center gap-2 font-mono">
        <span className="text-muted-foreground">#{idx + 1}</span>
        <span className="font-medium text-foreground">{c.provider_name}</span>
        <span>/</span>
        <span>{c.backend_model}</span>
        <span className="text-xs text-muted-foreground">{c.protocol}</span>
      </div>
      <div className="flex items-center gap-1">
        {c.promoted_by === "content_rule" ? (
          <Badge variant="secondary" className="text-xs">
            {t("policies.simulator.promotedByRule")}
          </Badge>
        ) : c.promoted_by === "policy_prefer" ? (
          <Badge variant="default" className="text-xs">
            {t("policies.simulator.promotedByPolicy")}
          </Badge>
        ) : null}
      </div>
    </div>
  );

  if (isVirtualized) {
    return (
      <div
        ref={scrollerRef}
        data-testid="simulator-candidates-list"
        className="flex max-h-72 flex-col overflow-y-auto"
      >
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <div
            aria-hidden="true"
            data-slot="list-spacer"
            className="shrink-0"
            style={{ height: virtualWindow.topSpacer }}
          />
        ) : null}
        {visibleCandidates.map((c, i) => {
          const idx = startOffset + i;
          return (
            <div
              key={`${c.member_index}-${c.provider_id}-${c.backend_model}-${idx}`}
              ref={measureRow}
              data-virtual-index={idx}
              className="pb-1.5"
            >
              {renderRow(c, idx)}
            </div>
          );
        })}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <div
            aria-hidden="true"
            data-slot="list-spacer"
            className="shrink-0"
            style={{ height: virtualWindow.bottomSpacer }}
          />
        ) : null}
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-1.5">
      {visibleCandidates.map((c, idx) => (
        <div key={`${c.member_index}-${c.provider_id}-${c.backend_model}-${c.protocol}`}>
          {renderRow(c, idx)}
        </div>
      ))}
    </div>
  );
});

const MatchedPoliciesList = memo(function MatchedPoliciesList({
  matched,
}: {
  matched: EvaluatePoliciesResponse["matched"];
}) {
  const { t } = useTranslation("modelGateway");
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLDivElement>({
      totalCount: matched.length,
      estimatedRowHeight: SIM_MATCHED_ROW_HEIGHT,
      defaultViewportHeight: SIM_LIST_VIEWPORT_HEIGHT,
      threshold: SIM_LIST_VIRTUAL_THRESHOLD,
      overscan: SIM_LIST_OVERSCAN,
      resetKey: matched,
      hasHeader: false,
    });
  const startOffset = virtualWindow?.startIndex ?? 0;
  const visibleMatched = virtualWindow
    ? matched.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : matched;

  const renderRow = (m: EvaluatePoliciesResponse["matched"][number]) => (
    <div className="flex items-center justify-between rounded-md border border-border bg-muted/40 px-3 py-2 text-xs">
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
  );

  if (isVirtualized) {
    return (
      <div
        ref={scrollerRef}
        data-testid="simulator-matched-list"
        className="flex max-h-72 flex-col overflow-y-auto"
      >
        {virtualWindow && virtualWindow.topSpacer > 0 ? (
          <div
            aria-hidden="true"
            data-slot="list-spacer"
            className="shrink-0"
            style={{ height: virtualWindow.topSpacer }}
          />
        ) : null}
        {visibleMatched.map((m, i) => (
          <div
            key={m.policy_id}
            ref={measureRow}
            data-virtual-index={startOffset + i}
            className="pb-2"
          >
            {renderRow(m)}
          </div>
        ))}
        {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
          <div
            aria-hidden="true"
            data-slot="list-spacer"
            className="shrink-0"
            style={{ height: virtualWindow.bottomSpacer }}
          />
        ) : null}
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-2">
      {visibleMatched.map((m) => (
        <div key={m.policy_id}>{renderRow(m)}</div>
      ))}
    </div>
  );
});

const SimulationResultsPanel = memo(function SimulationResultsPanel({
  simView,
}: {
  simView: SimulationView;
}) {
  const { t } = useTranslation("modelGateway");
  const policyResult = simView.kind === "unified" ? simView.data.policy_stage : simView.data;
  const unified = simView.kind === "unified" ? simView.data : null;
  const effectiveDenied = unified
    ? !unified.effective_outcome.allowed
    : Boolean(policyResult.denied);
  const blockedByRouteProject = Boolean(
    unified?.overrides.includes("project_not_allowed_on_route_group"),
  );

  return (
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
            <TriangleAlertIcon className="size-3.5" />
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
          <PolicyActionBadges
            reasoningEffort={unified.effective_outcome.effective_reasoning_effort}
            effortLabel={
              unified.effective_outcome.effective_reasoning_effort
                ? t("policies.simulator.effectiveEffort", {
                    effort: t(
                      `policies.efforts.${unified.effective_outcome.effective_reasoning_effort}` as never,
                    ),
                  })
                : undefined
            }
            capMaxTokens={unified.effective_outcome.cap_max_tokens}
            requirePiiRedaction={unified.effective_outcome.pii_masking_effective}
            piiLabel={t("policies.simulator.piiEffectiveOn")}
            injectSystemPrompt={unified.effective_outcome.inject_system_prompt}
          />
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
            <span className="text-muted-foreground">{t("policies.simulator.noCandidates")}</span>
          ) : (
            <CandidateOrderList candidates={unified.candidate_order} />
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
            <PolicyActionBadges
              capMaxTokens={policyResult.cap_max_tokens}
              reasoningEffort={policyResult.set_reasoning_effort}
              preferProviderCount={policyResult.prefer_provider_ids?.length}
              requirePiiRedaction={policyResult.require_pii_redaction}
              injectSystemPrompt={policyResult.inject_system_prompt}
            />
          )}
        </div>
      ) : null}

      <div className="flex flex-col gap-1.5 border-t border-border pt-3">
        <span className="text-xs font-medium text-muted-foreground">
          {t("policies.simulator.matchedHeading")}
        </span>
        {policyResult.matched.length === 0 ? (
          <span className="text-xs text-muted-foreground">{t("policies.simulator.noMatched")}</span>
        ) : (
          <MatchedPoliciesList matched={policyResult.matched} />
        )}
      </div>
    </div>
  );
});

export function PolicySimulatorSheet({
  tenant,
  canManage,
  projects: projectsProp,
  routeGroups: routeGroupsProp,
  quickPickRouteGroups,
  initialModelSlug,
  onClose,
}: PolicySimulatorSheetProps) {
  const { t } = useTranslation("modelGateway");
  const [projectsOpened, setProjectsOpened] = useState(false);
  const [routeGroupsOpened, setRouteGroupsOpened] = useState(false);
  const deferredProjects = projectsProp === undefined;
  const deferredRouteGroups = routeGroupsProp === undefined;

  const projectsQuery = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: deferredProjects && projectsOpened,
    retry: false,
  });
  const routeGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: deferredRouteGroups && canManage && routeGroupsOpened,
    retry: false,
  });

  const projects = projectsProp ?? projectsQuery.data ?? EMPTY_PROJECTS;
  const routeGroups = routeGroupsProp ?? routeGroupsQuery.data ?? EMPTY_ROUTE_GROUPS;
  const quickPickGroups =
    routeGroupsProp ?? routeGroupsQuery.data ?? quickPickRouteGroups ?? EMPTY_ROUTE_GROUPS;

  const [callerKind, setCallerKind] = useState<GatewayPolicyCallerKind>("instance");
  const [protocol, setProtocol] = useState<Protocol>("anthropic");
  const [modelSlug, setModelSlug] = useState(
    initialModelSlug ?? quickPickGroups[0]?.model_slug ?? "claude-sonnet-4-5",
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

  const requestProjectsLoadRef = useRef<(() => void) | null>(null);
  const requestRouteGroupsLoadRef = useRef<(() => void) | null>(null);

  useLayoutEffect(() => {
    requestProjectsLoadRef.current = deferredProjects
      ? () => {
          setProjectsOpened(true);
          if (projectsQuery.isError && !projectsQuery.isFetching) {
            void projectsQuery.refetch({ cancelRefetch: false });
          }
        }
      : null;
    requestRouteGroupsLoadRef.current = deferredRouteGroups
      ? () => {
          setRouteGroupsOpened(true);
          if (routeGroupsQuery.isError && !routeGroupsQuery.isFetching) {
            void routeGroupsQuery.refetch({ cancelRefetch: false });
          }
        }
      : null;
  });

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

  const showProjectSelect =
    canManage &&
    (deferredProjects ? !projectsQuery.isSuccess || projects.length > 0 : projects.length > 0);
  const showRouteGroupSelect =
    canManage &&
    (deferredRouteGroups
      ? !routeGroupsQuery.isSuccess || routeGroups.length > 0
      : routeGroups.length > 0);

  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <SheetContent className="w-full overflow-y-auto sm:max-w-xl">
        <SheetHeader>
          <SheetTitle>{t("policies.simulator.title")}</SheetTitle>
          <SheetDescription>{t("policies.simulator.description")}</SheetDescription>
        </SheetHeader>

        <form noValidate onSubmit={handleSubmit} className="flex flex-col gap-4 px-6 pb-6">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label>{t("policies.simulator.callerKind")}</Label>
              <CallerKindSelect value={callerKind} onChange={setCallerKind} />
            </div>

            <div className="flex flex-col gap-1.5">
              <Label>{t("policies.simulator.protocol")}</Label>
              <ProtocolSelect value={protocol} onChange={setProtocol} />
            </div>

            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="sim-model">{t("policies.simulator.modelSlug")}</Label>
              <Input
                id="sim-model"
                value={modelSlug}
                onChange={(e) => setModelSlug(e.target.value)}
                placeholder={t("policies.simulator.modelSlugPlaceholder")}
              />
              <ModelSlugQuickPick routeGroups={quickPickGroups} onPick={setModelSlug} />
            </div>

            {showProjectSelect ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("policies.simulator.projectId")}</Label>
                <ProjectIdSelect
                  projects={projects}
                  value={projectId}
                  loading={deferredProjects && projectsQuery.isFetching}
                  onRequestLoadRef={requestProjectsLoadRef}
                  onChange={setProjectId}
                />
              </div>
            ) : (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="sim-project-id">{t("policies.simulator.projectId")}</Label>
                <Input
                  id="sim-project-id"
                  value={projectId}
                  onFocus={() => requestProjectsLoadRef.current?.()}
                  onChange={(e) => setProjectId(e.target.value)}
                  placeholder={t("policies.simulator.projectIdPlaceholder")}
                />
                <ProjectQuickPick projects={projects} onPick={setProjectId} />
              </div>
            )}

            {showRouteGroupSelect ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("policies.simulator.routeGroupId")}</Label>
                <RouteGroupSelect
                  routeGroups={routeGroups}
                  value={routeGroupId}
                  loading={deferredRouteGroups && routeGroupsQuery.isFetching}
                  onRequestLoadRef={requestRouteGroupsLoadRef}
                  onRouteGroupChange={setRouteGroupId}
                  onModelSlugPick={setModelSlug}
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
                  <p className="text-xs text-muted-foreground">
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
            <FlaskConicalIcon data-icon="inline-start" />
            {t("policies.simulator.run")}
          </Button>

          {clientErr ? (
            <Alert variant="destructive">
              <AlertDescription>{clientErr}</AlertDescription>
            </Alert>
          ) : null}

          {!clientErr && runMutation.isError ? <ErrorAlert error={runMutation.error} /> : null}

          {simView ? <SimulationResultsPanel simView={simView} /> : null}
        </form>
      </SheetContent>
    </Sheet>
  );
}
