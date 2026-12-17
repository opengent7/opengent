import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CreateGatewayPolicyRequest,
  type GatewayPolicy,
  type GatewayPolicyActions,
  type GatewayPolicyCallerKind,
  type GatewayPolicyConditions,
  type GatewayPolicyEffort,
  type GatewayPolicyMode,
  type GatewayProvider,
  modelGatewayKeys,
  POLICY_CALLER_KINDS,
  POLICY_EFFORTS,
  POLICY_MODES,
  PROTOCOLS,
  type Protocol,
  type RouteGroup,
} from "~/features/model-gateway/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Project = components["schemas"]["Project"];
type TriBool = "any" | "yes" | "no";

type PolicyDialogProps = {
  tenant: string;
  policy: GatewayPolicy | null;
  projects: readonly Project[];
  providers: readonly GatewayProvider[];
  routeGroups: readonly RouteGroup[];
  refsReady?: { projects: boolean; providers: boolean; routeGroups: boolean };
  refsError?: boolean;
  onClose: () => void;
};

function toTri(v: boolean | undefined): TriBool {
  if (v === true) return "yes";
  if (v === false) return "no";
  return "any";
}

function fromTri(v: TriBool): boolean | undefined {
  if (v === "yes") return true;
  if (v === "no") return false;
  return undefined;
}

const MAX_LIST_ITEMS = 32;
const MAX_PRIORITY = 10_000;
const MAX_REQUEST_BYTES = 104_857_600;
const MAX_CAP_TOKENS = 1_000_000;
const MAX_MESSAGE_CHARS = 10_000_000;

function validModelSlugPattern(p: string): boolean {
  if (p.length === 0 || p.length > 128 || p === "*") return false;
  const prefix = p.endsWith("*") ? p.slice(0, -1) : p;
  if (prefix.length === 0 || prefix.includes("*")) return false;
  for (let i = 0; i < prefix.length; i++) {
    const code = prefix.charCodeAt(i);
    if (code < 0x21 || code > 0x7e) return false;
  }
  return true;
}

function hasControlChars(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) return true;
  }
  return false;
}

export function PolicyDialog({
  tenant,
  policy,
  projects,
  providers,
  routeGroups,
  refsReady = { projects: true, providers: true, routeGroups: true },
  refsError = false,
  onClose,
}: PolicyDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const isEdit = policy !== null;

  const [name, setName] = useState(policy?.name ?? "");
  const [description, setDescription] = useState(policy?.description ?? "");
  const [priority, setPriority] = useState(String(policy?.priority ?? 100));
  const [mode, setMode] = useState<GatewayPolicyMode>(policy?.mode ?? "enforce");
  const [enabled, setEnabled] = useState(policy?.enabled ?? true);

  const [callerKinds, setCallerKinds] = useState<GatewayPolicyCallerKind[]>(
    policy?.conditions.caller_kinds ?? [],
  );
  const [protocols, setProtocols] = useState<Protocol[]>(policy?.conditions.protocols ?? []);
  const [modelSlugsRaw, setModelSlugsRaw] = useState(
    (policy?.conditions.model_slugs ?? []).join(", "),
  );
  const [projectIds, setProjectIds] = useState<string[]>(policy?.conditions.project_ids ?? []);
  const [routeGroupIds, setRouteGroupIds] = useState<string[]>(
    policy?.conditions.route_group_ids ?? [],
  );
  const [stream, setStream] = useState<TriBool>(toTri(policy?.conditions.stream));
  const [requestBytesGt, setRequestBytesGt] = useState(
    policy?.conditions.request_bytes_gt !== undefined
      ? String(policy.conditions.request_bytes_gt)
      : "",
  );
  const [startHour, setStartHour] = useState(
    policy?.conditions.time_window_utc ? String(policy.conditions.time_window_utc.start_hour) : "",
  );
  const [endHour, setEndHour] = useState(
    policy?.conditions.time_window_utc ? String(policy.conditions.time_window_utc.end_hour) : "",
  );
  const [hasTools, setHasTools] = useState<TriBool>(toTri(policy?.conditions.has_tools));
  const [hasImages, setHasImages] = useState<TriBool>(toTri(policy?.conditions.has_images));
  const [minChars, setMinChars] = useState(
    policy?.conditions.min_message_chars !== undefined
      ? String(policy.conditions.min_message_chars)
      : "",
  );
  const [maxChars, setMaxChars] = useState(
    policy?.conditions.max_message_chars !== undefined
      ? String(policy.conditions.max_message_chars)
      : "",
  );
  const [promptRegexesRaw, setPromptRegexesRaw] = useState(
    (policy?.conditions.prompt_regexes ?? []).join("\n"),
  );

  const [actionKind, setActionKind] = useState<"guardrail" | "deny">(
    policy?.actions.deny ? "deny" : "guardrail",
  );
  const [capMaxTokens, setCapMaxTokens] = useState(
    policy?.actions.cap_max_tokens !== undefined ? String(policy.actions.cap_max_tokens) : "",
  );
  const [effort, setEffort] = useState<GatewayPolicyEffort | "">(
    policy?.actions.set_reasoning_effort ?? "",
  );
  const [preferProviderIds, setPreferProviderIds] = useState<string[]>(
    policy?.actions.prefer_provider_ids ?? [],
  );
  const [requirePii, setRequirePii] = useState(Boolean(policy?.actions.require_pii_redaction));
  const [sysPromptMode, setSysPromptMode] = useState<"" | "prepend" | "append" | "replace">(
    policy?.actions.inject_system_prompt?.mode ?? "",
  );
  const [sysPromptContent, setSysPromptContent] = useState(
    policy?.actions.inject_system_prompt?.content ?? "",
  );
  const [clientErr, setClientErr] = useState<string | null>(null);
  const draftSignature = JSON.stringify([
    name,
    description,
    priority,
    mode,
    enabled,
    callerKinds,
    protocols,
    modelSlugsRaw,
    projectIds,
    routeGroupIds,
    stream,
    requestBytesGt,
    startHour,
    endHour,
    hasTools,
    hasImages,
    minChars,
    maxChars,
    promptRegexesRaw,
    actionKind,
    capMaxTokens,
    effort,
    preferProviderIds,
    requirePii,
    sysPromptMode,
    sysPromptContent,
  ]);
  // 初始化后的快照作为未保存修改的基线。
  const [baselineSignature] = useState(draftSignature);
  const tenantDetail = useQuery(tenantQuery(tenant));
  const sp = tenantDetail.data?.security_policy;
  const contentRoutingOff = sp?.model_gateway_content_routing === false;
  const d129RegexEnabled = Boolean(
    sp?.platform_model_gateway_d129?.allow_policy_regex && sp?.model_gateway_policy_regex,
  );
  const d129SysPromptEnabled = Boolean(
    sp?.platform_model_gateway_d129?.allow_policy_system_prompt &&
    sp?.model_gateway_policy_system_prompt,
  );
  const usesContentConditions =
    hasTools !== "any" || hasImages !== "any" || minChars.trim() !== "" || maxChars.trim() !== "";

  const mutation = useApiMutation({
    mutationFn: (payload: CreateGatewayPolicyRequest) =>
      isEdit
        ? api.modelGatewayPolicies.update({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { policy: policy.id },
            body: payload,
          })
        : api.modelGatewayPolicies.create({
            headers: { "X-OpenGent-Tenant": tenant },
            body: payload,
          }),
    invalidate: [modelGatewayKeys.policies(tenant)],
    success: () =>
      t(isEdit ? "modelGateway:policies.toast.updated" : "modelGateway:policies.toast.created"),
    onSuccess: () => onClose(),
    toastError: false,
  });
  const closeGuard = useDirtyGuard({
    dirty: draftSignature !== baselineSignature,
    onClose,
    blocked: mutation.isPending,
  });

  const toggleIn = <T extends string>(list: readonly T[], value: T, set: (next: T[]) => void) => {
    set(list.includes(value) ? list.filter((x) => x !== value) : [...list, value]);
  };

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    setClientErr(null);
    mutation.reset();

    const trimmedName = name.trim();
    if (trimmedName.length === 0 || trimmedName.length > 80 || hasControlChars(trimmedName)) {
      setClientErr(t("modelGateway:policies.dialog.validationName"));
      return;
    }

    const trimmedDesc = description.trim();
    if (trimmedDesc.length > 256 || hasControlChars(trimmedDesc)) {
      setClientErr(t("modelGateway:policies.dialog.validationDescription"));
      return;
    }

    const trimmedPrio = priority.trim();
    const prio = Number(trimmedPrio);
    if (trimmedPrio === "" || !Number.isInteger(prio) || prio < 0 || prio > MAX_PRIORITY) {
      setClientErr(t("modelGateway:policies.dialog.validationPriority"));
      return;
    }

    const trimmedStart = startHour.trim();
    const trimmedEnd = endHour.trim();
    let timeWindow: GatewayPolicyConditions["time_window_utc"] | undefined;
    if (trimmedStart !== "" || trimmedEnd !== "") {
      const sh = Number(trimmedStart);
      const eh = Number(trimmedEnd);
      if (
        trimmedStart === "" ||
        trimmedEnd === "" ||
        !Number.isInteger(sh) ||
        !Number.isInteger(eh) ||
        sh === eh ||
        sh < 0 ||
        sh > 23 ||
        eh < 0 ||
        eh > 23
      ) {
        setClientErr(t("modelGateway:policies.dialog.validationWindow"));
        return;
      }
      timeWindow = { start_hour: sh, end_hour: eh };
    }

    const modelSlugs = modelSlugsRaw
      .split(/[\n,]/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (
      modelSlugs.length > MAX_LIST_ITEMS ||
      modelSlugs.some((slug) => !validModelSlugPattern(slug))
    ) {
      setClientErr(t("modelGateway:policies.dialog.validationModelSlugs"));
      return;
    }

    if (projectIds.length > MAX_LIST_ITEMS || routeGroupIds.length > MAX_LIST_ITEMS) {
      setClientErr(t("modelGateway:policies.dialog.validationListLimit"));
      return;
    }

    const parsedBytes = requestBytesGt.trim() !== "" ? Number(requestBytesGt) : undefined;
    if (
      parsedBytes !== undefined &&
      (!Number.isInteger(parsedBytes) || parsedBytes < 0 || parsedBytes > MAX_REQUEST_BYTES)
    ) {
      setClientErr(t("modelGateway:policies.dialog.validationRequestBytes"));
      return;
    }

    const parsedMin = minChars.trim() !== "" ? Number(minChars) : undefined;
    const parsedMax = maxChars.trim() !== "" ? Number(maxChars) : undefined;
    if (
      (parsedMin !== undefined &&
        (!Number.isInteger(parsedMin) || parsedMin < 0 || parsedMin > MAX_MESSAGE_CHARS)) ||
      (parsedMax !== undefined &&
        (!Number.isInteger(parsedMax) || parsedMax < 0 || parsedMax > MAX_MESSAGE_CHARS)) ||
      (parsedMin !== undefined && parsedMax !== undefined && parsedMin > parsedMax)
    ) {
      setClientErr(t("modelGateway:policies.dialog.validationMessageChars"));
      return;
    }

    const conditions: GatewayPolicyConditions = {};
    if (callerKinds.length > 0) conditions.caller_kinds = callerKinds;
    if (protocols.length > 0) conditions.protocols = protocols;
    if (modelSlugs.length > 0) conditions.model_slugs = modelSlugs;
    if (projectIds.length > 0) conditions.project_ids = projectIds;
    if (routeGroupIds.length > 0) conditions.route_group_ids = routeGroupIds;
    const streamVal = fromTri(stream);
    if (streamVal !== undefined) conditions.stream = streamVal;
    if (parsedBytes !== undefined) conditions.request_bytes_gt = parsedBytes;
    if (timeWindow) conditions.time_window_utc = timeWindow;
    const toolsVal = fromTri(hasTools);
    if (toolsVal !== undefined) conditions.has_tools = toolsVal;
    const imagesVal = fromTri(hasImages);
    if (imagesVal !== undefined) conditions.has_images = imagesVal;
    if (parsedMin !== undefined) conditions.min_message_chars = parsedMin;
    if (parsedMax !== undefined) conditions.max_message_chars = parsedMax;
    const regexList = promptRegexesRaw
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
    if (regexList.length > 8 || regexList.some((re) => re.length > 256 || hasControlChars(re))) {
      setClientErr(t("modelGateway:policies.dialog.validationPromptRegexes"));
      return;
    }
    if (regexList.length > 0) conditions.prompt_regexes = regexList;

    const actions: GatewayPolicyActions = {};
    if (actionKind === "deny") {
      actions.deny = true;
    } else {
      if (preferProviderIds.length > MAX_LIST_ITEMS) {
        setClientErr(t("modelGateway:policies.dialog.validationListLimit"));
        return;
      }
      if (capMaxTokens.trim() !== "") {
        const capNum = Number(capMaxTokens);
        if (!Number.isInteger(capNum) || capNum < 1 || capNum > MAX_CAP_TOKENS) {
          setClientErr(t("modelGateway:policies.dialog.validationCapMaxTokens"));
          return;
        }
        actions.cap_max_tokens = capNum;
      }
      if (effort !== "") actions.set_reasoning_effort = effort;
      if (preferProviderIds.length > 0) actions.prefer_provider_ids = preferProviderIds;
      if (requirePii) actions.require_pii_redaction = true;
      if (sysPromptMode !== "") {
        const trimmedSysPrompt = sysPromptContent.trim();
        if (trimmedSysPrompt === "" || trimmedSysPrompt.length > 8192) {
          setClientErr(t("modelGateway:policies.dialog.validationSystemPromptContent"));
          return;
        }
        actions.inject_system_prompt = {
          mode: sysPromptMode,
          content: trimmedSysPrompt,
        };
      }
      if (
        actions.cap_max_tokens === undefined &&
        !actions.set_reasoning_effort &&
        !actions.prefer_provider_ids?.length &&
        !actions.require_pii_redaction &&
        !actions.inject_system_prompt
      ) {
        setClientErr(t("modelGateway:policies.dialog.validationNoAction"));
        return;
      }
    }

    mutation.mutate({
      name: trimmedName,
      description: trimmedDesc,
      enabled,
      priority: prio,
      mode,
      conditions,
      actions,
    });
  };

  const projectIdSet = new Set(projects.map((p) => p.id));
  const staleProjectIds = projectIds.filter((id) => !projectIdSet.has(id));
  const routeGroupIdSet = new Set(routeGroups.map((rg) => rg.id));
  const staleRouteGroupIds = routeGroupIds.filter((id) => !routeGroupIdSet.has(id));
  const providerIdSet = new Set(providers.map((p) => p.id));
  const staleProviderIds = preferProviderIds.filter((id) => !providerIdSet.has(id));

  const triOptions: { value: TriBool; label: string }[] = [
    { value: "any", label: t("modelGateway:policies.dialog.triAny") },
    { value: "yes", label: t("modelGateway:policies.dialog.triYes") },
    { value: "no", label: t("modelGateway:policies.dialog.triNo") },
  ];

  return (
    <Dialog open onOpenChange={closeGuard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {t(
              isEdit
                ? "modelGateway:policies.dialog.editTitle"
                : "modelGateway:policies.dialog.createTitle",
            )}
          </DialogTitle>
          <DialogDescription>{t("modelGateway:policies.dialog.description")}</DialogDescription>
        </DialogHeader>

        <form noValidate onSubmit={handleSubmit} className="flex flex-col gap-5">
          {clientErr ? (
            <Alert variant="destructive">
              <AlertDescription>{clientErr}</AlertDescription>
            </Alert>
          ) : null}
          {!clientErr && mutation.isError ? <ErrorAlert error={mutation.error} /> : null}
          {refsError ? (
            <Alert>
              <AlertDescription>
                {t("modelGateway:policies.dialog.refsLoadWarning")}
              </AlertDescription>
            </Alert>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="policy-name">{t("modelGateway:policies.dialog.name")}</Label>
              <Input
                id="policy-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("modelGateway:policies.dialog.namePlaceholder")}
                required
                maxLength={80}
              />
            </div>

            <div className="flex flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="policy-desc">{t("modelGateway:policies.dialog.desc")}</Label>
              <Input
                id="policy-desc"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t("modelGateway:policies.dialog.descPlaceholder")}
                maxLength={256}
              />
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="policy-priority">{t("modelGateway:policies.dialog.priority")}</Label>
              <Input
                id="policy-priority"
                type="number"
                min={0}
                max={10000}
                value={priority}
                onChange={(e) => setPriority(e.target.value)}
                required
              />
            </div>

            <div className="flex flex-col gap-1.5">
              <Label>{t("modelGateway:policies.dialog.mode")}</Label>
              <OptionSelect
                label={t("modelGateway:policies.dialog.mode")}
                value={mode}
                onChange={(v) => setMode(v as GatewayPolicyMode)}
                options={POLICY_MODES.map((m) => ({
                  value: m,
                  label: t(`modelGateway:policies.modes.${m}`),
                }))}
              />
            </div>

            <div className="flex items-center gap-2 sm:col-span-2">
              <Switch id="policy-enabled" checked={enabled} onCheckedChange={setEnabled} />
              <Label htmlFor="policy-enabled">
                {t(
                  isEdit
                    ? "modelGateway:policies.dialog.enabledEdit"
                    : "modelGateway:policies.dialog.enabled",
                )}
              </Label>
            </div>
          </div>

          <div className="flex flex-col gap-3 rounded-lg border border-border bg-muted/30 p-4">
            <h4 className="text-sm font-medium text-foreground">
              {t("modelGateway:policies.dialog.conditionsHeading")}
            </h4>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5">
                <Label>{t("modelGateway:policies.dialog.callerKinds")}</Label>
                <div className="flex flex-wrap gap-1.5">
                  {POLICY_CALLER_KINDS.map((ck) => (
                    <Button
                      key={ck}
                      type="button"
                      size="sm"
                      variant={callerKinds.includes(ck) ? "default" : "outline"}
                      onClick={() => toggleIn(callerKinds, ck, setCallerKinds)}
                    >
                      {t(`modelGateway:policies.callerKinds.${ck}`)}
                    </Button>
                  ))}
                </div>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label>{t("modelGateway:policies.dialog.protocols")}</Label>
                <div className="flex flex-wrap gap-1.5">
                  {PROTOCOLS.map((pr) => (
                    <Button
                      key={pr}
                      type="button"
                      size="sm"
                      variant={protocols.includes(pr) ? "default" : "outline"}
                      onClick={() => toggleIn(protocols, pr, setProtocols)}
                    >
                      {pr}
                    </Button>
                  ))}
                </div>
              </div>
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="policy-models">{t("modelGateway:policies.dialog.modelSlugs")}</Label>
              <Textarea
                id="policy-models"
                rows={2}
                value={modelSlugsRaw}
                onChange={(e) => setModelSlugsRaw(e.target.value)}
                placeholder={t("modelGateway:policies.dialog.modelSlugsPlaceholder")}
              />
              {routeGroups.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1 pt-0.5">
                  <span className="text-[11px] text-muted-foreground">
                    {t("modelGateway:policies.dialog.modelSlugsQuickPick")}
                  </span>
                  {[...new Set(routeGroups.map((rg) => rg.model_slug).filter(Boolean))].map(
                    (slug) => {
                      const current = modelSlugsRaw
                        .split(/[\n,]/)
                        .map((s) => s.trim())
                        .filter(Boolean);
                      const active = current.includes(slug);
                      return (
                        <Button
                          key={slug}
                          type="button"
                          size="xs"
                          variant={active ? "default" : "outline"}
                          className="font-mono"
                          onClick={() => {
                            const next = active
                              ? current.filter((s) => s !== slug)
                              : [...current, slug];
                            setModelSlugsRaw(next.join(", "));
                          }}
                        >
                          {slug}
                        </Button>
                      );
                    },
                  )}
                </div>
              ) : null}
            </div>

            {projects.length > 0 || staleProjectIds.length > 0 ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("modelGateway:policies.dialog.projects")}</Label>
                <div className="flex flex-wrap gap-1.5">
                  {projects.map((p) => (
                    <Button
                      key={p.id}
                      type="button"
                      size="sm"
                      variant={projectIds.includes(p.id) ? "default" : "outline"}
                      onClick={() => toggleIn(projectIds, p.id, setProjectIds)}
                    >
                      {p.name}
                    </Button>
                  ))}
                  {staleProjectIds.map((id) => (
                    <Button
                      key={id}
                      type="button"
                      size="sm"
                      variant={refsReady.projects ? "destructive" : "secondary"}
                      onClick={() => toggleIn(projectIds, id, setProjectIds)}
                    >
                      {refsReady.projects
                        ? t("modelGateway:policies.dialog.unavailableRef", { id })
                        : id}
                    </Button>
                  ))}
                </div>
              </div>
            ) : null}

            {routeGroups.length > 0 || staleRouteGroupIds.length > 0 ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("modelGateway:policies.dialog.routeGroups")}</Label>
                <div className="flex flex-wrap gap-1.5">
                  {routeGroups.map((rg) => (
                    <Button
                      key={rg.id}
                      type="button"
                      size="sm"
                      variant={routeGroupIds.includes(rg.id) ? "default" : "outline"}
                      onClick={() => toggleIn(routeGroupIds, rg.id, setRouteGroupIds)}
                    >
                      {rg.name}
                    </Button>
                  ))}
                  {staleRouteGroupIds.map((id) => (
                    <Button
                      key={id}
                      type="button"
                      size="sm"
                      variant={refsReady.routeGroups ? "destructive" : "secondary"}
                      onClick={() => toggleIn(routeGroupIds, id, setRouteGroupIds)}
                    >
                      {refsReady.routeGroups
                        ? t("modelGateway:policies.dialog.unavailableRef", { id })
                        : id}
                    </Button>
                  ))}
                </div>
              </div>
            ) : null}

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5">
                <Label>{t("modelGateway:policies.dialog.stream")}</Label>
                <OptionSelect
                  label={t("modelGateway:policies.dialog.stream")}
                  value={stream}
                  onChange={(v) => setStream(v as TriBool)}
                  options={triOptions}
                />
              </div>

              <div className="flex flex-col gap-1.5">
                <Label htmlFor="policy-bytes">
                  {t("modelGateway:policies.dialog.requestBytesGt")}
                </Label>
                <Input
                  id="policy-bytes"
                  type="number"
                  min={0}
                  max={104857600}
                  value={requestBytesGt}
                  onChange={(e) => setRequestBytesGt(e.target.value)}
                />
              </div>
            </div>

            <div className="flex flex-col gap-1.5">
              <Label>{t("modelGateway:policies.dialog.timeWindow")}</Label>
              <div className="grid grid-cols-2 gap-3">
                <Input
                  type="number"
                  min={0}
                  max={23}
                  value={startHour}
                  onChange={(e) => setStartHour(e.target.value)}
                  placeholder={t("modelGateway:policies.dialog.startHour")}
                />
                <Input
                  type="number"
                  min={0}
                  max={23}
                  value={endHour}
                  onChange={(e) => setEndHour(e.target.value)}
                  placeholder={t("modelGateway:policies.dialog.endHour")}
                />
              </div>
            </div>

            <div className="mt-1 flex flex-col gap-2 border-t border-border pt-3">
              <p className="text-xs text-muted-foreground">
                {t("modelGateway:policies.dialog.contentSection")}
              </p>
              {contentRoutingOff && usesContentConditions ? (
                <Alert data-testid="policy-content-routing-off-warning">
                  <TriangleAlertIcon className="text-warning-foreground" />
                  <AlertTitle>{t("modelGateway:routeEditor.contentRoutingOffTitle")}</AlertTitle>
                  <AlertDescription>
                    {t("modelGateway:routeEditor.contentRoutingOffDesc")}{" "}
                    {t("modelGateway:routeEditor.contentRoutingOffHint")}
                  </AlertDescription>
                </Alert>
              ) : null}
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="flex flex-col gap-1.5">
                  <Label>{t("modelGateway:policies.dialog.hasTools")}</Label>
                  <OptionSelect
                    label={t("modelGateway:policies.dialog.hasTools")}
                    value={hasTools}
                    onChange={(v) => setHasTools(v as TriBool)}
                    options={triOptions}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label>{t("modelGateway:policies.dialog.hasImages")}</Label>
                  <OptionSelect
                    label={t("modelGateway:policies.dialog.hasImages")}
                    value={hasImages}
                    onChange={(v) => setHasImages(v as TriBool)}
                    options={triOptions}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="policy-min-chars">
                    {t("modelGateway:policies.dialog.minMessageChars")}
                  </Label>
                  <Input
                    id="policy-min-chars"
                    type="number"
                    min={0}
                    max={10000000}
                    value={minChars}
                    onChange={(e) => setMinChars(e.target.value)}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="policy-max-chars">
                    {t("modelGateway:policies.dialog.maxMessageChars")}
                  </Label>
                  <Input
                    id="policy-max-chars"
                    type="number"
                    min={0}
                    max={10000000}
                    value={maxChars}
                    onChange={(e) => setMaxChars(e.target.value)}
                  />
                </div>
              </div>
              <div className="flex flex-col gap-1.5 pt-1">
                <Label htmlFor="policy-prompt-regexes">
                  {t("modelGateway:policies.dialog.promptRegexes")}
                </Label>
                <Textarea
                  id="policy-prompt-regexes"
                  rows={2}
                  className="font-mono text-xs"
                  placeholder={t("modelGateway:policies.dialog.promptRegexesPlaceholder")}
                  value={promptRegexesRaw}
                  onChange={(e) => setPromptRegexesRaw(e.target.value)}
                />
                {!d129RegexEnabled && promptRegexesRaw.trim() !== "" ? (
                  <p className="text-xs text-muted-foreground">
                    {t("modelGateway:policies.dialog.promptRegexesDisabled")}
                  </p>
                ) : null}
              </div>
            </div>
          </div>

          <div className="flex flex-col gap-3 rounded-lg border border-border bg-muted/30 p-4">
            <h4 className="text-sm font-medium text-foreground">
              {t("modelGateway:policies.dialog.actionsHeading")}
            </h4>

            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                size="sm"
                variant={actionKind === "guardrail" ? "default" : "outline"}
                onClick={() => setActionKind("guardrail")}
              >
                {t("modelGateway:policies.dialog.actionGuardrail")}
              </Button>
              <Button
                type="button"
                size="sm"
                variant={actionKind === "deny" ? "destructive" : "outline"}
                onClick={() => setActionKind("deny")}
              >
                {t("modelGateway:policies.dialog.actionDeny")}
              </Button>
            </div>

            {actionKind === "deny" ? (
              <p className="text-xs text-muted-foreground">
                {t("modelGateway:policies.dialog.denyHelp")}
              </p>
            ) : (
              <div className="flex flex-col gap-3">
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="flex flex-col gap-1.5">
                    <Label htmlFor="policy-cap">
                      {t("modelGateway:policies.dialog.capMaxTokens")}
                    </Label>
                    <Input
                      id="policy-cap"
                      type="number"
                      min={1}
                      max={1000000}
                      value={capMaxTokens}
                      onChange={(e) => setCapMaxTokens(e.target.value)}
                    />
                  </div>
                  <div className="flex flex-col gap-1.5">
                    <Label>{t("modelGateway:policies.dialog.setReasoningEffort")}</Label>
                    <OptionSelect
                      label={t("modelGateway:policies.dialog.setReasoningEffort")}
                      value={effort || "__none__"}
                      onChange={(v) =>
                        setEffort(v === "__none__" ? "" : (v as GatewayPolicyEffort))
                      }
                      options={[
                        { value: "__none__", label: t("modelGateway:policies.dialog.effortUnset") },
                        ...POLICY_EFFORTS.map((ef) => ({
                          value: ef,
                          label: t(`modelGateway:policies.efforts.${ef}`),
                        })),
                      ]}
                    />
                  </div>
                </div>

                {providers.length > 0 || staleProviderIds.length > 0 ? (
                  <div className="flex flex-col gap-1.5">
                    <Label>{t("modelGateway:policies.dialog.preferProviders")}</Label>
                    <div className="flex flex-wrap gap-1.5">
                      {providers.map((p) => {
                        const rank = preferProviderIds.indexOf(p.id);
                        return (
                          <Button
                            key={p.id}
                            type="button"
                            size="sm"
                            variant={rank >= 0 ? "default" : "outline"}
                            onClick={() => toggleIn(preferProviderIds, p.id, setPreferProviderIds)}
                          >
                            {rank >= 0 ? (
                              <Badge
                                variant="secondary"
                                className="mr-1.5 px-1 font-mono text-[10px]"
                              >
                                #{rank + 1}
                              </Badge>
                            ) : null}
                            {p.name}
                          </Button>
                        );
                      })}
                      {staleProviderIds.map((id) => {
                        const rank = preferProviderIds.indexOf(id);
                        return (
                          <Button
                            key={id}
                            type="button"
                            size="sm"
                            variant={refsReady.providers ? "destructive" : "secondary"}
                            onClick={() => toggleIn(preferProviderIds, id, setPreferProviderIds)}
                          >
                            {rank >= 0 ? (
                              <Badge
                                variant="outline"
                                className="mr-1.5 px-1 font-mono text-[10px]"
                              >
                                #{rank + 1}
                              </Badge>
                            ) : null}
                            {refsReady.providers
                              ? t("modelGateway:policies.dialog.unavailableRef", { id })
                              : id}
                          </Button>
                        );
                      })}
                    </div>
                  </div>
                ) : null}

                <div className="flex items-center gap-2">
                  <Switch
                    id="policy-require-pii"
                    checked={requirePii}
                    onCheckedChange={setRequirePii}
                  />
                  <Label htmlFor="policy-require-pii">
                    {t("modelGateway:policies.dialog.requirePii")}
                  </Label>
                </div>

                <div className="flex flex-col gap-2 rounded-md border bg-background/60 p-3">
                  <div className="flex flex-col gap-1.5">
                    <Label>{t("modelGateway:policies.dialog.injectSystemPrompt")}</Label>
                    <OptionSelect
                      label={t("modelGateway:policies.dialog.injectSystemPrompt")}
                      value={sysPromptMode || "__none__"}
                      onChange={(v) =>
                        setSysPromptMode(
                          v === "__none__" ? "" : (v as "prepend" | "append" | "replace"),
                        )
                      }
                      options={[
                        {
                          value: "__none__",
                          label: t("modelGateway:policies.dialog.injectSystemPromptUnset"),
                        },
                        {
                          value: "prepend",
                          label: t("modelGateway:policies.dialog.injectSystemPromptPrepend"),
                        },
                        {
                          value: "append",
                          label: t("modelGateway:policies.dialog.injectSystemPromptAppend"),
                        },
                        {
                          value: "replace",
                          label: t("modelGateway:policies.dialog.injectSystemPromptReplace"),
                        },
                      ]}
                    />
                  </div>
                  {sysPromptMode !== "" ? (
                    <div className="flex flex-col gap-1.5">
                      <Label htmlFor="policy-sys-prompt-content">
                        {t("modelGateway:policies.dialog.injectSystemPromptContent")}
                      </Label>
                      <Textarea
                        id="policy-sys-prompt-content"
                        rows={3}
                        placeholder={t(
                          "modelGateway:policies.dialog.injectSystemPromptPlaceholder",
                        )}
                        value={sysPromptContent}
                        onChange={(e) => setSysPromptContent(e.target.value)}
                      />
                      {!d129SysPromptEnabled ? (
                        <p className="text-xs text-muted-foreground">
                          {t("modelGateway:policies.dialog.injectSystemPromptDisabled")}
                        </p>
                      ) : null}
                    </div>
                  ) : null}
                </div>
              </div>
            )}
          </div>

          {clientErr ? (
            <Alert variant="destructive">
              <AlertDescription>{clientErr}</AlertDescription>
            </Alert>
          ) : null}
          {!clientErr && mutation.isError ? <ErrorAlert error={mutation.error} /> : null}

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={mutation.isPending}
              onClick={closeGuard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={mutation.isPending}>
              {t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}
