import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { type Dispatch, memo, type SetStateAction, useState } from "react";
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

export type PolicyDialogBodyProps = {
  tenant: string;
  policy: GatewayPolicy | null;
  projects: readonly Project[];
  providers: readonly GatewayProvider[];
  routeGroups: readonly RouteGroup[];
  refsReady?: { projects: boolean; providers: boolean; routeGroups: boolean };
  refsError?: boolean;
  onClose: () => void;
};

export type PolicyDraftSnapshot = {
  name: string;
  description: string;
  priority: string;
  mode: GatewayPolicyMode;
  enabled: boolean;
  callerKinds: readonly GatewayPolicyCallerKind[];
  protocols: readonly Protocol[];
  modelSlugsRaw: string;
  projectIds: readonly string[];
  routeGroupIds: readonly string[];
  stream: TriBool;
  requestBytesGt: string;
  startHour: string;
  endHour: string;
  hasTools: TriBool;
  hasImages: TriBool;
  minChars: string;
  maxChars: string;
  promptRegexesRaw: string;
  actionKind: "guardrail" | "deny";
  capMaxTokens: string;
  effort: GatewayPolicyEffort | "";
  preferProviderIds: readonly string[];
  requirePii: boolean;
  sysPromptMode: "" | "prepend" | "append" | "replace";
  sysPromptContent: string;
};

function sameStringArray(a: readonly string[], b: readonly string[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function isPolicyDraftDirty(
  current: PolicyDraftSnapshot,
  baseline: PolicyDraftSnapshot,
): boolean {
  return (
    current.name !== baseline.name ||
    current.description !== baseline.description ||
    current.priority !== baseline.priority ||
    current.mode !== baseline.mode ||
    current.enabled !== baseline.enabled ||
    current.modelSlugsRaw !== baseline.modelSlugsRaw ||
    current.stream !== baseline.stream ||
    current.requestBytesGt !== baseline.requestBytesGt ||
    current.startHour !== baseline.startHour ||
    current.endHour !== baseline.endHour ||
    current.hasTools !== baseline.hasTools ||
    current.hasImages !== baseline.hasImages ||
    current.minChars !== baseline.minChars ||
    current.maxChars !== baseline.maxChars ||
    current.promptRegexesRaw !== baseline.promptRegexesRaw ||
    current.actionKind !== baseline.actionKind ||
    current.capMaxTokens !== baseline.capMaxTokens ||
    current.effort !== baseline.effort ||
    current.requirePii !== baseline.requirePii ||
    current.sysPromptMode !== baseline.sysPromptMode ||
    current.sysPromptContent !== baseline.sysPromptContent ||
    !sameStringArray(current.callerKinds, baseline.callerKinds) ||
    !sameStringArray(current.protocols, baseline.protocols) ||
    !sameStringArray(current.projectIds, baseline.projectIds) ||
    !sameStringArray(current.routeGroupIds, baseline.routeGroupIds) ||
    !sameStringArray(current.preferProviderIds, baseline.preferProviderIds)
  );
}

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

function parseModelSlugs(raw: string): string[] {
  return raw
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

const MAX_LIST_ITEMS = 32;
const MAX_PRIORITY = 10_000;
const MAX_REQUEST_BYTES = 104_857_600;
const MAX_CAP_TOKENS = 1_000_000;
const MAX_MESSAGE_CHARS = 10_000_000;
const EMPTY_STRING_LIST: readonly string[] = [];

const MemoOptionSelect = memo(OptionSelect);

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

const RefToggleField = memo(function RefToggleField({
  label,
  items,
  selectedIds,
  refsReady,
  checkStale = false,
  onToggle,
  onSelectedIdsChange,
  ranked = false,
}: {
  label: string;
  items: readonly { id: string; name: string }[];
  selectedIds: readonly string[];
  refsReady: boolean;
  checkStale?: boolean;
  onToggle?: (id: string) => void;
  onSelectedIdsChange?: Dispatch<SetStateAction<string[]>>;
  ranked?: boolean;
}) {
  const { t } = useTranslation(["common", "modelGateway"]);
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const pageSize = 40;
  const staleIds = (() => {
    if (!checkStale || selectedIds.length === 0) return EMPTY_STRING_LIST;
    const knownIds = new Set(items.map((item) => item.id));
    return selectedIds.filter((id) => !knownIds.has(id));
  })();
  const large = items.length + staleIds.length > pageSize;
  const needle = large ? query.trim().toLowerCase() : "";
  const matches = needle
    ? items.filter(
        (item) =>
          item.name.toLowerCase().includes(needle) || item.id.toLowerCase().includes(needle),
      )
    : items;
  const stale = needle ? staleIds.filter((id) => id.toLowerCase().includes(needle)) : staleIds;
  const count = matches.length + stale.length;
  const current = Math.min(page, Math.max(0, Math.ceil(count / pageSize) - 1));
  const start = current * pageSize;
  const ranks = new Map(selectedIds.map((id, index) => [id, index]));
  if (items.length === 0 && staleIds.length === 0) return null;
  const handleToggle = (id: string) => {
    if (onToggle) {
      onToggle(id);
      return;
    }
    onSelectedIdsChange?.((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id],
    );
  };
  const renderRank = (id: string, variant: "secondary" | "outline") => {
    if (!ranked) return null;
    const rank = ranks.get(id);
    if (rank === undefined) return null;
    return (
      <Badge variant={variant} className="mr-1.5 px-1 font-mono text-xs">
        #{rank + 1}
      </Badge>
    );
  };
  return (
    <div className="flex flex-col gap-1.5">
      <Label>{label}</Label>
      {large ? (
        <div className="flex items-center gap-2">
          <Input
            aria-label={label}
            placeholder={t("common:search.placeholderGeneric")}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setPage(0);
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter") e.preventDefault();
            }}
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={current === 0}
            onClick={() => setPage(current - 1)}
          >
            {t("common:table.prev")}
          </Button>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={start + pageSize >= count}
            onClick={() => setPage(current + 1)}
          >
            {t("common:table.next")}
          </Button>
        </div>
      ) : null}
      {count === 0 ? (
        <span className="text-xs text-muted-foreground">{t("common:table.noMatch")}</span>
      ) : null}
      <div className="flex flex-wrap gap-1.5">
        {matches.slice(start, start + pageSize).map((item) => (
          <Button
            key={item.id}
            type="button"
            size="sm"
            variant={ranks.has(item.id) ? "default" : "outline"}
            onClick={() => handleToggle(item.id)}
          >
            {renderRank(item.id, "secondary")}
            {item.name}
          </Button>
        ))}
        {stale
          .slice(
            Math.max(0, start - matches.length),
            Math.max(0, start + pageSize - matches.length),
          )
          .map((id) => (
            <Button
              key={id}
              type="button"
              size="sm"
              variant={refsReady ? "destructive" : "secondary"}
              onClick={() => handleToggle(id)}
            >
              {renderRank(id, "outline")}
              {refsReady ? t("modelGateway:policies.dialog.unavailableRef", { id }) : id}
            </Button>
          ))}
      </div>
    </div>
  );
});

const PolicyModeSelect = memo(function PolicyModeSelect({
  mode,
  onModeChange,
}: {
  mode: GatewayPolicyMode;
  onModeChange: Dispatch<SetStateAction<GatewayPolicyMode>>;
}) {
  const { t } = useTranslation("modelGateway");
  const modeOptions = POLICY_MODES.map((m) => ({
    value: m,
    label: t(`policies.modes.${m}`),
  }));
  return (
    <MemoOptionSelect
      label={t("policies.dialog.mode")}
      value={mode}
      onChange={(v) => onModeChange(v as GatewayPolicyMode)}
      options={modeOptions}
    />
  );
});

const PolicyConditionsSection = memo(function PolicyConditionsSection({
  callerKinds,
  onCallerKindsChange,
  protocols,
  onProtocolsChange,
  modelSlugsRaw,
  onModelSlugsRawChange,
  projects,
  projectIds,
  projectsReady,
  onProjectIdsChange,
  routeGroups,
  routeGroupIds,
  routeGroupsReady,
  onRouteGroupIdsChange,
  stream,
  onStreamChange,
  requestBytesGt,
  onRequestBytesGtChange,
  startHour,
  onStartHourChange,
  endHour,
  onEndHourChange,
  contentRoutingOff,
  hasTools,
  onHasToolsChange,
  hasImages,
  onHasImagesChange,
  minChars,
  onMinCharsChange,
  maxChars,
  onMaxCharsChange,
  promptRegexesRaw,
  onPromptRegexesRawChange,
  d129RegexEnabled,
}: {
  callerKinds: readonly GatewayPolicyCallerKind[];
  onCallerKindsChange: Dispatch<SetStateAction<GatewayPolicyCallerKind[]>>;
  protocols: readonly Protocol[];
  onProtocolsChange: Dispatch<SetStateAction<Protocol[]>>;
  modelSlugsRaw: string;
  onModelSlugsRawChange: Dispatch<SetStateAction<string>>;
  projects: readonly Project[];
  projectIds: readonly string[];
  projectsReady: boolean;
  onProjectIdsChange: Dispatch<SetStateAction<string[]>>;
  routeGroups: readonly RouteGroup[];
  routeGroupIds: readonly string[];
  routeGroupsReady: boolean;
  onRouteGroupIdsChange: Dispatch<SetStateAction<string[]>>;
  stream: TriBool;
  onStreamChange: Dispatch<SetStateAction<TriBool>>;
  requestBytesGt: string;
  onRequestBytesGtChange: Dispatch<SetStateAction<string>>;
  startHour: string;
  onStartHourChange: Dispatch<SetStateAction<string>>;
  endHour: string;
  onEndHourChange: Dispatch<SetStateAction<string>>;
  contentRoutingOff: boolean;
  hasTools: TriBool;
  onHasToolsChange: Dispatch<SetStateAction<TriBool>>;
  hasImages: TriBool;
  onHasImagesChange: Dispatch<SetStateAction<TriBool>>;
  minChars: string;
  onMinCharsChange: Dispatch<SetStateAction<string>>;
  maxChars: string;
  onMaxCharsChange: Dispatch<SetStateAction<string>>;
  promptRegexesRaw: string;
  onPromptRegexesRawChange: Dispatch<SetStateAction<string>>;
  d129RegexEnabled: boolean;
}) {
  const { t } = useTranslation("modelGateway");
  const currentSlugs = parseModelSlugs(modelSlugsRaw);
  const modelSlugItems = [...new Set(routeGroups.map((rg) => rg.model_slug).filter(Boolean))].map(
    (id) => ({ id, name: id }),
  );
  const triOptions: { value: TriBool; label: string }[] = [
    { value: "any", label: t("policies.dialog.triAny") },
    { value: "yes", label: t("policies.dialog.triYes") },
    { value: "no", label: t("policies.dialog.triNo") },
  ];
  const usesContentConditions =
    hasTools !== "any" || hasImages !== "any" || minChars.trim() !== "" || maxChars.trim() !== "";

  const toggleCallerKind = (ck: GatewayPolicyCallerKind) => {
    onCallerKindsChange((prev) =>
      prev.includes(ck) ? prev.filter((x) => x !== ck) : [...prev, ck],
    );
  };
  const toggleProtocol = (pr: Protocol) => {
    onProtocolsChange((prev) => (prev.includes(pr) ? prev.filter((x) => x !== pr) : [...prev, pr]));
  };
  const toggleModelSlug = (slug: string) => {
    onModelSlugsRawChange((prev) => {
      const list = parseModelSlugs(prev);
      const next = list.includes(slug) ? list.filter((x) => x !== slug) : [...list, slug];
      return next.join(", ");
    });
  };

  return (
    <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-4">
      <h4 className="text-sm font-medium text-foreground">
        {t("policies.dialog.conditionsHeading")}
      </h4>

      <div className="grid gap-3 sm:grid-cols-2">
        <div className="flex flex-col gap-1.5">
          <Label>{t("policies.dialog.callerKinds")}</Label>
          <div className="flex flex-wrap gap-1.5">
            {POLICY_CALLER_KINDS.map((ck) => (
              <Button
                key={ck}
                type="button"
                size="sm"
                variant={callerKinds.includes(ck) ? "default" : "outline"}
                onClick={() => toggleCallerKind(ck)}
              >
                {t(`policies.callerKinds.${ck}`)}
              </Button>
            ))}
          </div>
        </div>

        <div className="flex flex-col gap-1.5">
          <Label>{t("policies.dialog.protocols")}</Label>
          <div className="flex flex-wrap gap-1.5">
            {PROTOCOLS.map((pr) => (
              <Button
                key={pr}
                type="button"
                size="sm"
                variant={protocols.includes(pr) ? "default" : "outline"}
                onClick={() => toggleProtocol(pr)}
              >
                {pr}
              </Button>
            ))}
          </div>
        </div>
      </div>

      <div className="flex flex-col gap-1.5">
        <Label htmlFor="policy-models">{t("policies.dialog.modelSlugs")}</Label>
        <Textarea
          id="policy-models"
          rows={2}
          value={modelSlugsRaw}
          onChange={(e) => onModelSlugsRawChange(e.target.value)}
          placeholder={t("policies.dialog.modelSlugsPlaceholder")}
        />
        <RefToggleField
          label={t("policies.dialog.modelSlugsQuickPick")}
          items={modelSlugItems}
          selectedIds={currentSlugs}
          refsReady
          onToggle={toggleModelSlug}
        />
      </div>

      <RefToggleField
        label={t("policies.dialog.projects")}
        items={projects}
        selectedIds={projectIds}
        refsReady={projectsReady}
        checkStale
        onSelectedIdsChange={onProjectIdsChange}
      />

      <RefToggleField
        label={t("policies.dialog.routeGroups")}
        items={routeGroups}
        selectedIds={routeGroupIds}
        refsReady={routeGroupsReady}
        checkStale
        onSelectedIdsChange={onRouteGroupIdsChange}
      />

      <div className="grid gap-3 sm:grid-cols-2">
        <div className="flex flex-col gap-1.5">
          <Label>{t("policies.dialog.stream")}</Label>
          <MemoOptionSelect
            label={t("policies.dialog.stream")}
            value={stream}
            onChange={(v) => onStreamChange(v as TriBool)}
            options={triOptions}
          />
        </div>

        <div className="flex flex-col gap-1.5">
          <Label htmlFor="policy-bytes">{t("policies.dialog.requestBytesGt")}</Label>
          <Input
            id="policy-bytes"
            type="number"
            min={0}
            max={104857600}
            value={requestBytesGt}
            onChange={(e) => onRequestBytesGtChange(e.target.value)}
          />
        </div>
      </div>

      <div className="flex flex-col gap-1.5">
        <Label>{t("policies.dialog.timeWindow")}</Label>
        <div className="grid grid-cols-2 gap-3">
          <Input
            type="number"
            min={0}
            max={23}
            value={startHour}
            onChange={(e) => onStartHourChange(e.target.value)}
            placeholder={t("policies.dialog.startHour")}
          />
          <Input
            type="number"
            min={0}
            max={23}
            value={endHour}
            onChange={(e) => onEndHourChange(e.target.value)}
            placeholder={t("policies.dialog.endHour")}
          />
        </div>
      </div>

      <div className="mt-1 flex flex-col gap-2 border-t border-border pt-3">
        <p className="text-xs text-muted-foreground">{t("policies.dialog.contentSection")}</p>
        {contentRoutingOff && usesContentConditions ? (
          <Alert data-testid="policy-content-routing-off-warning">
            <TriangleAlertIcon className="text-warning-foreground" />
            <AlertTitle>{t("routeEditor.contentRoutingOffTitle")}</AlertTitle>
            <AlertDescription>
              {t("routeEditor.contentRoutingOffDesc")} {t("routeEditor.contentRoutingOffHint")}
            </AlertDescription>
          </Alert>
        ) : null}
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label>{t("policies.dialog.hasTools")}</Label>
            <MemoOptionSelect
              label={t("policies.dialog.hasTools")}
              value={hasTools}
              onChange={(v) => onHasToolsChange(v as TriBool)}
              options={triOptions}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label>{t("policies.dialog.hasImages")}</Label>
            <MemoOptionSelect
              label={t("policies.dialog.hasImages")}
              value={hasImages}
              onChange={(v) => onHasImagesChange(v as TriBool)}
              options={triOptions}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="policy-min-chars">{t("policies.dialog.minMessageChars")}</Label>
            <Input
              id="policy-min-chars"
              type="number"
              min={0}
              max={10000000}
              value={minChars}
              onChange={(e) => onMinCharsChange(e.target.value)}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="policy-max-chars">{t("policies.dialog.maxMessageChars")}</Label>
            <Input
              id="policy-max-chars"
              type="number"
              min={0}
              max={10000000}
              value={maxChars}
              onChange={(e) => onMaxCharsChange(e.target.value)}
            />
          </div>
        </div>
        <div className="flex flex-col gap-1.5 pt-1">
          <Label htmlFor="policy-prompt-regexes">{t("policies.dialog.promptRegexes")}</Label>
          <Textarea
            id="policy-prompt-regexes"
            rows={2}
            className="font-mono text-xs"
            placeholder={t("policies.dialog.promptRegexesPlaceholder")}
            value={promptRegexesRaw}
            onChange={(e) => onPromptRegexesRawChange(e.target.value)}
          />
          {!d129RegexEnabled && promptRegexesRaw.trim() !== "" ? (
            <p className="text-xs text-muted-foreground">
              {t("policies.dialog.promptRegexesDisabled")}
            </p>
          ) : null}
        </div>
      </div>
    </div>
  );
});

const PolicyActionsSection = memo(function PolicyActionsSection({
  actionKind,
  onActionKindChange,
  capMaxTokens,
  onCapMaxTokensChange,
  effort,
  onEffortChange,
  providers,
  preferProviderIds,
  providersReady,
  onPreferProviderIdsChange,
  requirePii,
  onRequirePiiChange,
  sysPromptMode,
  onSysPromptModeChange,
  sysPromptContent,
  onSysPromptContentChange,
  d129SysPromptEnabled,
}: {
  actionKind: "guardrail" | "deny";
  onActionKindChange: Dispatch<SetStateAction<"guardrail" | "deny">>;
  capMaxTokens: string;
  onCapMaxTokensChange: Dispatch<SetStateAction<string>>;
  effort: GatewayPolicyEffort | "";
  onEffortChange: Dispatch<SetStateAction<GatewayPolicyEffort | "">>;
  providers: readonly GatewayProvider[];
  preferProviderIds: readonly string[];
  providersReady: boolean;
  onPreferProviderIdsChange: Dispatch<SetStateAction<string[]>>;
  requirePii: boolean;
  onRequirePiiChange: Dispatch<SetStateAction<boolean>>;
  sysPromptMode: "" | "prepend" | "append" | "replace";
  onSysPromptModeChange: Dispatch<SetStateAction<"" | "prepend" | "append" | "replace">>;
  sysPromptContent: string;
  onSysPromptContentChange: Dispatch<SetStateAction<string>>;
  d129SysPromptEnabled: boolean;
}) {
  const { t } = useTranslation("modelGateway");
  const effortOptions = [
    { value: "__none__", label: t("policies.dialog.effortUnset") },
    ...POLICY_EFFORTS.map((ef) => ({
      value: ef,
      label: t(`policies.efforts.${ef}`),
    })),
  ];
  const sysPromptModeOptions = [
    {
      value: "__none__",
      label: t("policies.dialog.injectSystemPromptUnset"),
    },
    {
      value: "prepend",
      label: t("policies.dialog.injectSystemPromptPrepend"),
    },
    {
      value: "append",
      label: t("policies.dialog.injectSystemPromptAppend"),
    },
    {
      value: "replace",
      label: t("policies.dialog.injectSystemPromptReplace"),
    },
  ];
  return (
    <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-4">
      <h4 className="text-sm font-medium text-foreground">{t("policies.dialog.actionsHeading")}</h4>

      <div className="flex flex-wrap gap-2">
        <Button
          type="button"
          size="sm"
          variant={actionKind === "guardrail" ? "default" : "outline"}
          onClick={() => onActionKindChange("guardrail")}
        >
          {t("policies.dialog.actionGuardrail")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant={actionKind === "deny" ? "destructive" : "outline"}
          onClick={() => onActionKindChange("deny")}
        >
          {t("policies.dialog.actionDeny")}
        </Button>
      </div>

      {actionKind === "deny" ? (
        <p className="text-xs text-muted-foreground">{t("policies.dialog.denyHelp")}</p>
      ) : (
        <div className="flex flex-col gap-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="policy-cap">{t("policies.dialog.capMaxTokens")}</Label>
              <Input
                id="policy-cap"
                type="number"
                min={1}
                max={1000000}
                value={capMaxTokens}
                onChange={(e) => onCapMaxTokensChange(e.target.value)}
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label>{t("policies.dialog.setReasoningEffort")}</Label>
              <MemoOptionSelect
                label={t("policies.dialog.setReasoningEffort")}
                value={effort || "__none__"}
                onChange={(v) => onEffortChange(v === "__none__" ? "" : (v as GatewayPolicyEffort))}
                options={effortOptions}
              />
            </div>
          </div>

          <RefToggleField
            label={t("policies.dialog.preferProviders")}
            items={providers}
            selectedIds={preferProviderIds}
            refsReady={providersReady}
            checkStale
            onSelectedIdsChange={onPreferProviderIdsChange}
            ranked
          />

          <div className="flex items-center gap-2">
            <Switch
              id="policy-require-pii"
              checked={requirePii}
              onCheckedChange={onRequirePiiChange}
            />
            <Label htmlFor="policy-require-pii">{t("policies.dialog.requirePii")}</Label>
          </div>

          <div className="flex flex-col gap-2 rounded-md border bg-background/60 p-3">
            <div className="flex flex-col gap-1.5">
              <Label>{t("policies.dialog.injectSystemPrompt")}</Label>
              <MemoOptionSelect
                label={t("policies.dialog.injectSystemPrompt")}
                value={sysPromptMode || "__none__"}
                onChange={(v) =>
                  onSysPromptModeChange(
                    v === "__none__" ? "" : (v as "prepend" | "append" | "replace"),
                  )
                }
                options={sysPromptModeOptions}
              />
            </div>
            {sysPromptMode !== "" ? (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="policy-sys-prompt-content">
                  {t("policies.dialog.injectSystemPromptContent")}
                </Label>
                <Textarea
                  id="policy-sys-prompt-content"
                  rows={3}
                  placeholder={t("policies.dialog.injectSystemPromptPlaceholder")}
                  value={sysPromptContent}
                  onChange={(e) => onSysPromptContentChange(e.target.value)}
                />
                {!d129SysPromptEnabled ? (
                  <p className="text-xs text-muted-foreground">
                    {t("policies.dialog.injectSystemPromptDisabled")}
                  </p>
                ) : null}
              </div>
            ) : null}
          </div>
        </div>
      )}
    </div>
  );
});

export function PolicyDialogBody({
  tenant,
  policy,
  projects,
  providers,
  routeGroups,
  refsReady = { projects: true, providers: true, routeGroups: true },
  refsError = false,
  onClose,
}: PolicyDialogBodyProps) {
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

  const currentSnapshot: PolicyDraftSnapshot = {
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
  };
  const [baseline] = useState<PolicyDraftSnapshot>(() => currentSnapshot);
  const dirty = isPolicyDraftDirty(currentSnapshot, baseline);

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
    dirty,
    onClose,
    blocked: mutation.isPending,
  });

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

    const modelSlugs = parseModelSlugs(modelSlugsRaw);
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
              <PolicyModeSelect mode={mode} onModeChange={setMode} />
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

          <PolicyConditionsSection
            callerKinds={callerKinds}
            onCallerKindsChange={setCallerKinds}
            protocols={protocols}
            onProtocolsChange={setProtocols}
            modelSlugsRaw={modelSlugsRaw}
            onModelSlugsRawChange={setModelSlugsRaw}
            projects={projects}
            projectIds={projectIds}
            projectsReady={refsReady.projects}
            onProjectIdsChange={setProjectIds}
            routeGroups={routeGroups}
            routeGroupIds={routeGroupIds}
            routeGroupsReady={refsReady.routeGroups}
            onRouteGroupIdsChange={setRouteGroupIds}
            stream={stream}
            onStreamChange={setStream}
            requestBytesGt={requestBytesGt}
            onRequestBytesGtChange={setRequestBytesGt}
            startHour={startHour}
            onStartHourChange={setStartHour}
            endHour={endHour}
            onEndHourChange={setEndHour}
            contentRoutingOff={contentRoutingOff}
            hasTools={hasTools}
            onHasToolsChange={setHasTools}
            hasImages={hasImages}
            onHasImagesChange={setHasImages}
            minChars={minChars}
            onMinCharsChange={setMinChars}
            maxChars={maxChars}
            onMaxCharsChange={setMaxChars}
            promptRegexesRaw={promptRegexesRaw}
            onPromptRegexesRawChange={setPromptRegexesRaw}
            d129RegexEnabled={d129RegexEnabled}
          />

          <PolicyActionsSection
            actionKind={actionKind}
            onActionKindChange={setActionKind}
            capMaxTokens={capMaxTokens}
            onCapMaxTokensChange={setCapMaxTokens}
            effort={effort}
            onEffortChange={setEffort}
            providers={providers}
            preferProviderIds={preferProviderIds}
            providersReady={refsReady.providers}
            onPreferProviderIdsChange={setPreferProviderIds}
            requirePii={requirePii}
            onRequirePiiChange={setRequirePii}
            sysPromptMode={sysPromptMode}
            onSysPromptModeChange={setSysPromptMode}
            sysPromptContent={sysPromptContent}
            onSysPromptContentChange={setSysPromptContent}
            d129SysPromptEnabled={d129SysPromptEnabled}
          />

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
