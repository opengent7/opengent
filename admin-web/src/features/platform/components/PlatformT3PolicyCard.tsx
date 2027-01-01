import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PlusIcon, Trash2Icon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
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
  trimSupportUrl,
  isValidSupportUrl as validateSupportUrl,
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

type ManagedSettingDraft = {
  key: string;
  valueText: string;
  locked: boolean;
};

export const isValidSupportUrl = validateSupportUrl;

export function parseManagedSettingValue(
  raw: string,
): { ok: true; value: unknown } | { ok: false } {
  const trimmed = raw.trim();
  if (trimmed === "") return { ok: false };
  try {
    return { ok: true, value: JSON.parse(trimmed) };
  } catch {
    return { ok: false };
  }
}

function serializeManagedSettings(
  settings: Record<string, T3ManagedSettingRule>,
): ManagedSettingDraft[] {
  return Object.entries(settings)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, rule]) => ({
      key,
      valueText: rule.value === undefined ? "null" : JSON.stringify(rule.value),
      locked: Boolean(rule.locked),
    }));
}

function canonicalManagedSettings(settings: Record<string, T3ManagedSettingRule>): string {
  const sorted = Object.fromEntries(
    Object.entries(settings)
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([k, v]) => [k, { locked: Boolean(v.locked), value: v.value }]),
  );
  return JSON.stringify(sorted);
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
      {(policy) => <PlatformT3PolicyForm key={JSON.stringify(policy)} policy={policy} />}
    </QuerySettingsCard>
  );
}

type PlatformT3PolicyFormProps = {
  policy: PlatformT3Policy;
};

export function PlatformT3PolicyForm({ policy }: PlatformT3PolicyFormProps) {
  const { t, i18n } = useTranslation(["platform", "common", "agents"]);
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
  const [entries, setEntries] = useState<ManagedSettingDraft[]>(() =>
    serializeManagedSettings(policy.managed_settings ?? {}),
  );
  const [pendingKey, setPendingKey] = useState("");

  const allowedKeys = policy.allowed_setting_keys ?? [];
  const remainingKeys = allowedKeys.filter((k) => !entries.some((e) => e.key === k));
  const selectedAddKey =
    pendingKey && remainingKeys.includes(pendingKey) ? pendingKey : (remainingKeys[0] ?? "");

  const supportUrlValid = isValidSupportUrl(supportUrl);
  const clientsValid = allowedClients.includes("local-browser");

  const parsedEntries = entries.map((entry) => ({
    entry,
    parsed: parseT3ManagedSettingDraft(entry.key, entry.valueText, maxRuntimeMode),
  }));
  const entriesValid = parsedEntries.every((item) => item.parsed.ok);

  const managedSettingsPayload: Record<string, T3ManagedSettingRule> = {};
  for (const item of parsedEntries) {
    if (item.parsed.ok) {
      managedSettingsPayload[item.entry.key] = {
        value: item.parsed.value,
        locked: item.entry.locked,
      };
    }
  }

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
    canonicalManagedSettings(managedSettingsPayload) !==
      canonicalManagedSettings(policy.managed_settings ?? {});

  const canSave = dirty && trimmedOrg.length > 0 && supportUrlValid && clientsValid && entriesValid;
  const conflicts = policy.conflicts ?? [];

  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateT3Policy({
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
      }),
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
          return { ...entry, valueText: JSON.stringify(nextCeiling) };
        }
        return entry;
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

  const addSettingEntry = () => {
    if (!selectedAddKey) return;
    setEntries((prev) => [
      ...prev,
      {
        key: selectedAddKey,
        valueText: defaultT3ManagedSettingText(selectedAddKey, maxRuntimeMode),
        locked: false,
      },
    ]);
    setPendingKey("");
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
    setEntries(serializeManagedSettings(policy.managed_settings ?? {}));
    setPendingKey("");
    save.reset();
  };

  const settingLabel = (key: string) =>
    t(`agents:t3ManagedSettings.keys.${key}.label` as never, { defaultValue: key });

  const settingDescription = (key: string) =>
    i18n.exists(`agents:t3ManagedSettings.keys.${key}.description`)
      ? t(`agents:t3ManagedSettings.keys.${key}.description` as never)
      : undefined;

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
                <li key={JSON.stringify([conflict.field, conflict.key, conflict.reason])}>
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
                disabled={save.isPending}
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
                disabled={!selectedAddKey || save.isPending}
                onClick={addSettingEntry}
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
              {parsedEntries.map(({ entry, parsed }, idx) => {
                const labelText = settingLabel(entry.key);
                const descText = settingDescription(entry.key);
                const errorMessage = !parsed.ok
                  ? parsed.reason === "ceiling"
                    ? t("agents:t3ManagedSettings.exceedsCeiling")
                    : parsed.reason === "value"
                      ? t("agents:t3ManagedSettings.invalidValue")
                      : t("platform:t3Policy.managedSettings.valueInvalid")
                  : null;
                return (
                  <div
                    key={entry.key}
                    className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3 sm:flex-row sm:items-start sm:justify-between"
                  >
                    <div className="flex flex-1 flex-col gap-2">
                      <div className="flex flex-col gap-0.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium text-foreground">{labelText}</span>
                          {labelText !== entry.key ? (
                            <span className="font-mono text-xs text-muted-foreground">
                              {entry.key}
                            </span>
                          ) : null}
                        </div>
                        {descText ? (
                          <span className="text-xs text-muted-foreground">{descText}</span>
                        ) : null}
                      </div>
                      <Field data-invalid={!parsed.ok}>
                        <T3ManagedSettingValueInput
                          id={`platform-t3-setting-${entry.key}`}
                          settingKey={entry.key}
                          valueText={entry.valueText}
                          maxRuntimeMode={maxRuntimeMode}
                          disabled={save.isPending}
                          invalid={!parsed.ok}
                          ariaLabel={labelText}
                          onChangeText={(nextVal) => {
                            setEntries((prev) =>
                              prev.map((item, i) =>
                                i === idx ? { ...item, valueText: nextVal } : item,
                              ),
                            );
                          }}
                        />
                        {errorMessage ? <FieldError>{errorMessage}</FieldError> : null}
                      </Field>
                    </div>
                    <div className="flex items-center gap-3 pt-1 sm:pt-2">
                      <div className="flex items-center gap-2">
                        <Switch
                          id={`platform-t3-setting-locked-${entry.key}`}
                          disabled={save.isPending}
                          checked={entry.locked}
                          onCheckedChange={(checked) => {
                            setEntries((prev) =>
                              prev.map((item, i) =>
                                i === idx ? { ...item, locked: checked } : item,
                              ),
                            );
                          }}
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
                        disabled={save.isPending}
                        aria-label={`${t("platform:t3Policy.managedSettings.remove")} ${entry.key}`}
                        onClick={() => setEntries((prev) => prev.filter((_, i) => i !== idx))}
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
