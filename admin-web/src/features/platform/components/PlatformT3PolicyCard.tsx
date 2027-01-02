import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  ChevronLeftIcon,
  ChevronRightIcon,
  PlusIcon,
  RotateCcwIcon,
  Trash2Icon,
} from "~/components/icons";
import { memo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { T3ManagedSettingValueInput } from "~/features/agents/components/T3ManagedSettingValueInput";
import {
  allowedRuntimeModesForCeiling,
  defaultT3ManagedSettingText,
  parseT3ManagedSettingDraft,
} from "~/features/agents/t3ManagedSettings";
import {
  handleSupportUrlPaste,
  isValidSupportUrl,
  trimSupportUrl,
} from "~/features/agents/t3PolicyValidation";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys, platformT3PolicyQuery } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { sameSet } from "~/lib/utils";

type PlatformT3Policy = components["schemas"]["PlatformT3Policy"];
type T3RuntimeMode = components["schemas"]["T3RuntimeMode"];
type T3PolicyClient = components["schemas"]["T3PolicyClient"];
type T3ManagedSettingRule = components["schemas"]["T3ManagedSettingRule"];
type T3PolicyConflict = components["schemas"]["T3PolicyConflict"];

const RUNTIME_MODES: readonly T3RuntimeMode[] = [
  "approval-required",
  "auto-accept-edits",
  "auto",
  "full-access",
];

const POLICY_CLIENTS: readonly T3PolicyClient[] = ["desktop", "local-browser", "remote"];
const MANAGED_SETTINGS_PAGINATION_THRESHOLD = 30;
const MANAGED_SETTINGS_PER_PAGE = 20;

type ParsedSetting = ReturnType<typeof parseT3ManagedSettingDraft>;

type ManagedSettingDraft = {
  key: string;
  valueText: string;
  locked: boolean;
  parsed: ParsedSetting;
  valueJson: string;
};

type BaselineEntry = {
  locked: boolean;
  valueJson: string;
};

function makeManagedDraft(
  key: string,
  valueText: string,
  locked: boolean,
  maxRuntimeMode: T3RuntimeMode,
): ManagedSettingDraft {
  const parsed = parseT3ManagedSettingDraft(key, valueText, maxRuntimeMode);
  return {
    key,
    valueText,
    locked,
    parsed,
    valueJson: parsed.ok ? JSON.stringify(parsed.value) : "",
  };
}

function serializeManagedSettings(
  settings: Record<string, T3ManagedSettingRule>,
  maxRuntimeMode: T3RuntimeMode,
): ManagedSettingDraft[] {
  return Object.entries(settings)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, rule]) =>
      makeManagedDraft(
        key,
        rule.value === undefined ? "null" : JSON.stringify(rule.value),
        Boolean(rule.locked),
        maxRuntimeMode,
      ),
    );
}

function buildBaselineEntryMap(
  settings: Record<string, T3ManagedSettingRule> | undefined,
): Map<string, BaselineEntry> {
  const map = new Map<string, BaselineEntry>();
  for (const [key, rule] of Object.entries(settings ?? {})) {
    map.set(key, {
      locked: Boolean(rule.locked),
      valueJson: rule.value === undefined ? "null" : JSON.stringify(rule.value),
    });
  }
  return map;
}

function managedEntriesDirty(
  entries: readonly ManagedSettingDraft[],
  baselineMap: ReadonlyMap<string, BaselineEntry>,
): boolean {
  if (entries.length !== baselineMap.size) return true;
  for (const entry of entries) {
    if (!entry.parsed.ok) return true;
    const base = baselineMap.get(entry.key);
    if (!base || base.locked !== entry.locked || base.valueJson !== entry.valueJson) return true;
  }
  return false;
}

export function PlatformT3PolicyCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(platformT3PolicyQuery());
  return (
    <QuerySettingsCard
      title={t("t3Policy.title")}
      query={query}
      skeletonClassName="h-48"
      testId="platform-t3-policy-card"
    >
      {(policy) => <PlatformT3PolicyForm policy={policy} />}
    </QuerySettingsCard>
  );
}

type PlatformManagedSettingRowProps = {
  entry: ManagedSettingDraft;
  maxRuntimeMode: T3RuntimeMode;
  saving: boolean;
  onUpdateValue: (key: string, nextVal: string, mode: T3RuntimeMode) => void;
  onUpdateLocked: (key: string, locked: boolean) => void;
  onRemove: (key: string) => void;
};

const PlatformManagedSettingRow = memo(function PlatformManagedSettingRow({
  entry,
  maxRuntimeMode,
  saving,
  onUpdateValue,
  onUpdateLocked,
  onRemove,
}: PlatformManagedSettingRowProps) {
  const { t, i18n } = useTranslation(["platform", "agents"]);
  const labelText = t(`agents:t3ManagedSettings.keys.${entry.key}.label` as never, {
    defaultValue: entry.key,
  });
  const descText = i18n.exists(`agents:t3ManagedSettings.keys.${entry.key}.description`)
    ? t(`agents:t3ManagedSettings.keys.${entry.key}.description` as never)
    : undefined;
  const errorMessage = !entry.parsed.ok
    ? entry.parsed.reason === "ceiling"
      ? t("agents:t3ManagedSettings.exceedsCeiling")
      : entry.parsed.reason === "value"
        ? t("agents:t3ManagedSettings.invalidValue")
        : t("platform:t3Policy.managedSettings.valueInvalid")
    : null;

  return (
    <div className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3 sm:flex-row sm:items-start sm:justify-between">
      <div className="flex flex-1 flex-col gap-2">
        <div className="flex flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-sm font-medium text-foreground">{labelText}</span>
            {labelText !== entry.key ? (
              <span className="font-mono text-xs text-muted-foreground">{entry.key}</span>
            ) : null}
          </div>
          {descText ? <span className="text-xs text-muted-foreground">{descText}</span> : null}
        </div>
        <Field data-invalid={!entry.parsed.ok}>
          <T3ManagedSettingValueInput
            id={`platform-t3-setting-${entry.key}`}
            settingKey={entry.key}
            valueText={entry.valueText}
            maxRuntimeMode={maxRuntimeMode}
            disabled={saving}
            invalid={!entry.parsed.ok}
            ariaLabel={labelText}
            onChangeText={(nextVal) => onUpdateValue(entry.key, nextVal, maxRuntimeMode)}
          />
          {errorMessage ? <FieldError>{errorMessage}</FieldError> : null}
        </Field>
      </div>
      <div className="flex items-center gap-3 pt-1 sm:pt-2">
        <div className="flex items-center gap-2">
          <Switch
            id={`platform-t3-setting-locked-${entry.key}`}
            disabled={saving}
            checked={entry.locked}
            onCheckedChange={(checked) => onUpdateLocked(entry.key, checked)}
          />
          <FieldLabel htmlFor={`platform-t3-setting-locked-${entry.key}`}>
            {t(
              entry.locked
                ? "platform:t3Policy.managedSettings.locked"
                : "platform:t3Policy.managedSettings.defaultOnly",
            )}
          </FieldLabel>
        </div>
        <Button
          type="button"
          size="icon-sm"
          variant="ghost"
          disabled={saving}
          aria-label={`${t("platform:t3Policy.managedSettings.remove")} ${entry.key}`}
          onClick={() => onRemove(entry.key)}
        >
          <Trash2Icon />
        </Button>
      </div>
    </div>
  );
});

type PlatformManagedSettingsSectionProps = {
  entries: ManagedSettingDraft[];
  allowedKeys: readonly string[];
  maxRuntimeMode: T3RuntimeMode;
  entriesValid: boolean;
  saving: boolean;
  onAddKey: (key: string, mode: T3RuntimeMode) => void;
  onUpdateValue: (key: string, nextVal: string, mode: T3RuntimeMode) => void;
  onUpdateLocked: (key: string, locked: boolean) => void;
  onRemove: (key: string) => void;
};

const PlatformManagedSettingsSection = memo(function PlatformManagedSettingsSection({
  entries,
  allowedKeys,
  maxRuntimeMode,
  entriesValid,
  saving,
  onAddKey,
  onUpdateValue,
  onUpdateLocked,
  onRemove,
}: PlatformManagedSettingsSectionProps) {
  const { t } = useTranslation(["platform", "agents", "common"]);
  const [pendingKey, setPendingKey] = useState("");
  const searchInputRef = useRef<SearchInputHandle>(null);
  const [search, setSearch] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const [page, setPage] = useState(0);
  const usedKeys = new Set(entries.map((e) => e.key));
  const remainingKeys = allowedKeys.filter((k) => !usedKeys.has(k));
  const selectedAddKey =
    pendingKey && remainingKeys.includes(pendingKey) ? pendingKey : (remainingKeys[0] ?? "");

  const settingLabel = (key: string): string =>
    String(t(`agents:t3ManagedSettings.keys.${key}.label` as never, { defaultValue: key }));

  const paginate = entries.length > MANAGED_SETTINGS_PAGINATION_THRESHOLD;
  const needle = (paginate ? (search ?? "") : "").trim().toLowerCase();
  const filteredEntries = needle
    ? entries.filter(
        (entry) =>
          entry.key.toLowerCase().includes(needle) ||
          settingLabel(entry.key).toLowerCase().includes(needle),
      )
    : entries;
  const totalPages = Math.max(1, Math.ceil(filteredEntries.length / MANAGED_SETTINGS_PER_PAGE));
  const safePage = paginate ? Math.min(page, totalPages - 1) : 0;
  const visibleEntries = paginate
    ? filteredEntries.slice(
        safePage * MANAGED_SETTINGS_PER_PAGE,
        (safePage + 1) * MANAGED_SETTINGS_PER_PAGE,
      )
    : filteredEntries;

  const resetSearch = () => {
    searchInputRef.current?.clear();
    setSearch(undefined);
    setPage(0);
  };

  return (
    <AdvancedSection
      title={t("platform:t3Policy.managedSettings.title")}
      description={t("platform:t3Policy.managedSettings.description")}
      badge={
        entries.length > 0
          ? t("platform:t3Policy.managedSettings.countBadge", { count: entries.length })
          : undefined
      }
      defaultOpen={entries.length > 0}
      forceOpen={!entriesValid}
      testId="platform-t3-managed-settings"
    >
      {remainingKeys.length > 0 ? (
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            label={t("platform:t3Policy.managedSettings.selectKey")}
            className="w-full sm:w-72"
            disabled={saving}
            value={selectedAddKey}
            options={remainingKeys.map((key) => ({
              value: key,
              label: settingLabel(key),
            }))}
            onChange={setPendingKey}
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={!selectedAddKey || saving}
            onClick={() => {
              if (!selectedAddKey) return;
              onAddKey(selectedAddKey, maxRuntimeMode);
              setPendingKey("");
              if (entries.length + 1 > MANAGED_SETTINGS_PAGINATION_THRESHOLD) {
                searchInputRef.current?.clear();
                setSearch(undefined);
                setPage(Math.floor(entries.length / MANAGED_SETTINGS_PER_PAGE));
              }
            }}
          >
            <PlusIcon data-icon="inline-start" />
            {t("platform:t3Policy.managedSettings.addKey")}
          </Button>
        </div>
      ) : null}

      {entries.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          {allowedKeys.length === 0
            ? t("platform:t3Policy.managedSettings.noAllowedKeys")
            : t("platform:t3Policy.managedSettings.empty")}
        </p>
      ) : (
        <div className="flex flex-col gap-2">
          {paginate ? (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <DebouncedSearchInput
                  ref={searchInputRef}
                  className="w-64"
                  value={search}
                  onCommit={(next) => {
                    setSearch(next);
                    setPage(0);
                  }}
                  onHasTextChange={setHasSearchText}
                  placeholder={t("common:search.placeholderGeneric")}
                  aria-label={t("common:search.placeholderGeneric")}
                />
                {hasSearchText || needle ? (
                  <Button type="button" variant="ghost" size="sm" onClick={resetSearch}>
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
              </div>
              <span className="text-xs text-muted-foreground tabular-nums">
                {t("common:table.showingOf", {
                  shown: visibleEntries.length,
                  total: filteredEntries.length,
                })}
              </span>
            </div>
          ) : null}
          {visibleEntries.length === 0 ? (
            <div className="flex flex-col items-center gap-2 rounded-lg border py-6 text-center text-xs text-muted-foreground">
              <span>{t("common:table.noMatch")}</span>
              <Button type="button" variant="outline" size="sm" onClick={resetSearch}>
                {t("common:actions.resetFilters")}
              </Button>
            </div>
          ) : (
            visibleEntries.map((entry) => (
              <PlatformManagedSettingRow
                key={entry.key}
                entry={entry}
                maxRuntimeMode={maxRuntimeMode}
                saving={saving}
                onUpdateValue={onUpdateValue}
                onUpdateLocked={onUpdateLocked}
                onRemove={onRemove}
              />
            ))
          )}
          {paginate && totalPages > 1 ? (
            <div className="flex items-center justify-end gap-2 pt-1">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={safePage <= 0}
                onClick={() => setPage(Math.max(0, safePage - 1))}
              >
                <ChevronLeftIcon data-icon="inline-start" />
                {t("common:table.prev")}
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={safePage >= totalPages - 1}
                onClick={() => setPage(Math.min(totalPages - 1, safePage + 1))}
              >
                {t("common:table.next")}
                <ChevronRightIcon data-icon="inline-end" />
              </Button>
            </div>
          ) : null}
        </div>
      )}
    </AdvancedSection>
  );
});

type PlatformT3PolicyFormProps = {
  policy: PlatformT3Policy;
};

export function PlatformT3PolicyForm({ policy }: PlatformT3PolicyFormProps) {
  const { t } = useTranslation(["platform", "common", "agents"]);
  const [syncedPolicy, setSyncedPolicy] = useState(policy);
  const [baselineEntries, setBaselineEntries] = useState<ManagedSettingDraft[]>(() =>
    serializeManagedSettings(policy.managed_settings ?? {}, policy.max_runtime_mode_ceiling),
  );
  const [baselineEntryMap, setBaselineEntryMap] = useState<Map<string, BaselineEntry>>(() =>
    buildBaselineEntryMap(policy.managed_settings),
  );
  const [organization, setOrganization] = useState(policy.organization);
  const [supportUrl, setSupportUrl] = useState(policy.support_url);
  const [maxRuntimeMode, setMaxRuntimeMode] = useState<T3RuntimeMode>(
    policy.max_runtime_mode_ceiling,
  );
  const [allowedClients, setAllowedClients] = useState<T3PolicyClient[]>(policy.allowed_clients);
  const [allowWebhookTasks, setAllowWebhookTasks] = useState(policy.allow_webhook_tasks);
  const [allowPreviewTunnel, setAllowPreviewTunnel] = useState(policy.allow_preview_tunnel);
  const [allowWorktreeLayoutCommands, setAllowWorktreeLayoutCommands] = useState(
    policy.allow_worktree_layout_commands,
  );
  const [allowLinkedEnvironments, setAllowLinkedEnvironments] = useState(
    policy.allow_linked_environments,
  );
  const [entries, setEntries] = useState<ManagedSettingDraft[]>(() => baselineEntries);

  if (policy !== syncedPolicy) {
    const nextEntries = serializeManagedSettings(
      policy.managed_settings ?? {},
      policy.max_runtime_mode_ceiling,
    );
    setSyncedPolicy(policy);
    setBaselineEntries(nextEntries);
    setBaselineEntryMap(buildBaselineEntryMap(policy.managed_settings));
    setOrganization(policy.organization);
    setSupportUrl(policy.support_url);
    setMaxRuntimeMode(policy.max_runtime_mode_ceiling);
    setAllowedClients(policy.allowed_clients);
    setAllowWebhookTasks(policy.allow_webhook_tasks);
    setAllowPreviewTunnel(policy.allow_preview_tunnel);
    setAllowWorktreeLayoutCommands(policy.allow_worktree_layout_commands);
    setAllowLinkedEnvironments(policy.allow_linked_environments);
    setEntries(nextEntries);
  }

  const allowedKeys = policy.allowed_setting_keys ?? [];
  const supportUrlValid = isValidSupportUrl(supportUrl);
  const clientsValid = allowedClients.includes("local-browser");
  const entriesValid = entries.every((entry) => entry.parsed.ok);

  const trimmedOrg = organization.trim();
  const trimmedSupportUrl = trimSupportUrl(supportUrl);
  const dirty =
    trimmedOrg !== policy.organization ||
    trimmedSupportUrl !== policy.support_url ||
    maxRuntimeMode !== policy.max_runtime_mode_ceiling ||
    !sameSet(allowedClients, policy.allowed_clients) ||
    allowWebhookTasks !== policy.allow_webhook_tasks ||
    allowPreviewTunnel !== policy.allow_preview_tunnel ||
    allowWorktreeLayoutCommands !== policy.allow_worktree_layout_commands ||
    allowLinkedEnvironments !== policy.allow_linked_environments ||
    !entriesValid ||
    managedEntriesDirty(entries, baselineEntryMap);

  const canSave = dirty && trimmedOrg.length > 0 && supportUrlValid && clientsValid && entriesValid;
  const conflicts = policy.conflicts ?? [];

  const save = useApiMutation({
    mutationFn: () => {
      const managedSettingsPayload: Record<string, T3ManagedSettingRule> = {};
      for (const entry of entries) {
        if (entry.parsed.ok) {
          managedSettingsPayload[entry.key] = {
            value: entry.parsed.value,
            locked: entry.locked,
          };
        }
      }
      return api.platform.updateT3Policy({
        body: {
          organization: trimmedOrg,
          support_url: trimmedSupportUrl,
          max_runtime_mode_ceiling: maxRuntimeMode,
          allowed_clients: POLICY_CLIENTS.filter((c) => allowedClients.includes(c)),
          allow_webhook_tasks: allowWebhookTasks,
          allow_preview_tunnel: allowPreviewTunnel,
          allow_worktree_layout_commands: allowWorktreeLayoutCommands,
          allow_linked_environments: allowLinkedEnvironments,
          managed_settings: managedSettingsPayload,
        },
      });
    },
    invalidate: [platformKeys.t3Policy()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) =>
          queryKey[2] === "t3-policy" ||
          (queryKey[2] === "instances" && queryKey[3] === "detail" && queryKey.length === 5),
      },
    ],
    success: t("platform:t3Policy.saved"),
    toastError: false,
  });

  const handleCeilingChange = (nextCeiling: T3RuntimeMode) => {
    setMaxRuntimeMode(nextCeiling);
    const allowed = allowedRuntimeModesForCeiling(nextCeiling);
    setEntries((prev) =>
      prev.map((entry) => {
        if (entry.key !== "defaultRuntimeMode") return entry;
        const parsed = parseT3ManagedSettingDraft(entry.key, entry.valueText);
        if (parsed.ok && typeof parsed.value === "string" && !allowed.includes(parsed.value)) {
          return makeManagedDraft(
            entry.key,
            JSON.stringify(nextCeiling),
            entry.locked,
            nextCeiling,
          );
        }
        return makeManagedDraft(entry.key, entry.valueText, entry.locked, nextCeiling);
      }),
    );
  };

  const toggleClient = (client: T3PolicyClient, checked: boolean) => {
    if (client === "local-browser" && !checked && allowedClients.includes("local-browser")) {
      return;
    }
    setAllowedClients((prev) =>
      checked
        ? prev.includes(client)
          ? prev
          : [...prev, client]
        : prev.filter((item) => item !== client),
    );
  };

  const handleAddKey = (key: string, mode: T3RuntimeMode) => {
    const valueText = defaultT3ManagedSettingText(key, mode);
    setEntries((prev) => [...prev, makeManagedDraft(key, valueText, false, mode)]);
  };

  const handleUpdateValue = (key: string, nextVal: string, mode: T3RuntimeMode) => {
    setEntries((prev) =>
      prev.map((item) =>
        item.key === key ? makeManagedDraft(item.key, nextVal, item.locked, mode) : item,
      ),
    );
  };

  const handleUpdateLocked = (key: string, locked: boolean) => {
    setEntries((prev) => prev.map((item) => (item.key === key ? { ...item, locked } : item)));
  };

  const handleRemoveEntry = (key: string) => {
    setEntries((prev) => prev.filter((item) => item.key !== key));
  };

  const handleReset = () => {
    setOrganization(policy.organization);
    setSupportUrl(policy.support_url);
    setMaxRuntimeMode(policy.max_runtime_mode_ceiling);
    setAllowedClients(policy.allowed_clients);
    setAllowWebhookTasks(policy.allow_webhook_tasks);
    setAllowPreviewTunnel(policy.allow_preview_tunnel);
    setAllowWorktreeLayoutCommands(policy.allow_worktree_layout_commands);
    setAllowLinkedEnvironments(policy.allow_linked_environments);
    setEntries(baselineEntries);
    save.reset();
  };

  return (
    <SettingsCardForm
      canSave={canSave}
      canReset={dirty}
      saving={save.isPending}
      error={save.error}
      onSave={() => save.mutate()}
      onReset={handleReset}
    >
      <p className="text-xs text-muted-foreground">{t("platform:t3Policy.description")}</p>
      {conflicts.length > 0 || policy.runnable === false || !clientsValid ? (
        <Alert variant="destructive" data-testid="platform-t3-policy-conflicts" aria-live="polite">
          <AlertTitle>{t("platform:t3Policy.conflicts.title")}</AlertTitle>
          <AlertDescription>
            <p>
              {!clientsValid
                ? t("platform:t3Policy.allowedClientsInvalid")
                : t("platform:t3Policy.conflicts.description")}
            </p>
            <ul className="mt-2 list-disc pl-5">
              {conflicts.map((conflict: T3PolicyConflict) => (
                <li key={`${conflict.field}:${conflict.key ?? ""}:${conflict.reason}`}>
                  <span className="font-mono">{conflict.field}</span>
                  {conflict.key ? " (" + conflict.key + ")" : ""}:{" "}
                  {t(("agents:t3Policy.reasons." + conflict.reason) as never, {
                    defaultValue: conflict.reason,
                  })}
                </li>
              ))}
            </ul>
            {!clientsValid ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={save.isPending}
                onClick={() => toggleClient("local-browser", true)}
              >
                {t("platform:t3Policy.conflicts.repair")}
              </Button>
            ) : null}
          </AlertDescription>
        </Alert>
      ) : null}
      <FieldGroup>
        <Field>
          <FieldLabel>{t("platform:t3Policy.maxRuntimeModeCeiling")}</FieldLabel>
          <OptionSelect
            label={t("platform:t3Policy.maxRuntimeModeCeiling")}
            className="w-full sm:w-80"
            disabled={save.isPending}
            value={maxRuntimeMode}
            options={RUNTIME_MODES.map((mode) => ({
              value: mode,
              label: t(`platform:t3Policy.runtimeModes.${mode}`),
            }))}
            onChange={(value) => handleCeilingChange(value as T3RuntimeMode)}
          />
          <FieldDescription>{t("platform:t3Policy.maxRuntimeModeCeilingHelp")}</FieldDescription>
        </Field>

        <FieldSet>
          <FieldLegend variant="label">{t("platform:t3Policy.allowedClients")}</FieldLegend>
          <FieldDescription>{t("platform:t3Policy.allowedClientsHelp")}</FieldDescription>
          <div className="flex flex-wrap gap-4">
            {POLICY_CLIENTS.map((client) => {
              const id = `platform-t3-client-${client}`;
              const checked = allowedClients.includes(client);
              const lockedRequired = client === "local-browser" && checked;
              return (
                <Field key={client} orientation="horizontal" className="w-fit">
                  <Checkbox
                    id={id}
                    disabled={save.isPending || lockedRequired}
                    checked={checked}
                    aria-invalid={!clientsValid}
                    aria-describedby={!clientsValid ? "platform-client-error" : undefined}
                    onCheckedChange={(value) => toggleClient(client, value === true)}
                  />
                  <FieldLabel htmlFor={id} className="flex items-center gap-1.5">
                    <span>{t(`platform:t3Policy.clients.${client}`)}</span>
                    {lockedRequired ? (
                      <Badge variant="secondary" className="text-xs font-normal">
                        {t("platform:requiredBadge")}
                      </Badge>
                    ) : null}
                  </FieldLabel>
                </Field>
              );
            })}
          </div>
          {!clientsValid ? (
            <FieldError id="platform-client-error">
              {t("platform:t3Policy.allowedClientsInvalid")}
            </FieldError>
          ) : null}
        </FieldSet>

        <div className="flex flex-col gap-3 border-t pt-4">
          <span className="text-xs font-medium text-foreground">
            {t("platform:t3Policy.features.title")}
          </span>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field orientation="horizontal">
              <Switch
                id="platform-t3-webhook-tasks"
                disabled={save.isPending}
                checked={allowWebhookTasks}
                onCheckedChange={setAllowWebhookTasks}
              />
              <FieldContent>
                <FieldLabel htmlFor="platform-t3-webhook-tasks">
                  {t("platform:t3Policy.features.allowWebhookTasks")}
                </FieldLabel>
                <FieldDescription>
                  {t("platform:t3Policy.features.allowWebhookTasksHelp")}
                </FieldDescription>
              </FieldContent>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="platform-t3-preview-tunnel"
                disabled={save.isPending}
                checked={allowPreviewTunnel}
                onCheckedChange={setAllowPreviewTunnel}
              />
              <FieldContent>
                <FieldLabel htmlFor="platform-t3-preview-tunnel">
                  {t("platform:t3Policy.features.allowPreviewTunnel")}
                </FieldLabel>
                <FieldDescription>
                  {t("platform:t3Policy.features.allowPreviewTunnelHelp")}
                </FieldDescription>
              </FieldContent>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="platform-t3-worktree-layout"
                disabled={save.isPending}
                checked={allowWorktreeLayoutCommands}
                onCheckedChange={setAllowWorktreeLayoutCommands}
              />
              <FieldContent>
                <FieldLabel htmlFor="platform-t3-worktree-layout">
                  {t("platform:t3Policy.features.allowWorktreeLayoutCommands")}
                </FieldLabel>
                <FieldDescription>
                  {t("platform:t3Policy.features.allowWorktreeLayoutCommandsHelp")}
                </FieldDescription>
              </FieldContent>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="platform-t3-linked-envs"
                disabled={save.isPending}
                checked={allowLinkedEnvironments}
                onCheckedChange={setAllowLinkedEnvironments}
              />
              <FieldContent>
                <FieldLabel htmlFor="platform-t3-linked-envs">
                  {t("platform:t3Policy.features.allowLinkedEnvironments")}
                </FieldLabel>
                <FieldDescription>
                  {t("platform:t3Policy.features.allowLinkedEnvironmentsHelp")}
                </FieldDescription>
              </FieldContent>
            </Field>
          </div>
        </div>

        <PlatformManagedSettingsSection
          entries={entries}
          allowedKeys={allowedKeys}
          maxRuntimeMode={maxRuntimeMode}
          entriesValid={entriesValid}
          saving={save.isPending}
          onAddKey={handleAddKey}
          onUpdateValue={handleUpdateValue}
          onUpdateLocked={handleUpdateLocked}
          onRemove={handleRemoveEntry}
        />

        <div className="flex flex-col gap-3 border-t pt-4">
          <div className="flex flex-col gap-0.5">
            <span className="text-xs font-medium text-foreground">
              {t("platform:t3Policy.displaySectionTitle")}
            </span>
            <p className="text-xs text-muted-foreground">
              {t("platform:t3Policy.displaySectionHelp")}
            </p>
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="platform-t3-org">
                {t("platform:t3Policy.organization")}
              </FieldLabel>
              <Input
                id="platform-t3-org"
                maxLength={128}
                required
                aria-invalid={!trimmedOrg}
                disabled={save.isPending}
                value={organization}
                onChange={(e) => setOrganization(e.target.value)}
              />
              <FieldDescription>{t("platform:t3Policy.organizationHelp")}</FieldDescription>
            </Field>
            <Field data-invalid={!supportUrlValid}>
              <FieldLabel htmlFor="platform-t3-support-url">
                {t("platform:t3Policy.supportUrl")}
              </FieldLabel>
              <Input
                id="platform-t3-support-url"
                className="font-mono"
                placeholder={t("platform:t3Policy.supportUrlPlaceholder")}
                aria-invalid={!supportUrlValid}
                aria-describedby={!supportUrlValid ? "platform-url-error" : undefined}
                disabled={save.isPending}
                value={supportUrl}
                onPaste={(event) => handleSupportUrlPaste(event, setSupportUrl)}
                onChange={(e) => setSupportUrl(e.target.value)}
              />
              <FieldDescription>{t("platform:t3Policy.supportUrlHelp")}</FieldDescription>
              {!supportUrlValid ? (
                <FieldError id="platform-url-error">
                  {t("platform:t3Policy.supportUrlInvalid")}
                </FieldError>
              ) : null}
            </Field>
          </div>
        </div>
      </FieldGroup>
    </SettingsCardForm>
  );
}
