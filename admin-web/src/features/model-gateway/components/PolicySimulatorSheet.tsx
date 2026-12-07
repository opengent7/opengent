import type { components } from "@opengent/sdk";
import { FlaskConicalIcon } from "lucide-react";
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

const ANY = "__any__";
const MAX_REQUEST_BYTES = 104_857_600;
const MAX_MESSAGE_CHARS = 10_000_000;
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

type PolicySimulatorSheetProps = {
  canManage: boolean;
  projects: readonly Project[];
  routeGroups: readonly RouteGroup[];
  onClose: () => void;
};

/**
 * 租户级声明式模型网关策略干跑模拟器抽屉（D-127）：
 * 仅提交合成请求元数据与可选结构指标，在服务端纯内存中评估当前启用的策略并返回命中轨迹。
 */
export function PolicySimulatorSheet({
  canManage,
  projects,
  routeGroups,
  onClose,
}: PolicySimulatorSheetProps) {
  const { t } = useTranslation("modelGateway");
  const [callerKind, setCallerKind] = useState<GatewayPolicyCallerKind>("instance");
  const [protocol, setProtocol] = useState<Protocol>("anthropic");
  const [modelSlug, setModelSlug] = useState("claude-sonnet-4-5");
  const [projectId, setProjectId] = useState("");
  const [routeGroupId, setRouteGroupId] = useState("");
  const [stream, setStream] = useState(true);
  const [requestBytes, setRequestBytes] = useState("2048");
  const [evaluatedAt, setEvaluatedAt] = useState("");
  const [hasTools, setHasTools] = useState(false);
  const [hasImages, setHasImages] = useState(false);
  const [messageChars, setMessageChars] = useState("500");
  const [clientErr, setClientErr] = useState<string | null>(null);
  const [result, setResult] = useState<EvaluatePoliciesResponse | null>(null);

  const runMutation = useApiMutation({
    mutationFn: (payload: {
      requestBytes: number;
      messageChars: number;
      evaluatedAt?: string;
      projectId?: string;
      routeGroupId?: string;
    }) =>
      api.modelGatewayPolicies.evaluate({
        body: {
          caller_kind: callerKind,
          protocol,
          model_slug: modelSlug.trim() || undefined,
          project_id: payload.projectId,
          route_group_id: payload.routeGroupId,
          stream,
          request_bytes: payload.requestBytes,
          evaluated_at: payload.evaluatedAt,
          has_tools: hasTools,
          has_images: hasImages,
          message_chars: payload.messageChars,
        },
      }),
    onSuccess: (res) => setResult(res),
  });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    setClientErr(null);
    runMutation.reset();

    const bytesNum = requestBytes.trim() !== "" ? Number(requestBytes) : 0;
    if (!Number.isInteger(bytesNum) || bytesNum < 0 || bytesNum > MAX_REQUEST_BYTES) {
      setResult(null);
      setClientErr(t("policies.simulator.validationBytes"));
      return;
    }

    const charsNum = messageChars.trim() !== "" ? Number(messageChars) : 0;
    if (!Number.isInteger(charsNum) || charsNum < 0 || charsNum > MAX_MESSAGE_CHARS) {
      setResult(null);
      setClientErr(t("policies.simulator.validationChars"));
      return;
    }

    const trimmedAt = evaluatedAt.trim();
    if (trimmedAt !== "" && (!RFC3339_RE.test(trimmedAt) || Number.isNaN(Date.parse(trimmedAt)))) {
      setResult(null);
      setClientErr(t("policies.simulator.validationEvaluatedAt"));
      return;
    }

    const resolvedProject = projectId.trim() || undefined;
    const resolvedRouteGroup = routeGroupId.trim() || undefined;

    setResult(null);
    runMutation.mutate({
      requestBytes: bytesNum,
      messageChars: charsNum,
      evaluatedAt: trimmedAt || undefined,
      projectId: resolvedProject,
      routeGroupId: resolvedRouteGroup,
    });
  };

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
              </div>
            )}

            {canManage && routeGroups.length > 0 ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("policies.simulator.routeGroupId")}</Label>
                <OptionSelect
                  label={t("policies.simulator.routeGroupId")}
                  value={routeGroupId || ANY}
                  onChange={(v) => setRouteGroupId(v === ANY ? "" : v)}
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

          {result ? (
            <div
              className="flex flex-col gap-3 rounded-lg border border-border bg-card p-4"
              data-testid="simulator-result"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h4 className="text-sm font-medium text-foreground">
                  {t("policies.simulator.resultHeading")}
                </h4>
                <Badge variant={result.content_inspection_enabled ? "secondary" : "outline"}>
                  {t(
                    result.content_inspection_enabled
                      ? "policies.simulator.contentOn"
                      : "policies.simulator.contentOff",
                  )}
                </Badge>
              </div>

              <Alert variant={result.denied ? "destructive" : "default"}>
                <AlertTitle>
                  {t(
                    result.denied
                      ? "policies.simulator.outcomeDenied"
                      : "policies.simulator.outcomeAllowed",
                  )}
                </AlertTitle>
                {result.denied && result.denied_by_policy_name ? (
                  <AlertDescription>
                    {t("policies.simulator.deniedBy", {
                      name: result.denied_by_policy_name,
                      id: result.denied_by_policy_id ?? "",
                    })}
                  </AlertDescription>
                ) : null}
              </Alert>

              {result.skipped_content_policies > 0 ? (
                <p className="text-xs text-muted-foreground">
                  {t("policies.simulator.skippedContent", {
                    count: result.skipped_content_policies,
                  })}
                </p>
              ) : null}

              {!result.denied ? (
                <div className="flex flex-col gap-1.5">
                  <span className="text-xs font-medium text-muted-foreground">
                    {t("policies.simulator.effectiveActions")}
                  </span>
                  {result.cap_max_tokens === undefined &&
                  !result.set_reasoning_effort &&
                  !result.prefer_provider_ids?.length &&
                  !result.require_pii_redaction ? (
                    <span className="text-xs text-muted-foreground">
                      {t("policies.simulator.noEffectiveActions")}
                    </span>
                  ) : (
                    <div className="flex flex-wrap gap-1.5">
                      {result.cap_max_tokens !== undefined ? (
                        <Badge variant="secondary">
                          {t("policies.summary.capTokens", { tokens: result.cap_max_tokens })}
                        </Badge>
                      ) : null}
                      {result.set_reasoning_effort ? (
                        <Badge variant="secondary">
                          {t("policies.summary.effort", {
                            effort: t(`policies.efforts.${result.set_reasoning_effort}`),
                          })}
                        </Badge>
                      ) : null}
                      {result.prefer_provider_ids?.length ? (
                        <Badge variant="secondary">
                          {t("policies.summary.preferProviders", {
                            count: result.prefer_provider_ids.length,
                          })}
                        </Badge>
                      ) : null}
                      {result.require_pii_redaction ? (
                        <Badge variant="secondary">{t("policies.summary.requirePii")}</Badge>
                      ) : null}
                    </div>
                  )}
                </div>
              ) : null}

              <div className="flex flex-col gap-1.5 border-t border-border pt-3">
                <span className="text-xs font-medium text-muted-foreground">
                  {t("policies.simulator.matchedHeading")}
                </span>
                {result.matched.length === 0 ? (
                  <span className="text-xs text-muted-foreground">
                    {t("policies.simulator.noMatched")}
                  </span>
                ) : (
                  <div className="flex flex-col gap-2">
                    {result.matched.map((m) => (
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
