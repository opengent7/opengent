import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  ChevronDownIcon,
  ChevronUpIcon,
  LockIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { type Dispatch, memo, type SetStateAction, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertTitle } from "~/components/ui/alert";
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
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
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
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Project = components["schemas"]["Project"];
type TriBool = "any" | "yes" | "no";

type PolicyFieldErrorKey =
  | "name"
  | "description"
  | "priority"
  | "modelSlugs"
  | "projects"
  | "routeGroups"
  | "requestBytesGt"
  | "timeWindow"
  | "messageChars"
  | "promptRegexes"
  | "capMaxTokens"
  | "preferProviders"
  | "sysPromptContent"
  | "actions";

type PolicyFieldErrors = Partial<Record<PolicyFieldErrorKey, string>>;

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

function bytesToKibString(bytes: number | undefined): string {
  if (bytes === undefined) return "";
  return String(Math.round(bytes / 1024));
}

function resolveEffectiveRequestBytes(
  rawKib: string,
  edited: boolean,
  initialBytes: number | undefined,
): { valid: true; bytes: number | undefined; key: string } | { valid: false; key: string } {
  if (!edited) {
    return {
      valid: true,
      bytes: initialBytes,
      key: initialBytes === undefined ? "" : String(initialBytes),
    };
  }
  const trimmed = rawKib.trim();
  if (trimmed === "") {
    return { valid: true, bytes: undefined, key: "" };
  }
  const num = Number(trimmed);
  if (!Number.isInteger(num) || num < 0 || num > MAX_REQUEST_KIB) {
    return { valid: false, key: `raw:${trimmed}` };
  }
  const bytes = num * 1024;
  return { valid: true, bytes, key: String(bytes) };
}

const MAX_HOUR_FORMATTER_CACHE = 64;
const hourFormatterCache = new Map<string, Intl.DateTimeFormat>();

function getUtcHourFormatter(locale: string, timeZone: string): Intl.DateTimeFormat {
  const key = `${locale}\0${timeZone}`;
  const cached = hourFormatterCache.get(key);
  if (cached) return cached;
  const formatter = new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
    timeZone,
  });
  if (hourFormatterCache.size >= MAX_HOUR_FORMATTER_CACHE) {
    const oldest = hourFormatterCache.keys().next().value;
    if (oldest !== undefined) hourFormatterCache.delete(oldest);
  }
  hourFormatterCache.set(key, formatter);
  return formatter;
}

export function formatUtcHourInTimeZone(hour: number, locale: string, timeZone: string): string {
  try {
    return getUtcHourFormatter(locale, timeZone).format(Date.UTC(2026, 0, 15, hour, 0, 0));
  } catch {
    return `${String(hour).padStart(2, "0")}:00`;
  }
}

const MAX_LIST_ITEMS = 32;
const MAX_PRIORITY = 10_000;
const MAX_REQUEST_KIB = 102_400;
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
  error,
}: {
  label: string;
  items: readonly { id: string; name: string }[];
  selectedIds: readonly string[];
  refsReady: boolean;
  checkStale?: boolean;
  onToggle?: (id: string) => void;
  onSelectedIdsChange?: Dispatch<SetStateAction<string[]>>;
  error?: string;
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
  const selectedSet = new Set(selectedIds);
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
  return (
    <Field data-invalid={Boolean(error) || undefined}>
      <FieldLabel>{label}</FieldLabel>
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
            variant={selectedSet.has(item.id) ? "default" : "outline"}
            onClick={() => handleToggle(item.id)}
          >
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
              {refsReady ? t("modelGateway:policies.dialog.unavailableRef", { id }) : id}
            </Button>
          ))}
      </div>
      {error ? <FieldError>{error}</FieldError> : null}
    </Field>
  );
});

const PreferredProvidersField = memo(function PreferredProvidersField({
  providers,
  selectedIds,
  refsReady,
  onSelectedIdsChange,
  error,
}: {
  providers: readonly GatewayProvider[];
  selectedIds: readonly string[];
  refsReady: boolean;
  onSelectedIdsChange: Dispatch<SetStateAction<string[]>>;
  error?: string;
}) {
  const { t } = useTranslation("modelGateway");
  const byId = new Map(providers.map((p) => [p.id, p]));
  const selectedSet = new Set(selectedIds);
  const availableOptions = providers
    .filter((p) => !selectedSet.has(p.id))
    .map((p) => ({ value: p.id, label: p.name }));

  if (providers.length === 0 && selectedIds.length === 0) return null;

  const moveItem = (from: number, to: number) => {
    onSelectedIdsChange((prev) => {
      if (to < 0 || to >= prev.length) return prev;
      const next = [...prev];
      const [item] = next.splice(from, 1);
      if (item !== undefined) next.splice(to, 0, item);
      return next;
    });
  };

  const removeItem = (id: string) => {
    onSelectedIdsChange((prev) => prev.filter((x) => x !== id));
  };

  const addItem = (id: string) => {
    onSelectedIdsChange((prev) => (prev.includes(id) ? prev : [...prev, id]));
  };

  return (
    <Field data-invalid={Boolean(error) || undefined}>
      <FieldLabel>{t("policies.dialog.preferProviders")}</FieldLabel>
      {selectedIds.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("policies.dialog.preferProvidersEmpty")}</p>
      ) : (
        <ol className="flex flex-col gap-1.5" aria-label={t("policies.dialog.preferProviders")}>
          {selectedIds.map((id, idx) => {
            const match = byId.get(id);
            const stale = !match;
            const displayName = match
              ? match.name
              : refsReady
                ? t("policies.dialog.unavailableRef", { id })
                : id;
            return (
              <li
                key={id}
                className="flex items-center justify-between gap-2 rounded-md border bg-background px-2.5 py-1.5 text-xs"
              >
                <div className="flex min-w-0 items-center gap-2">
                  <Badge variant="secondary" className="shrink-0 px-1.5 font-mono text-xs">
                    #{idx + 1}
                  </Badge>
                  <span
                    className={
                      stale && refsReady ? "truncate text-destructive" : "truncate font-medium"
                    }
                  >
                    {displayName}
                  </span>
                </div>
                <div className="flex shrink-0 items-center gap-0.5">
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    disabled={idx === 0}
                    aria-label={t("policies.dialog.moveProviderUp", { name: displayName })}
                    onClick={() => moveItem(idx, idx - 1)}
                  >
                    <ChevronUpIcon className="size-3.5" />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    disabled={idx === selectedIds.length - 1}
                    aria-label={t("policies.dialog.moveProviderDown", { name: displayName })}
                    onClick={() => moveItem(idx, idx + 1)}
                  >
                    <ChevronDownIcon className="size-3.5" />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    aria-label={t("policies.dialog.removeProvider", { name: displayName })}
                    onClick={() => removeItem(id)}
                  >
                    <XIcon className="size-3.5" />
                  </Button>
                </div>
              </li>
            );
          })}
        </ol>
      )}
      {availableOptions.length > 0 && selectedIds.length < MAX_LIST_ITEMS ? (
        <MemoOptionSelect
          label={t("policies.dialog.addPreferProvider")}
          placeholder={t("policies.dialog.addPreferProvider")}
          value={undefined}
          searchable
          options={availableOptions}
          onChange={(id) => {
            if (id) addItem(id);
          }}
        />
      ) : null}
      {error ? <FieldError>{error}</FieldError> : null}
    </Field>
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
  modelSlugsError,
  projects,
  projectIds,
  projectsReady,
  onProjectIdsChange,
  projectsError,
  routeGroups,
  routeGroupIds,
  routeGroupsReady,
  onRouteGroupIdsChange,
  routeGroupsError,
  stream,
  onStreamChange,
  requestBytesGt,
  onRequestBytesGtChange,
  requestBytesExactHint,
  requestBytesError,
  startHour,
  onStartHourChange,
  endHour,
  onEndHourChange,
  timeWindowError,
  contentRoutingOff,
  hasTools,
  onHasToolsChange,
  hasImages,
  onHasImagesChange,
  minChars,
  onMinCharsChange,
  maxChars,
  onMaxCharsChange,
  messageCharsError,
  promptRegexesRaw,
  onPromptRegexesRawChange,
  promptRegexesError,
  d129RegexEnabled,
  initialMoreOpen,
  forceMoreOpen,
}: {
  callerKinds: readonly GatewayPolicyCallerKind[];
  onCallerKindsChange: Dispatch<SetStateAction<GatewayPolicyCallerKind[]>>;
  protocols: readonly Protocol[];
  onProtocolsChange: Dispatch<SetStateAction<Protocol[]>>;
  modelSlugsRaw: string;
  onModelSlugsRawChange: Dispatch<SetStateAction<string>>;
  modelSlugsError?: string;
  projects: readonly Project[];
  projectIds: readonly string[];
  projectsReady: boolean;
  onProjectIdsChange: Dispatch<SetStateAction<string[]>>;
  projectsError?: string;
  routeGroups: readonly RouteGroup[];
  routeGroupIds: readonly string[];
  routeGroupsReady: boolean;
  onRouteGroupIdsChange: Dispatch<SetStateAction<string[]>>;
  routeGroupsError?: string;
  stream: TriBool;
  onStreamChange: Dispatch<SetStateAction<TriBool>>;
  requestBytesGt: string;
  onRequestBytesGtChange: Dispatch<SetStateAction<string>>;
  requestBytesExactHint?: string;
  requestBytesError?: string;
  startHour: string;
  onStartHourChange: Dispatch<SetStateAction<string>>;
  endHour: string;
  onEndHourChange: Dispatch<SetStateAction<string>>;
  timeWindowError?: string;
  contentRoutingOff: boolean;
  hasTools: TriBool;
  onHasToolsChange: Dispatch<SetStateAction<TriBool>>;
  hasImages: TriBool;
  onHasImagesChange: Dispatch<SetStateAction<TriBool>>;
  minChars: string;
  onMinCharsChange: Dispatch<SetStateAction<string>>;
  maxChars: string;
  onMaxCharsChange: Dispatch<SetStateAction<string>>;
  messageCharsError?: string;
  promptRegexesRaw: string;
  onPromptRegexesRawChange: Dispatch<SetStateAction<string>>;
  promptRegexesError?: string;
  d129RegexEnabled: boolean;
  initialMoreOpen: boolean;
  forceMoreOpen: boolean;
}) {
  const { t, i18n } = useTranslation("modelGateway");
  const { timeZone } = useTimeZoneFormats();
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
  const hasExistingRegex = promptRegexesRaw.trim() !== "";

  const startNum = startHour.trim() !== "" ? Number(startHour.trim()) : NaN;
  const endNum = endHour.trim() !== "" ? Number(endHour.trim()) : NaN;
  const showLocalWindowPreview =
    Number.isInteger(startNum) &&
    Number.isInteger(endNum) &&
    startNum >= 0 &&
    startNum <= 23 &&
    endNum >= 0 &&
    endNum <= 23 &&
    startNum !== endNum;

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

      <Field data-invalid={Boolean(modelSlugsError) || undefined}>
        <FieldLabel htmlFor="policy-models">{t("policies.dialog.modelSlugs")}</FieldLabel>
        <Textarea
          id="policy-models"
          rows={2}
          aria-invalid={Boolean(modelSlugsError) || undefined}
          value={modelSlugsRaw}
          onChange={(e) => onModelSlugsRawChange(e.target.value)}
          placeholder={t("policies.dialog.modelSlugsPlaceholder")}
        />
        {modelSlugsError ? <FieldError>{modelSlugsError}</FieldError> : null}
        <RefToggleField
          label={t("policies.dialog.modelSlugsQuickPick")}
          items={modelSlugItems}
          selectedIds={currentSlugs}
          refsReady
          onToggle={toggleModelSlug}
        />
      </Field>

      <RefToggleField
        label={t("policies.dialog.projects")}
        items={projects}
        selectedIds={projectIds}
        refsReady={projectsReady}
        checkStale
        onSelectedIdsChange={onProjectIdsChange}
        error={projectsError}
      />

      <RefToggleField
        label={t("policies.dialog.routeGroups")}
        items={routeGroups}
        selectedIds={routeGroupIds}
        refsReady={routeGroupsReady}
        checkStale
        onSelectedIdsChange={onRouteGroupIdsChange}
        error={routeGroupsError}
      />

      <AdvancedSection
        title={t("policies.dialog.moreConditionsTitle")}
        defaultOpen={initialMoreOpen}
        forceOpen={forceMoreOpen}
        testId="policy-more-conditions"
      >
        <div className="grid gap-3 sm:grid-cols-2">
          <Field>
            <FieldLabel>{t("policies.dialog.stream")}</FieldLabel>
            <MemoOptionSelect
              label={t("policies.dialog.stream")}
              value={stream}
              onChange={(v) => onStreamChange(v as TriBool)}
              options={triOptions}
            />
          </Field>

          <Field data-invalid={Boolean(requestBytesError) || undefined}>
            <FieldLabel htmlFor="policy-bytes">{t("policies.dialog.requestBytesGtKib")}</FieldLabel>
            <Input
              id="policy-bytes"
              type="number"
              min={0}
              max={MAX_REQUEST_KIB}
              aria-invalid={Boolean(requestBytesError) || undefined}
              value={requestBytesGt}
              onChange={(e) => onRequestBytesGtChange(e.target.value)}
            />
            {requestBytesExactHint ? (
              <FieldDescription>{requestBytesExactHint}</FieldDescription>
            ) : null}
            {requestBytesError ? <FieldError>{requestBytesError}</FieldError> : null}
          </Field>
        </div>

        <Field data-invalid={Boolean(timeWindowError) || undefined}>
          <FieldLabel>{t("policies.dialog.timeWindow")}</FieldLabel>
          <div className="grid grid-cols-2 gap-3">
            <Field>
              <FieldLabel htmlFor="policy-start-hour" className="text-xs text-muted-foreground">
                {t("policies.dialog.startHourUtc")}
              </FieldLabel>
              <Input
                id="policy-start-hour"
                type="number"
                min={0}
                max={23}
                aria-invalid={Boolean(timeWindowError) || undefined}
                value={startHour}
                onChange={(e) => onStartHourChange(e.target.value)}
                placeholder="0–23"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="policy-end-hour" className="text-xs text-muted-foreground">
                {t("policies.dialog.endHourUtc")}
              </FieldLabel>
              <Input
                id="policy-end-hour"
                type="number"
                min={0}
                max={23}
                aria-invalid={Boolean(timeWindowError) || undefined}
                value={endHour}
                onChange={(e) => onEndHourChange(e.target.value)}
                placeholder="0–23"
              />
            </Field>
          </div>
          {showLocalWindowPreview ? (
            <p className="text-xs text-muted-foreground" data-testid="policy-local-window-preview">
              {t("policies.dialog.localWindowPreview", {
                tz: timeZone,
                start: formatUtcHourInTimeZone(startNum, i18n.language, timeZone),
                end: formatUtcHourInTimeZone(endNum, i18n.language, timeZone),
              })}
            </p>
          ) : null}
          {timeWindowError ? <FieldError>{timeWindowError}</FieldError> : null}
        </Field>

        <div className="flex flex-col gap-3 border-t border-border pt-3">
          <p className="text-xs text-muted-foreground">{t("policies.dialog.contentSection")}</p>
          {contentRoutingOff ? (
            <div
              data-testid="policy-content-routing-locked"
              className="flex flex-col gap-2 rounded-md border bg-background/60 p-3 text-xs text-muted-foreground"
            >
              <div className="flex items-start gap-2">
                <LockIcon className="mt-0.5 size-3.5 shrink-0" />
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium text-foreground">
                    {t("routeEditor.contentRoutingOffTitle")}
                  </span>
                  <span>
                    {t("routeEditor.contentRoutingOffDesc")}{" "}
                    {t("routeEditor.contentRoutingOffHint")}
                  </span>
                </div>
              </div>
              {usesContentConditions ? (
                <div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      onHasToolsChange("any");
                      onHasImagesChange("any");
                      onMinCharsChange("");
                      onMaxCharsChange("");
                    }}
                  >
                    {t("policies.dialog.clearContentConditions")}
                  </Button>
                </div>
              ) : null}
            </div>
          ) : (
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel>{t("policies.dialog.hasTools")}</FieldLabel>
                <MemoOptionSelect
                  label={t("policies.dialog.hasTools")}
                  value={hasTools}
                  onChange={(v) => onHasToolsChange(v as TriBool)}
                  options={triOptions}
                />
              </Field>
              <Field>
                <FieldLabel>{t("policies.dialog.hasImages")}</FieldLabel>
                <MemoOptionSelect
                  label={t("policies.dialog.hasImages")}
                  value={hasImages}
                  onChange={(v) => onHasImagesChange(v as TriBool)}
                  options={triOptions}
                />
              </Field>
              <Field data-invalid={Boolean(messageCharsError) || undefined}>
                <FieldLabel htmlFor="policy-min-chars">
                  {t("policies.dialog.minMessageChars")}
                </FieldLabel>
                <Input
                  id="policy-min-chars"
                  type="number"
                  min={0}
                  max={MAX_MESSAGE_CHARS}
                  aria-invalid={Boolean(messageCharsError) || undefined}
                  value={minChars}
                  onChange={(e) => onMinCharsChange(e.target.value)}
                />
              </Field>
              <Field data-invalid={Boolean(messageCharsError) || undefined}>
                <FieldLabel htmlFor="policy-max-chars">
                  {t("policies.dialog.maxMessageChars")}
                </FieldLabel>
                <Input
                  id="policy-max-chars"
                  type="number"
                  min={0}
                  max={MAX_MESSAGE_CHARS}
                  aria-invalid={Boolean(messageCharsError) || undefined}
                  value={maxChars}
                  onChange={(e) => onMaxCharsChange(e.target.value)}
                />
              </Field>
              {messageCharsError ? (
                <div className="sm:col-span-2">
                  <FieldError>{messageCharsError}</FieldError>
                </div>
              ) : null}
            </div>
          )}

          {!d129RegexEnabled ? (
            <div
              data-testid="policy-regex-locked"
              className="flex flex-col gap-2 rounded-md border bg-background/60 p-3 text-xs text-muted-foreground"
            >
              <div className="flex items-start gap-2">
                <LockIcon className="mt-0.5 size-3.5 shrink-0" />
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium text-foreground">
                    {t("policies.dialog.promptRegexes")}
                  </span>
                  <span>{t("policies.dialog.promptRegexesDisabled")}</span>
                </div>
              </div>
              {hasExistingRegex ? (
                <>
                  <Textarea
                    id="policy-prompt-regexes"
                    rows={2}
                    disabled
                    className="font-mono text-xs"
                    value={promptRegexesRaw}
                  />
                  <div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => onPromptRegexesRawChange("")}
                    >
                      {t("policies.dialog.clearPromptRegexes")}
                    </Button>
                  </div>
                </>
              ) : null}
            </div>
          ) : (
            <Field data-invalid={Boolean(promptRegexesError) || undefined}>
              <FieldLabel htmlFor="policy-prompt-regexes">
                {t("policies.dialog.promptRegexes")}
              </FieldLabel>
              <Textarea
                id="policy-prompt-regexes"
                rows={2}
                className="font-mono text-xs"
                aria-invalid={Boolean(promptRegexesError) || undefined}
                placeholder={t("policies.dialog.promptRegexesPlaceholder")}
                value={promptRegexesRaw}
                onChange={(e) => onPromptRegexesRawChange(e.target.value)}
              />
              {promptRegexesError ? <FieldError>{promptRegexesError}</FieldError> : null}
            </Field>
          )}
        </div>
      </AdvancedSection>
    </div>
  );
});

const PolicyActionsSection = memo(function PolicyActionsSection({
  actionKind,
  onActionKindChange,
  capMaxTokens,
  onCapMaxTokensChange,
  capMaxTokensError,
  effort,
  onEffortChange,
  providers,
  preferProviderIds,
  providersReady,
  onPreferProviderIdsChange,
  preferProvidersError,
  requirePii,
  onRequirePiiChange,
  sysPromptMode,
  onSysPromptModeChange,
  sysPromptContent,
  onSysPromptContentChange,
  sysPromptContentError,
  d129SysPromptEnabled,
  actionsError,
}: {
  actionKind: "guardrail" | "deny";
  onActionKindChange: Dispatch<SetStateAction<"guardrail" | "deny">>;
  capMaxTokens: string;
  onCapMaxTokensChange: Dispatch<SetStateAction<string>>;
  capMaxTokensError?: string;
  effort: GatewayPolicyEffort | "";
  onEffortChange: Dispatch<SetStateAction<GatewayPolicyEffort | "">>;
  providers: readonly GatewayProvider[];
  preferProviderIds: readonly string[];
  providersReady: boolean;
  onPreferProviderIdsChange: Dispatch<SetStateAction<string[]>>;
  preferProvidersError?: string;
  requirePii: boolean;
  onRequirePiiChange: Dispatch<SetStateAction<boolean>>;
  sysPromptMode: "" | "prepend" | "append" | "replace";
  onSysPromptModeChange: Dispatch<SetStateAction<"" | "prepend" | "append" | "replace">>;
  sysPromptContent: string;
  onSysPromptContentChange: Dispatch<SetStateAction<string>>;
  sysPromptContentError?: string;
  d129SysPromptEnabled: boolean;
  actionsError?: string;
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
  const hasExistingSysPrompt = sysPromptMode !== "" || sysPromptContent.trim() !== "";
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

      {actionsError ? <FieldError>{actionsError}</FieldError> : null}

      {actionKind === "deny" ? (
        <p className="text-xs text-muted-foreground">{t("policies.dialog.denyHelp")}</p>
      ) : (
        <div className="flex flex-col gap-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field data-invalid={Boolean(capMaxTokensError) || undefined}>
              <FieldLabel htmlFor="policy-cap">{t("policies.dialog.capMaxTokens")}</FieldLabel>
              <Input
                id="policy-cap"
                type="number"
                min={1}
                max={MAX_CAP_TOKENS}
                aria-invalid={Boolean(capMaxTokensError) || undefined}
                value={capMaxTokens}
                onChange={(e) => onCapMaxTokensChange(e.target.value)}
              />
              {capMaxTokensError ? <FieldError>{capMaxTokensError}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel>{t("policies.dialog.setReasoningEffort")}</FieldLabel>
              <MemoOptionSelect
                label={t("policies.dialog.setReasoningEffort")}
                value={effort || "__none__"}
                onChange={(v) => onEffortChange(v === "__none__" ? "" : (v as GatewayPolicyEffort))}
                options={effortOptions}
              />
            </Field>
          </div>

          <PreferredProvidersField
            providers={providers}
            selectedIds={preferProviderIds}
            refsReady={providersReady}
            onSelectedIdsChange={onPreferProviderIdsChange}
            error={preferProvidersError}
          />

          <div className="flex items-center gap-2">
            <Switch
              id="policy-require-pii"
              checked={requirePii}
              onCheckedChange={onRequirePiiChange}
            />
            <Label htmlFor="policy-require-pii">{t("policies.dialog.requirePii")}</Label>
          </div>

          {!d129SysPromptEnabled ? (
            <div
              data-testid="policy-sys-prompt-locked"
              className="flex flex-col gap-2 rounded-md border bg-background/60 p-3 text-xs text-muted-foreground"
            >
              <div className="flex items-start gap-2">
                <LockIcon className="mt-0.5 size-3.5 shrink-0" />
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium text-foreground">
                    {t("policies.dialog.injectSystemPrompt")}
                  </span>
                  <span>{t("policies.dialog.injectSystemPromptDisabled")}</span>
                </div>
              </div>
              {hasExistingSysPrompt ? (
                <>
                  <Textarea rows={2} disabled value={sysPromptContent} />
                  <div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        onSysPromptModeChange("");
                        onSysPromptContentChange("");
                      }}
                    >
                      {t("policies.dialog.clearSystemPrompt")}
                    </Button>
                  </div>
                </>
              ) : null}
            </div>
          ) : (
            <div className="flex flex-col gap-2 rounded-md border bg-background/60 p-3">
              <Field>
                <FieldLabel>{t("policies.dialog.injectSystemPrompt")}</FieldLabel>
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
              </Field>
              {sysPromptMode !== "" ? (
                <Field data-invalid={Boolean(sysPromptContentError) || undefined}>
                  <FieldLabel htmlFor="policy-sys-prompt-content">
                    {t("policies.dialog.injectSystemPromptContent")}
                  </FieldLabel>
                  <Textarea
                    id="policy-sys-prompt-content"
                    rows={3}
                    aria-invalid={Boolean(sysPromptContentError) || undefined}
                    placeholder={t("policies.dialog.injectSystemPromptPlaceholder")}
                    value={sysPromptContent}
                    onChange={(e) => onSysPromptContentChange(e.target.value)}
                  />
                  {sysPromptContentError ? <FieldError>{sysPromptContentError}</FieldError> : null}
                </Field>
              ) : null}
            </div>
          )}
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
  const initialRequestBytes = policy?.conditions.request_bytes_gt;
  const [requestBytesGt, setRequestBytesGt] = useState(bytesToKibString(initialRequestBytes));
  const [requestBytesEdited, setRequestBytesEdited] = useState(false);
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
  const [fieldErrors, setFieldErrors] = useState<PolicyFieldErrors>({});

  const resolvedRequestBytes = resolveEffectiveRequestBytes(
    requestBytesGt,
    requestBytesEdited,
    initialRequestBytes,
  );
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
    requestBytesGt: resolvedRequestBytes.key,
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

  const initialMoreOpen = Boolean(
    baseline.stream !== "any" ||
    baseline.requestBytesGt !== "" ||
    baseline.startHour !== "" ||
    baseline.endHour !== "" ||
    baseline.hasTools !== "any" ||
    baseline.hasImages !== "any" ||
    baseline.minChars !== "" ||
    baseline.maxChars !== "" ||
    baseline.promptRegexesRaw !== "",
  );
  const forceMoreOpen = Boolean(
    fieldErrors.requestBytesGt ||
    fieldErrors.timeWindow ||
    fieldErrors.messageChars ||
    fieldErrors.promptRegexes,
  );

  const tenantDetail = useQuery(tenantQuery(tenant));
  const sp = tenantDetail.data?.security_policy;
  const contentRoutingOff = tenantDetail.isSuccess && !sp?.model_gateway_content_routing;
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
    mutation.reset();
    const errs: PolicyFieldErrors = {};

    const trimmedName = name.trim();
    if (trimmedName.length === 0 || trimmedName.length > 80 || hasControlChars(trimmedName)) {
      errs.name = t("modelGateway:policies.dialog.validationName");
    }

    const trimmedDesc = description.trim();
    if (trimmedDesc.length > 256 || hasControlChars(trimmedDesc)) {
      errs.description = t("modelGateway:policies.dialog.validationDescription");
    }

    const trimmedPrio = priority.trim();
    const prio = Number(trimmedPrio);
    if (trimmedPrio === "" || !Number.isInteger(prio) || prio < 0 || prio > MAX_PRIORITY) {
      errs.priority = t("modelGateway:policies.dialog.validationPriority");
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
        errs.timeWindow = t("modelGateway:policies.dialog.validationWindow");
      } else {
        timeWindow = { start_hour: sh, end_hour: eh };
      }
    }

    const modelSlugs = parseModelSlugs(modelSlugsRaw);
    if (
      modelSlugs.length > MAX_LIST_ITEMS ||
      modelSlugs.some((slug) => !validModelSlugPattern(slug))
    ) {
      errs.modelSlugs = t("modelGateway:policies.dialog.validationModelSlugs");
    }

    if (projectIds.length > MAX_LIST_ITEMS) {
      errs.projects = t("modelGateway:policies.dialog.validationListLimit");
    }
    if (routeGroupIds.length > MAX_LIST_ITEMS) {
      errs.routeGroups = t("modelGateway:policies.dialog.validationListLimit");
    }

    if (!resolvedRequestBytes.valid) {
      errs.requestBytesGt = t("modelGateway:policies.dialog.validationRequestKib");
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
      errs.messageChars = t("modelGateway:policies.dialog.validationMessageChars");
    }

    const regexList = promptRegexesRaw
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
    if (regexList.length > 8 || regexList.some((re) => re.length > 256 || hasControlChars(re))) {
      errs.promptRegexes = t("modelGateway:policies.dialog.validationPromptRegexes");
    }

    const actions: GatewayPolicyActions = {};
    if (actionKind === "deny") {
      actions.deny = true;
    } else {
      if (preferProviderIds.length > MAX_LIST_ITEMS) {
        errs.preferProviders = t("modelGateway:policies.dialog.validationListLimit");
      }
      if (capMaxTokens.trim() !== "") {
        const capNum = Number(capMaxTokens);
        if (!Number.isInteger(capNum) || capNum < 1 || capNum > MAX_CAP_TOKENS) {
          errs.capMaxTokens = t("modelGateway:policies.dialog.validationCapMaxTokens");
        } else {
          actions.cap_max_tokens = capNum;
        }
      }
      if (effort !== "") actions.set_reasoning_effort = effort;
      if (preferProviderIds.length > 0) actions.prefer_provider_ids = preferProviderIds;
      if (requirePii) actions.require_pii_redaction = true;
      if (sysPromptMode !== "") {
        const trimmedSysPrompt = sysPromptContent.trim();
        if (trimmedSysPrompt === "" || trimmedSysPrompt.length > 8192) {
          errs.sysPromptContent = t("modelGateway:policies.dialog.validationSystemPromptContent");
        } else {
          actions.inject_system_prompt = {
            mode: sysPromptMode,
            content: trimmedSysPrompt,
          };
        }
      }
      if (
        !errs.capMaxTokens &&
        !errs.sysPromptContent &&
        actions.cap_max_tokens === undefined &&
        !actions.set_reasoning_effort &&
        !actions.prefer_provider_ids?.length &&
        !actions.require_pii_redaction &&
        !actions.inject_system_prompt
      ) {
        errs.actions = t("modelGateway:policies.dialog.validationNoAction");
      }
    }

    if (Object.keys(errs).length > 0) {
      setFieldErrors(errs);
      return;
    }
    setFieldErrors({});

    const conditions: GatewayPolicyConditions = {};
    if (callerKinds.length > 0) conditions.caller_kinds = callerKinds;
    if (protocols.length > 0) conditions.protocols = protocols;
    if (modelSlugs.length > 0) conditions.model_slugs = modelSlugs;
    if (projectIds.length > 0) conditions.project_ids = projectIds;
    if (routeGroupIds.length > 0) conditions.route_group_ids = routeGroupIds;
    const streamVal = fromTri(stream);
    if (streamVal !== undefined) conditions.stream = streamVal;
    if (resolvedRequestBytes.valid && resolvedRequestBytes.bytes !== undefined) {
      conditions.request_bytes_gt = resolvedRequestBytes.bytes;
    }
    if (timeWindow) conditions.time_window_utc = timeWindow;
    const toolsVal = fromTri(hasTools);
    if (toolsVal !== undefined) conditions.has_tools = toolsVal;
    const imagesVal = fromTri(hasImages);
    if (imagesVal !== undefined) conditions.has_images = imagesVal;
    if (parsedMin !== undefined) conditions.min_message_chars = parsedMin;
    if (parsedMax !== undefined) conditions.max_message_chars = parsedMax;
    if (regexList.length > 0) conditions.prompt_regexes = regexList;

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
          {mutation.isError ? <ErrorAlert error={mutation.error} /> : null}
          {refsError ? (
            <Alert>
              <TriangleAlertIcon className="text-warning-foreground" />
              <AlertTitle>{t("modelGateway:policies.dialog.refsLoadWarning")}</AlertTitle>
            </Alert>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-2">
            <Field className="sm:col-span-2" data-invalid={Boolean(fieldErrors.name) || undefined}>
              <FieldLabel htmlFor="policy-name">
                {t("modelGateway:policies.dialog.name")}
              </FieldLabel>
              <Input
                id="policy-name"
                value={name}
                aria-invalid={Boolean(fieldErrors.name) || undefined}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("modelGateway:policies.dialog.namePlaceholder")}
                required
                maxLength={80}
              />
              {fieldErrors.name ? <FieldError>{fieldErrors.name}</FieldError> : null}
            </Field>

            <Field
              className="sm:col-span-2"
              data-invalid={Boolean(fieldErrors.description) || undefined}
            >
              <FieldLabel htmlFor="policy-desc">
                {t("modelGateway:policies.dialog.desc")}
              </FieldLabel>
              <Input
                id="policy-desc"
                value={description}
                aria-invalid={Boolean(fieldErrors.description) || undefined}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t("modelGateway:policies.dialog.descPlaceholder")}
                maxLength={256}
              />
              {fieldErrors.description ? <FieldError>{fieldErrors.description}</FieldError> : null}
            </Field>

            <Field data-invalid={Boolean(fieldErrors.priority) || undefined}>
              <FieldLabel htmlFor="policy-priority">
                {t("modelGateway:policies.dialog.priority")}
              </FieldLabel>
              <Input
                id="policy-priority"
                type="number"
                min={0}
                max={10000}
                aria-invalid={Boolean(fieldErrors.priority) || undefined}
                value={priority}
                onChange={(e) => setPriority(e.target.value)}
                required
              />
              {fieldErrors.priority ? <FieldError>{fieldErrors.priority}</FieldError> : null}
            </Field>

            <Field>
              <FieldLabel>{t("modelGateway:policies.dialog.mode")}</FieldLabel>
              <PolicyModeSelect mode={mode} onModeChange={setMode} />
            </Field>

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
            modelSlugsError={fieldErrors.modelSlugs}
            projects={projects}
            projectIds={projectIds}
            projectsReady={refsReady.projects}
            onProjectIdsChange={setProjectIds}
            projectsError={fieldErrors.projects}
            routeGroups={routeGroups}
            routeGroupIds={routeGroupIds}
            routeGroupsReady={refsReady.routeGroups}
            onRouteGroupIdsChange={setRouteGroupIds}
            routeGroupsError={fieldErrors.routeGroups}
            stream={stream}
            onStreamChange={setStream}
            requestBytesGt={requestBytesGt}
            onRequestBytesGtChange={(next) => {
              setRequestBytesGt(next);
              setRequestBytesEdited(true);
            }}
            requestBytesExactHint={
              !requestBytesEdited &&
              initialRequestBytes !== undefined &&
              initialRequestBytes % 1024 !== 0
                ? t("modelGateway:policies.dialog.requestBytesExactHint", {
                    bytes: initialRequestBytes,
                  })
                : undefined
            }
            requestBytesError={fieldErrors.requestBytesGt}
            startHour={startHour}
            onStartHourChange={setStartHour}
            endHour={endHour}
            onEndHourChange={setEndHour}
            timeWindowError={fieldErrors.timeWindow}
            contentRoutingOff={contentRoutingOff}
            hasTools={hasTools}
            onHasToolsChange={setHasTools}
            hasImages={hasImages}
            onHasImagesChange={setHasImages}
            minChars={minChars}
            onMinCharsChange={setMinChars}
            maxChars={maxChars}
            onMaxCharsChange={setMaxChars}
            messageCharsError={fieldErrors.messageChars}
            promptRegexesRaw={promptRegexesRaw}
            onPromptRegexesRawChange={setPromptRegexesRaw}
            promptRegexesError={fieldErrors.promptRegexes}
            d129RegexEnabled={d129RegexEnabled}
            initialMoreOpen={initialMoreOpen}
            forceMoreOpen={forceMoreOpen}
          />

          <PolicyActionsSection
            actionKind={actionKind}
            onActionKindChange={setActionKind}
            capMaxTokens={capMaxTokens}
            onCapMaxTokensChange={setCapMaxTokens}
            capMaxTokensError={fieldErrors.capMaxTokens}
            effort={effort}
            onEffortChange={setEffort}
            providers={providers}
            preferProviderIds={preferProviderIds}
            providersReady={refsReady.providers}
            onPreferProviderIdsChange={setPreferProviderIds}
            preferProvidersError={fieldErrors.preferProviders}
            requirePii={requirePii}
            onRequirePiiChange={setRequirePii}
            sysPromptMode={sysPromptMode}
            onSysPromptModeChange={setSysPromptMode}
            sysPromptContent={sysPromptContent}
            onSysPromptContentChange={setSysPromptContent}
            sysPromptContentError={fieldErrors.sysPromptContent}
            d129SysPromptEnabled={d129SysPromptEnabled}
            actionsError={fieldErrors.actions}
          />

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
