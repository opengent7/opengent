import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useRef, useState } from "react";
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

type ManagedSettingRow = {
  key: string;
  valueText: string;
  locked: boolean;
};

type FeatureToggleKey =
  | "allow_webhook_tasks"
  | "allow_preview_tunnel"
  | "allow_worktree_layout_commands"
  | "allow_linked_environments";

function toManagedSettingRows(
  settings: Record<string, T3ManagedSettingRule> | undefined,
): ManagedSettingRow[] {
  return Object.entries(settings ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, rule]) => ({
      key,
      valueText: JSON.stringify(rule.value ?? null),
      locked: Boolean(rule.locked),
    }));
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

  return (
    <TenantT3PolicyForm
      key={tenant + JSON.stringify(query.data)}
      tenant={tenant}
      policy={query.data}
    />
  );
}

function TenantT3PolicyForm({ tenant, policy }: { tenant: string; policy: TenantT3Policy }) {
  const { t } = useTranslation(["agents", "common"]);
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
  const [managedRows, setManagedRows] = useState<ManagedSettingRow[]>(() =>
    toManagedSettingRows(policy.managed_settings),
  );
  const [selectedNewKey, setSelectedNewKey] = useState("");
  const [previewOpen, setPreviewOpen] = useState(false);
  const [saveError, setSaveError] = useState<unknown>(null);

  const modeOutcome = effectiveModeFor(maxRuntimeMode, policy.platform_max_runtime_mode_ceiling);

  const usedKeys = new Set(managedRows.map((row) => row.key));
  const availableSettingKeys = policy.allowed_setting_keys.filter(
    (key) => !usedKeys.has(key) && !policy.platform_managed_settings?.[key]?.locked,
  );
  const addKeyCandidate =
    selectedNewKey && availableSettingKeys.includes(selectedNewKey)
      ? selectedNewKey
      : (availableSettingKeys[0] ?? "");

  const parsedSettings: Record<string, T3ManagedSettingRule> = {};
  const invalidSettingReasons = new Map<string, "json" | "value" | "ceiling">();
  for (const row of managedRows) {
    const parsed = parseT3ManagedSettingDraft(row.key, row.valueText, modeOutcome.effective);
    if (!parsed.ok) {
      invalidSettingReasons.set(row.key, parsed.reason);
    } else {
      parsedSettings[row.key] = { value: parsed.value, locked: row.locked };
    }
  }

  const supportUrlValid = isValidSupportUrl(supportUrl);
  const reviewButton = useRef<HTMLButtonElement>(null);
  const platformInvalid =
    !policy.platform_allowed_clients.includes("local-browser") ||
    policy.conflicts?.some((issue) => issue.field === "platform_policy");
  const serializedClients = clientsTouched
    ? serializeClients(selectedClients, policy.platform_allowed_clients)
    : [...policy.allowed_clients];
  const clientsValid =
    serializedClients.length === 0 ||
    (selectedClients.includes("local-browser") &&
      selectedClients.every((client) => policy.platform_allowed_clients.includes(client)));
  const baselineClients = [...policy.allowed_clients];

  const effectiveClientsList: T3PolicyClient[] = selectedClients.filter((c) =>
    policy.platform_allowed_clients.includes(c),
  );

  const nextPayload: UpdateTenantT3PolicyRequest = {
    organization: organization.trim(),
    support_url: trimSupportUrl(supportUrl),
    max_runtime_mode: maxRuntimeMode,
    allowed_clients: serializedClients,
    allow_webhook_tasks: allowWebhookTasks,
    allow_preview_tunnel: allowPreviewTunnel,
    allow_worktree_layout_commands: allowWorktreeLayoutCommands,
    allow_linked_environments: allowLinkedEnvironments,
    managed_settings: parsedSettings,
  };

  const baselinePayload = JSON.stringify({
    organization: policy.organization,
    support_url: policy.support_url,
    max_runtime_mode: policy.max_runtime_mode,
    allowed_clients: baselineClients,
    allow_webhook_tasks: policy.allow_webhook_tasks,
    allow_preview_tunnel: policy.allow_preview_tunnel,
    allow_worktree_layout_commands: policy.allow_worktree_layout_commands,
    allow_linked_environments: policy.allow_linked_environments,
    managed_settings: toManagedSettingRows(policy.managed_settings),
  });
  const currentSignature = JSON.stringify({
    organization: organization.trim(),
    support_url: trimSupportUrl(supportUrl),
    max_runtime_mode: maxRuntimeMode,
    allowed_clients: serializedClients,
    allow_webhook_tasks: allowWebhookTasks,
    allow_preview_tunnel: allowPreviewTunnel,
    allow_worktree_layout_commands: allowWorktreeLayoutCommands,
    allow_linked_environments: allowLinkedEnvironments,
    managed_settings: managedRows,
  });
  const dirty = currentSignature !== baselinePayload;

  const save = useApiMutation({
    mutationFn: () =>
      api.agents.updateTenantT3Policy({
        headers: { "X-OpenGent-Tenant": tenant },
        body: nextPayload,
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
  const addConflict = (field: string, reason: string, key?: string) => {
    if (!conflicts.some((issue) => issue.field === field && issue.key === key))
      conflicts.push({ field, reason, key });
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
  const lockedKeys = new Set<string>();
  for (const row of managedRows) {
    if (!policy.allowed_setting_keys.includes(row.key))
      addConflict("managed_settings", "invalid_key", row.key);
    const rule = policy.platform_managed_settings?.[row.key];
    if (
      rule?.locked &&
      (!row.locked || JSON.stringify(rule.value) !== JSON.stringify(parsedSettings[row.key]?.value))
    ) {
      lockedKeys.add(row.key);
      addConflict("managed_settings", "platform_locked", row.key);
    }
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
    if (field === "managed_settings")
      return (
        key &&
        usedKeys.has(key) &&
        (reason === "platform_locked"
          ? lockedKeys.has(key)
          : reason !== "invalid_value" ||
            JSON.stringify(policy.managed_settings?.[key]?.value) ===
              JSON.stringify(parsedSettings[key]?.value))
      );
    if (field === "support_url") return !supportUrlValid;
    const toggle = toggleItems.find((item) => item.key === field);
    return (
      !toggle ||
      !TOGGLE_STATES.includes(toggle.value) ||
      (!toggle.platformAllowed && toggle.value === "enabled")
    );
  });
  const formValid =
    supportUrlValid && clientsValid && invalidSettingReasons.size === 0 && unresolved.length === 0;

  const hasManagedConflicts = conflicts.some((issue) => issue.field === "managed_settings");
  const hasOrgConflicts = conflicts.some(
    (issue) => issue.field === "organization" || issue.field === "support_url",
  );

  const settingLabel = (key: string) =>
    t(`agents:t3ManagedSettings.keys.${key}.label` as never, { defaultValue: key });

  const settingDescription = (key: string) =>
    t(`agents:t3ManagedSettings.keys.${key}.description` as never, { defaultValue: "" });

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
          return {
            ...row,
            valueText: defaultT3ManagedSettingText("defaultRuntimeMode", nextEffective),
          };
        }
        return row;
      }),
    );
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
    setManagedRows(toManagedSettingRows(policy.managed_settings));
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
                      <li key={JSON.stringify([conflict.field, conflict.key, conflict.reason])}>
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
                        organization.trim() ||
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
                            trimSupportUrl(supportUrl) ||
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

            <AdvancedSection
              title={t("agents:t3Policy.managedSettings.title")}
              description={t("agents:t3Policy.managedSettings.description")}
              badge={managedRows.length > 0 ? String(managedRows.length) : undefined}
              defaultOpen={managedRows.length > 0 || hasManagedConflicts}
              forceOpen={hasManagedConflicts || invalidSettingReasons.size > 0}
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
                      setManagedRows((prev) => [
                        ...prev,
                        {
                          key: addKeyCandidate,
                          valueText: defaultT3ManagedSettingText(
                            addKeyCandidate,
                            modeOutcome.effective,
                          ),
                          locked: true,
                        },
                      ]);
                      setSelectedNewKey("");
                    }}
                  >
                    <PlusIcon data-icon="inline-start" />
                    {t("agents:t3Policy.managedSettings.add")}
                  </Button>
                </div>
              ) : null}

              {Object.entries(policy.platform_managed_settings ?? {}).map(([key, rule]) => (
                <p key={key} className="text-xs break-all text-muted-foreground">
                  {t("agents:t3Policy.conflicts.platformSetting", {
                    key: settingLabel(key),
                    value: JSON.stringify(rule.value),
                    state: rule.locked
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
                  {managedRows.map((row) => {
                    const invalidReason = invalidSettingReasons.get(row.key);
                    const invalid = invalidReason !== undefined;
                    const label = settingLabel(row.key);
                    const description = settingDescription(row.key);
                    const isPlatformLocked = Boolean(
                      policy.platform_managed_settings?.[row.key]?.locked,
                    );
                    const errorText =
                      invalidReason === "ceiling"
                        ? t("agents:t3ManagedSettings.exceedsCeiling")
                        : invalidReason === "value"
                          ? t("agents:t3ManagedSettings.invalidValue")
                          : t("agents:t3Policy.managedSettings.invalidJson");
                    return (
                      <div
                        key={row.key}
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
                              maxRuntimeMode={modeOutcome.effective}
                              ariaLabel={t("agents:t3Policy.managedSettings.valueAria", {
                                key: row.key,
                              })}
                              invalid={invalid}
                              onChangeText={(nextText) =>
                                setManagedRows((prev) =>
                                  prev.map((item) =>
                                    item.key === row.key ? { ...item, valueText: nextText } : item,
                                  ),
                                )
                              }
                            />
                            {invalid ? (
                              <span
                                id={`setting-error-${row.key}`}
                                className="text-xs text-destructive"
                              >
                                {errorText}
                              </span>
                            ) : null}
                          </div>
                        </div>
                        <div className="flex shrink-0 items-center gap-3 pt-1 sm:pt-2">
                          <Field orientation="horizontal" className="w-auto gap-2">
                            <Switch
                              id={`t3-setting-lock-${row.key}`}
                              aria-label={t("agents:t3Policy.managedSettings.lockedAria", {
                                key: row.key,
                              })}
                              checked={row.locked}
                              disabled={isPlatformLocked}
                              onCheckedChange={(checked) =>
                                setManagedRows((prev) =>
                                  prev.map((item) =>
                                    item.key === row.key ? { ...item, locked: checked } : item,
                                  ),
                                )
                              }
                            />
                            <FieldLabel
                              htmlFor={`t3-setting-lock-${row.key}`}
                              className="font-normal"
                            >
                              {row.locked
                                ? t("agents:t3Policy.managedSettings.locked")
                                : t("agents:t3Policy.managedSettings.defaultOnly")}
                            </FieldLabel>
                          </Field>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={t("agents:t3Policy.managedSettings.removeAria", {
                              key: row.key,
                            })}
                            onClick={() =>
                              setManagedRows((prev) => prev.filter((item) => item.key !== row.key))
                            }
                          >
                            <Trash2Icon />
                          </Button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </AdvancedSection>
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
            draftPolicy: nextPayload,
            hasUnsavedChanges: dirty,
            draftValid: formValid,
          }}
          onClose={() => setPreviewOpen(false)}
        />
      ) : null}
    </section>
  );
}
