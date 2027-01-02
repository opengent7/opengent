import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { memo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import {
  FileCode2Icon,
  LockIcon,
  PlusIcon,
  Trash2Icon,
  TriangleAlertIcon,
} from "~/components/icons";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { tenantT3PolicyKeys, tenantT3PolicyQuery } from "~/features/agents/api";
import { T3ManagedSettingValueInput } from "~/features/agents/components/T3ManagedSettingValueInput";
import {
  defaultT3ManagedSettingText,
  parseT3ManagedSettingDraft,
} from "~/features/agents/t3ManagedSettings";

const loadT3PolicyPreviewSheet = () =>
  import("~/features/agents/components/T3PolicyPreviewSheet").then((m) => ({
    default: m.T3PolicyPreviewSheet,
  }));
import {
  handleSupportUrlPaste,
  isValidSupportUrl,
  trimSupportUrl,
} from "~/features/agents/t3PolicyValidation";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantT3Policy = components["schemas"]["TenantT3Policy"];
type UpdateTenantT3PolicyRequest = components["schemas"]["UpdateTenantT3PolicyRequest"];
type T3RuntimeMode = components["schemas"]["T3RuntimeMode"];
type T3TenantRuntimeMode = components["schemas"]["T3TenantRuntimeMode"];
type T3PolicyClient = components["schemas"]["T3PolicyClient"];
type T3PolicyToggle = components["schemas"]["T3PolicyToggle"];
type T3ManagedSettingRule = components["schemas"]["T3ManagedSettingRule"];
type T3PolicyConflict = components["schemas"]["T3PolicyConflict"];

const RUNTIME_MODES: readonly T3TenantRuntimeMode[] = [
  "inherit",
  "approval-required",
  "auto-accept-edits",
  "auto",
  "full-access",
];

const RUNTIME_MODE_RANK: Record<T3RuntimeMode, number> = {
  "approval-required": 0,
  "auto-accept-edits": 1,
  auto: 2,
  "full-access": 3,
};

const POLICY_CLIENTS: readonly T3PolicyClient[] = ["desktop", "local-browser", "remote"];
const TOGGLE_STATES: readonly T3PolicyToggle[] = ["inherit", "enabled", "disabled"];
const MANAGED_SETTINGS_PAGE_SIZE = 20;

type ParsedSetting = ReturnType<typeof parseT3ManagedSettingDraft>;

type ManagedSettingRow = {
  key: string;
  valueText: string;
  locked: boolean;
  parsed: ParsedSetting;
  valueJson: string;
};

type PlatformManagedEntry = {
  key: string;
  valueJson: string;
  locked: boolean;
};

type PolicyBaseline = {
  rows: ManagedSettingRow[];
  rowByKey: Map<string, ManagedSettingRow>;
  allowedKeySet: Set<string>;
  platformEntries: PlatformManagedEntry[];
  platformLockedValueJson: Map<string, string>;
};

type FeatureToggleKey =
  | "allow_webhook_tasks"
  | "allow_preview_tunnel"
  | "allow_worktree_layout_commands"
  | "allow_linked_environments";

function makeManagedSettingRow(
  key: string,
  valueText: string,
  locked: boolean,
  effectiveMode: T3RuntimeMode,
): ManagedSettingRow {
  const parsed = parseT3ManagedSettingDraft(key, valueText, effectiveMode);
  return {
    key,
    valueText,
    locked,
    parsed,
    valueJson: parsed.ok ? JSON.stringify(parsed.value) : "",
  };
}

function toManagedSettingRows(
  settings: Record<string, T3ManagedSettingRule> | undefined,
  effectiveMode: T3RuntimeMode,
): ManagedSettingRow[] {
  return Object.entries(settings ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, rule]) =>
      makeManagedSettingRow(
        key,
        JSON.stringify(rule.value ?? null),
        Boolean(rule.locked),
        effectiveMode,
      ),
    );
}

function effectiveModeFor(
  selected: T3TenantRuntimeMode,
  ceiling: T3RuntimeMode,
): { effective: T3RuntimeMode; clamped: boolean } {
  if (selected === "inherit") return { effective: ceiling, clamped: false };
  if (RUNTIME_MODE_RANK[selected] > RUNTIME_MODE_RANK[ceiling]) {
    return { effective: ceiling, clamped: true };
  }
  return { effective: selected, clamped: false };
}

function buildPolicyBaseline(policy: TenantT3Policy): PolicyBaseline {
  const effectiveMode = effectiveModeFor(
    policy.max_runtime_mode,
    policy.platform_max_runtime_mode_ceiling,
  ).effective;
  const rows = toManagedSettingRows(policy.managed_settings, effectiveMode);
  const rowByKey = new Map(rows.map((r) => [r.key, r]));
  const allowedKeySet = new Set(policy.allowed_setting_keys);
  const platformEntries: PlatformManagedEntry[] = [];
  const platformLockedValueJson = new Map<string, string>();
  for (const [key, rule] of Object.entries(policy.platform_managed_settings ?? {})) {
    const valueJson = JSON.stringify(rule.value);
    const locked = Boolean(rule.locked);
    platformEntries.push({ key, valueJson, locked });
    if (locked) {
      platformLockedValueJson.set(key, valueJson);
    }
  }
  return {
    rows,
    rowByKey,
    allowedKeySet,
    platformEntries,
    platformLockedValueJson,
  };
}

function clientsEqual(a: readonly T3PolicyClient[], b: readonly T3PolicyClient[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

type ManagedRowsAnalysis = {
  rowByKey: Map<string, ManagedSettingRow>;
  invalidCount: number;
  dirty: boolean;
  lockedKeys: Set<string>;
  conflicts: T3PolicyConflict[];
};

const managedRowsAnalysisCache = new WeakMap<
  readonly ManagedSettingRow[],
  WeakMap<PolicyBaseline, ManagedRowsAnalysis>
>();

function analyzeManagedRows(
  rows: readonly ManagedSettingRow[],
  baseline: PolicyBaseline,
): ManagedRowsAnalysis {
  let byBaseline = managedRowsAnalysisCache.get(rows);
  if (byBaseline) {
    const cached = byBaseline.get(baseline);
    if (cached) return cached;
  } else {
    byBaseline = new WeakMap();
    managedRowsAnalysisCache.set(rows, byBaseline);
  }

  const rowByKey = new Map<string, ManagedSettingRow>();
  const lockedKeys = new Set<string>();
  const conflicts: T3PolicyConflict[] = [];
  const seenKeys = new Set<string>();
  let invalidCount = 0;
  let dirty = rows.length !== baseline.rowByKey.size;

  for (const row of rows) {
    rowByKey.set(row.key, row);
    if (!row.parsed.ok) invalidCount += 1;
    if (!dirty) {
      const base = baseline.rowByKey.get(row.key);
      if (!base || base.locked !== row.locked) {
        dirty = true;
      } else if (row.parsed.ok && base.parsed.ok) {
        if (base.valueJson !== row.valueJson) dirty = true;
      } else if (base.valueText !== row.valueText) {
        dirty = true;
      }
    }
    if (!baseline.allowedKeySet.has(row.key)) {
      const dedupKey = `managed_settings\0${row.key}`;
      if (!seenKeys.has(dedupKey)) {
        seenKeys.add(dedupKey);
        conflicts.push({ field: "managed_settings", reason: "invalid_key", key: row.key });
      }
    }
    const lockedValueJson = baseline.platformLockedValueJson.get(row.key);
    if (
      lockedValueJson !== undefined &&
      (!row.locked || !row.parsed.ok || lockedValueJson !== row.valueJson)
    ) {
      lockedKeys.add(row.key);
      const dedupKey = `managed_settings\0${row.key}`;
      if (!seenKeys.has(dedupKey)) {
        seenKeys.add(dedupKey);
        conflicts.push({ field: "managed_settings", reason: "platform_locked", key: row.key });
      }
    }
  }

  const result: ManagedRowsAnalysis = {
    rowByKey,
    invalidCount,
    dirty,
    lockedKeys,
    conflicts,
  };
  byBaseline.set(baseline, result);
  return result;
}

function effectiveToggleFor(
  selected: T3PolicyToggle,
  platformAllowed: boolean,
): { effective: boolean; clamped: boolean } {
  if (!platformAllowed) {
    return { effective: false, clamped: selected === "enabled" };
  }
  if (selected === "disabled") return { effective: false, clamped: false };
  return { effective: true, clamped: false };
}

function serializeClients(
  selected: readonly T3PolicyClient[],
  platformAllowed: readonly T3PolicyClient[],
): T3PolicyClient[] {
  const matchesPlatformAll =
    selected.length === platformAllowed.length &&
    platformAllowed.every((client) => selected.includes(client));
  if (matchesPlatformAll) return [];
  return POLICY_CLIENTS.filter((client) => selected.includes(client));
}

export function TenantT3PolicySection({ tenant }: { tenant: string }) {
  const query = useQuery(tenantT3PolicyQuery(tenant));

  if (query.isPending) {
    return <Skeleton className="h-96" />;
  }

  if (query.isError) {
    return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  }

  return <TenantT3PolicyForm key={tenant} tenant={tenant} policy={query.data} />;
}

type TenantManagedSettingRowProps = {
  row: ManagedSettingRow;
  isPlatformLocked: boolean;
  effectiveMode: T3RuntimeMode;
  onUpdateValue: (key: string, nextText: string, mode: T3RuntimeMode) => void;
  onUpdateLocked: (key: string, locked: boolean) => void;
  onRemove: (key: string) => void;
};

const TenantManagedSettingRow = memo(function TenantManagedSettingRow({
  row,
  isPlatformLocked,
  effectiveMode,
  onUpdateValue,
  onUpdateLocked,
  onRemove,
}: TenantManagedSettingRowProps) {
  const { t } = useTranslation("agents");
  const invalidReason = row.parsed.ok ? undefined : row.parsed.reason;
  const invalid = invalidReason !== undefined;
  const label = t(`t3ManagedSettings.keys.${row.key}.label` as never, { defaultValue: row.key });
  const description = t(`t3ManagedSettings.keys.${row.key}.description` as never, {
    defaultValue: "",
  });
  const errorText =
    invalidReason === "ceiling"
      ? t("t3ManagedSettings.exceedsCeiling")
      : invalidReason === "value"
        ? t("t3ManagedSettings.invalidValue")
        : t("t3Policy.managedSettings.invalidJson");

  return (
    <div
      data-testid={`t3-managed-setting-${row.key}`}
      className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3 sm:flex-row sm:items-start sm:justify-between"
    >
      <div className="flex min-w-0 flex-1 flex-col gap-2">
        <div className="flex flex-col gap-0.5">
          <span className="text-sm font-medium text-foreground">{label}</span>
          {description ? (
            <span className="text-xs text-muted-foreground">{description}</span>
          ) : null}
        </div>
        <div className="flex flex-col gap-1">
          <T3ManagedSettingValueInput
            id={`t3-setting-value-${row.key}`}
            settingKey={row.key}
            valueText={row.valueText}
            disabled={isPlatformLocked}
            maxRuntimeMode={effectiveMode}
            ariaLabel={t("t3Policy.managedSettings.valueAria", { key: row.key })}
            invalid={invalid}
            onChangeText={(nextText) => onUpdateValue(row.key, nextText, effectiveMode)}
          />
          {invalid ? (
            <span id={`setting-error-${row.key}`} className="text-xs text-destructive">
              {errorText}
            </span>
          ) : null}
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-3 pt-1 sm:pt-2">
        <Field orientation="horizontal" className="w-auto gap-2">
          <Switch
            id={`t3-setting-lock-${row.key}`}
            aria-label={t("t3Policy.managedSettings.lockedAria", { key: row.key })}
            checked={row.locked}
            disabled={isPlatformLocked}
            onCheckedChange={(checked) => onUpdateLocked(row.key, checked)}
          />
          <FieldLabel htmlFor={`t3-setting-lock-${row.key}`} className="font-normal">
            {row.locked
              ? t("t3Policy.managedSettings.locked")
              : t("t3Policy.managedSettings.defaultOnly")}
          </FieldLabel>
        </Field>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={t("t3Policy.managedSettings.removeAria", { key: row.key })}
          onClick={() => onRemove(row.key)}
        >
          <Trash2Icon />
        </Button>
      </div>
    </div>
  );
});

type TenantManagedSettingsSectionProps = {
  managedRows: ManagedSettingRow[];
  allowedSettingKeys: readonly string[];
  platformEntries: readonly PlatformManagedEntry[];
  platformLockedValueJson: ReadonlyMap<string, string>;
  effectiveMode: T3RuntimeMode;
  hasManagedConflicts: boolean;
  hasInvalidSettings: boolean;
  onAddRow: (key: string, mode: T3RuntimeMode) => void;
  onUpdateValue: (key: string, nextText: string, mode: T3RuntimeMode) => void;
  onUpdateLocked: (key: string, locked: boolean) => void;
  onRemove: (key: string) => void;
};

const TenantManagedSettingsSection = memo(function TenantManagedSettingsSection({
  managedRows,
  allowedSettingKeys,
  platformEntries,
  platformLockedValueJson,
  effectiveMode,
  hasManagedConflicts,
  hasInvalidSettings,
  onAddRow,
  onUpdateValue,
  onUpdateLocked,
  onRemove,
}: TenantManagedSettingsSectionProps) {
  const { t } = useTranslation(["agents", "common"]);
  const [selectedNewKey, setSelectedNewKey] = useState("");
  const [visibleLimit, setVisibleLimit] = useState(MANAGED_SETTINGS_PAGE_SIZE);
  const usedKeys = new Set(managedRows.map((row) => row.key));
  const availableSettingKeys = allowedSettingKeys.filter(
    (key) => !usedKeys.has(key) && !platformLockedValueJson.has(key),
  );
  const addKeyCandidate =
    selectedNewKey && availableSettingKeys.includes(selectedNewKey)
      ? selectedNewKey
      : (availableSettingKeys[0] ?? "");
  const visibleRows =
    managedRows.length > visibleLimit ? managedRows.slice(0, visibleLimit) : managedRows;

  const settingLabel = (key: string) =>
    t(`agents:t3ManagedSettings.keys.${key}.label` as never, { defaultValue: key });

  return (
    <AdvancedSection
      title={t("agents:t3Policy.managedSettings.title")}
      description={t("agents:t3Policy.managedSettings.description")}
      badge={managedRows.length > 0 ? String(managedRows.length) : undefined}
      defaultOpen={managedRows.length > 0 || hasManagedConflicts}
      forceOpen={hasManagedConflicts || hasInvalidSettings}
      testId="t3-policy-managed-settings-section"
    >
      {availableSettingKeys.length > 0 ? (
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            label={t("agents:t3Policy.managedSettings.selectKey")}
            className="w-full sm:w-72"
            value={addKeyCandidate}
            options={availableSettingKeys.map((key) => ({
              value: key,
              label: settingLabel(key),
            }))}
            onChange={setSelectedNewKey}
          />
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={!addKeyCandidate}
            onClick={() => {
              if (!addKeyCandidate) return;
              if (managedRows.length + 1 > visibleLimit) {
                setVisibleLimit(managedRows.length + 1);
              }
              onAddRow(addKeyCandidate, effectiveMode);
              setSelectedNewKey("");
            }}
          >
            <PlusIcon data-icon="inline-start" />
            {t("agents:t3Policy.managedSettings.add")}
          </Button>
        </div>
      ) : null}

      {platformEntries.map((entry) => (
        <p key={entry.key} className="text-xs break-all text-muted-foreground">
          {t("agents:t3Policy.conflicts.platformSetting", {
            key: settingLabel(entry.key),
            value: entry.valueJson,
            state: entry.locked
              ? t("agents:t3Policy.managedSettings.locked")
              : t("agents:t3Policy.managedSettings.defaultOnly"),
          })}
        </p>
      ))}
      {managedRows.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          {t("agents:t3Policy.managedSettings.empty")}
        </p>
      ) : (
        <div className="flex flex-col gap-2" data-testid="t3-policy-managed-settings">
          {visibleRows.map((row) => (
            <TenantManagedSettingRow
              key={row.key}
              row={row}
              isPlatformLocked={platformLockedValueJson.has(row.key)}
              effectiveMode={effectiveMode}
              onUpdateValue={onUpdateValue}
              onUpdateLocked={onUpdateLocked}
              onRemove={onRemove}
            />
          ))}
          {managedRows.length > visibleRows.length ? (
            <div
              data-testid="t3-policy-managed-settings-more"
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
            >
              <span className="tabular-nums">
                {t("common:table.showingOf", {
                  shown: visibleRows.length,
                  total: managedRows.length,
                })}
              </span>
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={() => setVisibleLimit((prev) => prev + MANAGED_SETTINGS_PAGE_SIZE)}
              >
                {t("common:actions.showMore")}
              </Button>
            </div>
          ) : null}
        </div>
      )}
    </AdvancedSection>
  );
});

function TenantT3PolicyForm({ tenant, policy }: { tenant: string; policy: TenantT3Policy }) {
  const { t } = useTranslation(["agents", "common"]);
  const [syncedPolicy, setSyncedPolicy] = useState(policy);
  const [baseline, setBaseline] = useState<PolicyBaseline>(() => buildPolicyBaseline(policy));
  const [organization, setOrganization] = useState(policy.organization);
  const [supportUrl, setSupportUrl] = useState(policy.support_url);
  const [maxRuntimeMode, setMaxRuntimeMode] = useState<T3TenantRuntimeMode>(
    policy.max_runtime_mode,
  );
  const [selectedClients, setSelectedClients] = useState<T3PolicyClient[]>(() =>
    policy.allowed_clients.length === 0
      ? [...policy.platform_allowed_clients]
      : [...policy.allowed_clients],
  );
  const [clientsTouched, setClientsTouched] = useState(false);
  const [allowWebhookTasks, setAllowWebhookTasks] = useState<T3PolicyToggle>(
    policy.allow_webhook_tasks,
  );
  const [allowPreviewTunnel, setAllowPreviewTunnel] = useState<T3PolicyToggle>(
    policy.allow_preview_tunnel,
  );
  const [allowWorktreeLayoutCommands, setAllowWorktreeLayoutCommands] = useState<T3PolicyToggle>(
    policy.allow_worktree_layout_commands,
  );
  const [allowLinkedEnvironments, setAllowLinkedEnvironments] = useState<T3PolicyToggle>(
    policy.allow_linked_environments,
  );
  const [managedRows, setManagedRows] = useState<ManagedSettingRow[]>(() => baseline.rows);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [saveError, setSaveError] = useState<unknown>(null);

  if (policy !== syncedPolicy) {
    const nextBaseline = buildPolicyBaseline(policy);
    setSyncedPolicy(policy);
    setBaseline(nextBaseline);
    setOrganization(policy.organization);
    setSupportUrl(policy.support_url);
    setMaxRuntimeMode(policy.max_runtime_mode);
    setClientsTouched(false);
    setSelectedClients(
      policy.allowed_clients.length === 0
        ? [...policy.platform_allowed_clients]
        : [...policy.allowed_clients],
    );
    setAllowWebhookTasks(policy.allow_webhook_tasks);
    setAllowPreviewTunnel(policy.allow_preview_tunnel);
    setAllowWorktreeLayoutCommands(policy.allow_worktree_layout_commands);
    setAllowLinkedEnvironments(policy.allow_linked_environments);
    setManagedRows(nextBaseline.rows);
    setSaveError(null);
  }

  const modeOutcome = effectiveModeFor(maxRuntimeMode, policy.platform_max_runtime_mode_ceiling);
  const managedAnalysis = analyzeManagedRows(managedRows, baseline);
  const invalidSettingsCount = managedAnalysis.invalidCount;
  const rowByKey = managedAnalysis.rowByKey;
  const lockedKeys = managedAnalysis.lockedKeys;

  const supportUrlValid = isValidSupportUrl(supportUrl);
  const reviewButton = useRef<HTMLButtonElement>(null);
  const platformInvalid =
    !policy.platform_allowed_clients.includes("local-browser") ||
    policy.conflicts?.some((issue) => issue.field === "platform_policy");
  const serializedClients = clientsTouched
    ? serializeClients(selectedClients, policy.platform_allowed_clients)
    : policy.allowed_clients;
  const clientsValid =
    serializedClients.length === 0 ||
    (selectedClients.includes("local-browser") &&
      selectedClients.every((client) => policy.platform_allowed_clients.includes(client)));

  const effectiveClientsList: T3PolicyClient[] = selectedClients.filter((c) =>
    policy.platform_allowed_clients.includes(c),
  );

  const trimmedOrg = organization.trim();
  const trimmedSupportUrl = trimSupportUrl(supportUrl);
  const dirty =
    trimmedOrg !== policy.organization ||
    trimmedSupportUrl !== policy.support_url ||
    maxRuntimeMode !== policy.max_runtime_mode ||
    !clientsEqual(serializedClients, policy.allowed_clients) ||
    allowWebhookTasks !== policy.allow_webhook_tasks ||
    allowPreviewTunnel !== policy.allow_preview_tunnel ||
    allowWorktreeLayoutCommands !== policy.allow_worktree_layout_commands ||
    allowLinkedEnvironments !== policy.allow_linked_environments ||
    managedAnalysis.dirty;

  const buildPayload = (): UpdateTenantT3PolicyRequest => {
    const parsedSettings: Record<string, T3ManagedSettingRule> = {};
    for (const row of managedRows) {
      if (row.parsed.ok) {
        parsedSettings[row.key] = { value: row.parsed.value, locked: row.locked };
      }
    }
    return {
      organization: trimmedOrg,
      support_url: trimmedSupportUrl,
      max_runtime_mode: maxRuntimeMode,
      allowed_clients: [...serializedClients],
      allow_webhook_tasks: allowWebhookTasks,
      allow_preview_tunnel: allowPreviewTunnel,
      allow_worktree_layout_commands: allowWorktreeLayoutCommands,
      allow_linked_environments: allowLinkedEnvironments,
      managed_settings: parsedSettings,
    };
  };

  const save = useApiMutation({
    mutationFn: () =>
      api.agents.updateTenantT3Policy({
        headers: { "X-OpenGent-Tenant": tenant },
        body: buildPayload(),
      }),
    invalidate: [tenantT3PolicyKeys.all(tenant)],
    invalidateFilters: () => [
      {
        queryKey: [...instanceKeys.all(tenant), "detail"],
        predicate: ({ queryKey }) => queryKey.length === 5,
      },
    ],
    success: t("agents:t3Policy.saved"),
    toastError: false,
  });

  const conflicts: T3PolicyConflict[] = [...(policy.conflicts ?? [])];
  const seenConflicts = new Set<string>(
    conflicts.map((issue) => `${issue.field}\0${issue.key ?? ""}`),
  );
  const addConflict = (field: string, reason: string, key?: string) => {
    const dedup = `${field}\0${key ?? ""}`;
    if (!seenConflicts.has(dedup)) {
      seenConflicts.add(dedup);
      conflicts.push({ field, reason, key });
    }
  };
  if (platformInvalid) addConflict("platform_policy", "invalid_platform_policy");
  if (!RUNTIME_MODES.includes(maxRuntimeMode)) addConflict("max_runtime_mode", "invalid_value");
  if (modeOutcome.clamped) addConflict("max_runtime_mode", "platform_ceiling");
  if (!clientsValid)
    addConflict(
      "allowed_clients",
      selectedClients.includes("local-browser") ? "platform_restricted" : "local_browser_required",
    );
  if (!supportUrlValid && policy.support_url) addConflict("support_url", "https_required");
  for (const issue of managedAnalysis.conflicts) {
    addConflict(issue.field, issue.reason, issue.key);
  }

  const repairConflict = (conflict: T3PolicyConflict) => {
    switch (conflict.field) {
      case "support_url":
        setSupportUrl("");
        break;
      case "max_runtime_mode":
        setMaxRuntimeMode("inherit");
        break;
      case "allowed_clients":
        setClientsTouched(true);
        setSelectedClients([...policy.platform_allowed_clients]);
        break;
      case "allow_webhook_tasks":
        setAllowWebhookTasks("inherit");
        break;
      case "allow_preview_tunnel":
        setAllowPreviewTunnel("inherit");
        break;
      case "allow_worktree_layout_commands":
        setAllowWorktreeLayoutCommands("inherit");
        break;
      case "allow_linked_environments":
        setAllowLinkedEnvironments("inherit");
        break;
      case "managed_settings":
        if (conflict.key) {
          setManagedRows((prev) => prev.filter((row) => row.key !== conflict.key));
        }
        break;
      default:
        break;
    }
  };

  const toggleItems: {
    key: FeatureToggleKey;
    value: T3PolicyToggle;
    setValue: (next: T3PolicyToggle) => void;
    platformAllowed: boolean;
  }[] = [
    {
      key: "allow_webhook_tasks",
      value: allowWebhookTasks,
      setValue: setAllowWebhookTasks,
      platformAllowed: policy.platform_allow_webhook_tasks,
    },
    {
      key: "allow_preview_tunnel",
      value: allowPreviewTunnel,
      setValue: setAllowPreviewTunnel,
      platformAllowed: policy.platform_allow_preview_tunnel,
    },
    {
      key: "allow_worktree_layout_commands",
      value: allowWorktreeLayoutCommands,
      setValue: setAllowWorktreeLayoutCommands,
      platformAllowed: policy.platform_allow_worktree_layout_commands,
    },
    {
      key: "allow_linked_environments",
      value: allowLinkedEnvironments,
      setValue: setAllowLinkedEnvironments,
      platformAllowed: policy.platform_allow_linked_environments,
    },
  ];

  for (const item of toggleItems) {
    if (!TOGGLE_STATES.includes(item.value)) addConflict(item.key, "invalid_value");
    if (!item.platformAllowed && item.value === "enabled")
      addConflict(item.key, "platform_disabled");
  }
  const unresolved = conflicts.filter(({ field, key, reason }) => {
    if (field === "allowed_clients") return !clientsValid;
    if (field === "max_runtime_mode")
      return modeOutcome.clamped || !RUNTIME_MODES.includes(maxRuntimeMode);
    if (field === "managed_settings") {
      const currentRow = key ? rowByKey.get(key) : undefined;
      const baseRow = key ? baseline.rowByKey.get(key) : undefined;
      return (
        key &&
        currentRow !== undefined &&
        (reason === "platform_locked"
          ? lockedKeys.has(key)
          : reason !== "invalid_value" || baseRow?.valueJson === currentRow.valueJson)
      );
    }
    if (field === "support_url") return !supportUrlValid;
    const toggle = toggleItems.find((item) => item.key === field);
    return (
      !toggle ||
      !TOGGLE_STATES.includes(toggle.value) ||
      (!toggle.platformAllowed && toggle.value === "enabled")
    );
  });
  const formValid =
    supportUrlValid && clientsValid && invalidSettingsCount === 0 && unresolved.length === 0;

  const hasManagedConflicts = conflicts.some((issue) => issue.field === "managed_settings");
  const hasOrgConflicts = conflicts.some(
    (issue) => issue.field === "organization" || issue.field === "support_url",
  );

  const settingLabel = (key: string) =>
    t(`agents:t3ManagedSettings.keys.${key}.label` as never, { defaultValue: key });

  const conflictFieldLabel = (field: string) =>
    t(`agents:t3Policy.conflictFields.${field}` as never, { defaultValue: field });

  const handleMaxRuntimeModeChange = (nextMode: T3TenantRuntimeMode) => {
    setMaxRuntimeMode(nextMode);
    const nextEffective = effectiveModeFor(
      nextMode,
      policy.platform_max_runtime_mode_ceiling,
    ).effective;
    setManagedRows((prev) =>
      prev.map((row) => {
        if (row.key !== "defaultRuntimeMode") return row;
        const checked = parseT3ManagedSettingDraft(row.key, row.valueText, nextEffective);
        if (!checked.ok && checked.reason === "ceiling") {
          const clampedText = defaultT3ManagedSettingText("defaultRuntimeMode", nextEffective);
          return makeManagedSettingRow(row.key, clampedText, row.locked, nextEffective);
        }
        return {
          ...row,
          parsed: checked,
          valueJson: checked.ok ? JSON.stringify(checked.value) : "",
        };
      }),
    );
  };

  const handleAddManagedRow = (key: string, mode: T3RuntimeMode) => {
    const valueText = defaultT3ManagedSettingText(key, mode);
    setManagedRows((prev) => [...prev, makeManagedSettingRow(key, valueText, true, mode)]);
  };

  const handleUpdateManagedValue = (key: string, nextText: string, mode: T3RuntimeMode) => {
    setManagedRows((prev) =>
      prev.map((item) =>
        item.key === key ? makeManagedSettingRow(item.key, nextText, item.locked, mode) : item,
      ),
    );
  };

  const handleUpdateManagedLocked = (key: string, locked: boolean) => {
    setManagedRows((prev) => prev.map((item) => (item.key === key ? { ...item, locked } : item)));
  };

  const handleRemoveManagedRow = (key: string) => {
    setManagedRows((prev) => prev.filter((item) => item.key !== key));
  };

  const toggleClient = (client: T3PolicyClient, checked: boolean) => {
    setClientsTouched(true);
    setSelectedClients((prev) =>
      checked
        ? prev.includes(client)
          ? prev
          : [...prev, client]
        : prev.filter((c) => c !== client),
    );
  };

  const resetForm = () => {
    setOrganization(policy.organization);
    setSupportUrl(policy.support_url);
    setMaxRuntimeMode(policy.max_runtime_mode);
    setClientsTouched(false);
    setSelectedClients(
      policy.allowed_clients.length === 0
        ? [...policy.platform_allowed_clients]
        : [...policy.allowed_clients],
    );
    setAllowWebhookTasks(policy.allow_webhook_tasks);
    setAllowPreviewTunnel(policy.allow_preview_tunnel);
    setAllowWorktreeLayoutCommands(policy.allow_worktree_layout_commands);
    setAllowLinkedEnvironments(policy.allow_linked_environments);
    setManagedRows(baseline.rows);
    setSaveError(null);
  };

  return (
    <section
      data-testid="tenant-t3-policy-section"
      className="flex flex-col gap-4"
      aria-label={t("agents:t3Policy.title")}
    >
      <Card>
        <CardHeader>
          <CardTitle>{t("agents:t3Policy.title")}</CardTitle>
          <CardDescription>{t("agents:t3Policy.description")}</CardDescription>
          <CardAction>
            <Button
              type="button"
              variant="outline"
              size="sm"
              ref={reviewButton}
              data-testid="t3-policy-preview-button"
              disabled={!formValid || save.isPending}
              onClick={() => setPreviewOpen(true)}
            >
              <FileCode2Icon data-icon="inline-start" />
              {t("agents:t3Policy.preview.open")}
            </Button>
          </CardAction>
        </CardHeader>

        <CardContent>
          <FieldGroup>
            {saveError ? <ErrorAlert error={saveError} /> : null}

            {platformInvalid ? (
              <p role="alert">{t("agents:t3Policy.conflicts.platformInvalid")}</p>
            ) : policy.runnable === false ? (
              <p role="alert">{t("agents:t3Policy.conflicts.blocked")}</p>
            ) : null}
            {conflicts.length > 0 ? (
              <Alert variant="destructive" data-testid="t3-policy-conflicts" aria-live="polite">
                <TriangleAlertIcon />
                <AlertTitle>{t("agents:t3Policy.conflicts.title")}</AlertTitle>
                <AlertDescription>
                  <p>{t("agents:t3Policy.conflicts.description")}</p>
                  <ul className="mt-2 list-disc pl-5">
                    {conflicts.map((conflict) => (
                      <li key={`${conflict.field}:${conflict.key ?? ""}:${conflict.reason}`}>
                        <span>{conflictFieldLabel(conflict.field)}</span>
                        {conflict.key ? ` (${settingLabel(conflict.key)})` : ""}:{" "}
                        {t(("agents:t3Policy.reasons." + conflict.reason) as never, {
                          defaultValue: conflict.reason,
                        })}
                      </li>
                    ))}
                  </ul>
                  {unresolved.length === 0 ? (
                    <p role="status">{t("agents:t3Policy.conflicts.ready")}</p>
                  ) : null}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="mt-3"
                    disabled={
                      save.isPending ||
                      !unresolved.some((issue) => issue.field !== "platform_policy")
                    }
                    onClick={() => {
                      unresolved.forEach(repairConflict);
                      requestAnimationFrame(() => reviewButton.current?.focus());
                    }}
                  >
                    {t("agents:t3Policy.conflicts.repair")}
                  </Button>
                </AlertDescription>
              </Alert>
            ) : null}

            <Alert>
              <LockIcon className="text-muted-foreground" />
              <AlertDescription>{t("agents:t3Policy.startupBaselineNotice")}</AlertDescription>
            </Alert>

            <Field>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <FieldLabel>{t("agents:t3Policy.fields.maxRuntimeMode")}</FieldLabel>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge variant="outline" data-testid="t3-policy-mode-ceiling">
                    <LockIcon data-icon="inline-start" />
                    {t("agents:t3Policy.platformCeiling", {
                      value: t(
                        `agents:t3Policy.runtimeModes.${policy.platform_max_runtime_mode_ceiling}`,
                      ),
                    })}
                  </Badge>
                  <Badge variant="secondary" data-testid="t3-policy-mode-effective">
                    {t("agents:t3Policy.effectiveValue", {
                      value: t(`agents:t3Policy.runtimeModes.${modeOutcome.effective}`),
                    })}
                  </Badge>
                </div>
              </div>
              <OptionSelect
                label={t("agents:t3Policy.fields.maxRuntimeMode")}
                className="w-full sm:w-80"
                value={maxRuntimeMode}
                options={RUNTIME_MODES.map((mode) => ({
                  value: mode,
                  disabled: effectiveModeFor(mode, policy.platform_max_runtime_mode_ceiling)
                    .clamped,
                  label: t(`agents:t3Policy.runtimeModes.${mode}`),
                }))}
                onChange={(v) => handleMaxRuntimeModeChange(v as T3TenantRuntimeMode)}
              />
              <FieldDescription>
                {modeOutcome.clamped
                  ? t("agents:t3Policy.fields.maxRuntimeModeClamped", {
                      ceiling: t(
                        `agents:t3Policy.runtimeModes.${policy.platform_max_runtime_mode_ceiling}`,
                      ),
                    })
                  : t("agents:t3Policy.fields.maxRuntimeModeHelp")}
              </FieldDescription>
            </Field>

            <FieldSet className="border-t pt-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <FieldLegend variant="label">
                  {t("agents:t3Policy.fields.allowedClients")}
                </FieldLegend>
                <Badge variant="secondary">
                  {t("agents:t3Policy.effectiveValue", {
                    value:
                      effectiveClientsList.length > 0
                        ? effectiveClientsList
                            .map((c) => t(`agents:t3Policy.clients.${c}`))
                            .join(", ")
                        : t("agents:t3Policy.none"),
                  })}
                </Badge>
              </div>

              <div className="flex flex-wrap gap-4 pt-1">
                {POLICY_CLIENTS.map((client) => {
                  const platformAllows = policy.platform_allowed_clients.includes(client);
                  const checked = selectedClients.includes(client);
                  const lockedRequired = client === "local-browser" && checked && platformAllows;
                  return (
                    <Field key={client} orientation="horizontal" className="w-auto gap-2">
                      <Checkbox
                        id={`t3-policy-client-${client}`}
                        checked={checked}
                        disabled={lockedRequired || (!platformAllows && !checked) || save.isPending}
                        aria-invalid={!clientsValid}
                        aria-describedby="tenant-client-hint"
                        onCheckedChange={(c) => toggleClient(client, Boolean(c))}
                      />
                      <FieldLabel htmlFor={`t3-policy-client-${client}`} className="font-normal">
                        {t(`agents:t3Policy.clients.${client}`)}
                      </FieldLabel>
                      {client === "local-browser" && platformAllows ? (
                        <Badge variant="secondary" className="text-xs font-normal">
                          {t("agents:t3Policy.requiredBadge")}
                        </Badge>
                      ) : null}
                      {!platformAllows ? (
                        <Badge variant="outline" className="text-xs text-muted-foreground">
                          {t("agents:t3Policy.platformBlockedBadge")}
                        </Badge>
                      ) : null}
                    </Field>
                  );
                })}
              </div>
              <FieldDescription id="tenant-client-hint" aria-live="polite">
                {clientsValid
                  ? t("agents:t3Policy.fields.allowedClientsHelp")
                  : t("agents:t3Policy.fields.allowedClientsRequired")}
              </FieldDescription>
            </FieldSet>

            <div className="flex flex-col gap-3 border-t pt-4">
              <div className="flex flex-col gap-0.5">
                <span className="text-sm font-medium text-foreground">
                  {t("agents:t3Policy.limits.title")}
                </span>
                <span className="text-xs text-muted-foreground">
                  {t("agents:t3Policy.limits.description")}
                </span>
              </div>

              <div className="grid gap-3 md:grid-cols-2">
                {toggleItems.map((item) => {
                  const outcome = effectiveToggleFor(item.value, item.platformAllowed);
                  const checked = item.platformAllowed && item.value !== "disabled";
                  const switchId = `t3-policy-toggle-switch-${item.key}`;
                  return (
                    <div
                      key={item.key}
                      data-testid={`t3-policy-toggle-${item.key}`}
                      className="flex flex-col gap-1.5 rounded-lg bg-muted/30 p-3.5"
                    >
                      <Field orientation="horizontal">
                        <Switch
                          id={switchId}
                          checked={checked}
                          disabled={!item.platformAllowed || save.isPending}
                          onCheckedChange={(next) => item.setValue(next ? "inherit" : "disabled")}
                        />
                        <FieldContent>
                          <div className="flex flex-wrap items-center gap-2">
                            <FieldLabel htmlFor={switchId}>
                              {t(`agents:t3Policy.limits.items.${item.key}.label`)}
                            </FieldLabel>
                            {!item.platformAllowed ? (
                              <Badge variant="outline" className="text-xs text-muted-foreground">
                                {t("agents:t3Policy.platformBlockedBadge")}
                              </Badge>
                            ) : null}
                          </div>
                          <FieldDescription>
                            {t(`agents:t3Policy.limits.items.${item.key}.help`)}
                          </FieldDescription>
                        </FieldContent>
                      </Field>
                      {outcome.clamped ? (
                        <span className="text-xs text-warning-foreground">
                          {t("agents:t3Policy.limits.clampedByPlatform")}
                        </span>
                      ) : null}
                    </div>
                  );
                })}
              </div>
            </div>

            <AdvancedSection
              title={t("agents:t3Policy.orgSectionTitle")}
              defaultOpen={Boolean(policy.organization || policy.support_url)}
              forceOpen={!supportUrlValid || hasOrgConflicts}
              testId="t3-policy-org-section"
            >
              <div className="grid gap-4 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="t3-policy-org">
                    {t("agents:t3Policy.fields.organization")}
                  </FieldLabel>
                  <Input
                    id="t3-policy-org"
                    maxLength={128}
                    placeholder={policy.organization ? "" : policy.effective_organization}
                    value={organization}
                    onChange={(e) => setOrganization(e.target.value)}
                  />
                  <FieldDescription>
                    {t("agents:t3Policy.fields.organizationHelp", {
                      effective:
                        trimmedOrg ||
                        (policy.organization
                          ? t("agents:t3Policy.conflicts.inherit")
                          : policy.effective_organization),
                    })}
                  </FieldDescription>
                </Field>

                <Field>
                  <FieldLabel htmlFor="t3-policy-support-url">
                    {t("agents:t3Policy.fields.supportUrl")}
                  </FieldLabel>
                  <Input
                    id="t3-policy-support-url"
                    className="font-mono"
                    aria-invalid={!supportUrlValid}
                    aria-describedby="tenant-url-hint"
                    placeholder={
                      policy.support_url
                        ? ""
                        : policy.effective_support_url || "https://support.example.com"
                    }
                    value={supportUrl}
                    onPaste={(event) => handleSupportUrlPaste(event, setSupportUrl)}
                    onChange={(e) => setSupportUrl(e.target.value)}
                  />
                  <FieldDescription id="tenant-url-hint" aria-live="polite">
                    {supportUrlValid
                      ? t("agents:t3Policy.fields.supportUrlHelp", {
                          effective:
                            trimmedSupportUrl ||
                            (policy.support_url
                              ? t("agents:t3Policy.conflicts.inherit")
                              : policy.effective_support_url) ||
                            t("agents:t3Policy.none"),
                        })
                      : t("agents:t3Policy.fields.supportUrlInvalid")}
                  </FieldDescription>
                </Field>
              </div>
            </AdvancedSection>

            <TenantManagedSettingsSection
              managedRows={managedRows}
              allowedSettingKeys={policy.allowed_setting_keys}
              platformEntries={baseline.platformEntries}
              platformLockedValueJson={baseline.platformLockedValueJson}
              effectiveMode={modeOutcome.effective}
              hasManagedConflicts={hasManagedConflicts}
              hasInvalidSettings={invalidSettingsCount > 0}
              onAddRow={handleAddManagedRow}
              onUpdateValue={handleUpdateManagedValue}
              onUpdateLocked={handleUpdateManagedLocked}
              onRemove={handleRemoveManagedRow}
            />
          </FieldGroup>
        </CardContent>

        <CardFooter className="justify-end gap-2">
          {dirty ? (
            <Button type="button" variant="outline" disabled={save.isPending} onClick={resetForm}>
              {t("agents:t3Policy.reset")}
            </Button>
          ) : null}
          <Button
            type="button"
            disabled={!dirty || !formValid || save.isPending}
            onClick={() => {
              setSaveError(null);
              save.mutate(undefined, { onError: setSaveError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>

      {previewOpen ? (
        <LazyDeferredDialog
          load={loadT3PolicyPreviewSheet}
          componentProps={{
            tenant,
            open: previewOpen,
            onOpenChange: setPreviewOpen,
            draftPolicy: buildPayload(),
            hasUnsavedChanges: dirty,
            draftValid: formValid,
          }}
          onClose={() => setPreviewOpen(false)}
        />
      ) : null}
    </section>
  );
}
