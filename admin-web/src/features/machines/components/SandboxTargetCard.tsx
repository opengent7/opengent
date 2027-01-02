import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ChevronLeftIcon,
  ChevronRightIcon,
  PencilIcon,
  SearchIcon,
  XIcon,
} from "~/components/icons";
import { maskSecretLast4 } from "~/lib/format";
import { Fragment, useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  egressTranslationQuery,
  hasDriverSchema,
  isBuiltinDriver,
  machineKeys,
  sandboxDriversQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { type EgressMode, EgressModeFields } from "~/features/machines/components/EgressModeEditor";
import {
  type PlatformEntry,
  PlatformEntryField,
} from "~/features/machines/components/PlatformEntryField";
import { PLATFORM_ENTRY_MIGRATIONS } from "~/features/machines/components/PlatformEntryMigrationEditor";
import { SandboxConfigEditor } from "~/features/machines/components/SandboxConfigEditor";
import {
  SandboxCheckResult,
  SandboxCredentialForm,
} from "~/features/machines/components/SandboxCredentialForm";
import { supportsSessionCap } from "~/features/machines/components/SandboxTargetFields";
import {
  DriverNotOfferedAlert,
  evaluateSandboxSettings,
  initialSandboxSettingsDraft,
  type SandboxSettingsDraft,
  SandboxStaleRevisionAlert,
  SandboxTargetSettingsFields,
} from "~/features/machines/components/SandboxTargetSettingsEditor";
import {
  enabledSandboxCapabilities,
  formatLimits,
  hasLimits,
  isStaleSandboxRevision,
  sandboxDriverDisplayName,
  sandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type SandboxConfig = NonNullable<Target["sandbox"]>;
type Migration = components["schemas"]["SandboxPlatformEntryMigration"];

type SandboxTargetCardProps = { tenant: string; target: Target };

export function SandboxTargetCard({ tenant, target }: SandboxTargetCardProps) {
  const { t, i18n } = useTranslation(["machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [editing, setEditing] = useState(false);
  const [replacing, setReplacing] = useState(false);
  const driversQuery = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: Boolean(target.sandbox),
    retry: false,
  });
  const sb = target.sandbox;
  const verify = useApiMutation({
    mutationFn: () =>
      api.targets.verifySandboxCredential({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { target: target.id },
      }),
    invalidate: [machineKeys.target(tenant, target.id), machineKeys.targetLists(tenant)],
    success: t("machines:sandbox.verified"),
  });
  if (!sb) return null;
  const revision = sandboxRevision(sb);
  const legacy =
    isBuiltinDriver(sb.driver) &&
    !sb.configuration_schema &&
    sb.configuration_revision === undefined;
  const readOnly =
    !legacy &&
    (!hasDriverSchema(sb.configuration_schema) ||
      !Number.isSafeInteger(sb.configuration_revision) ||
      (sb.configuration_revision ?? -1) < 0 ||
      (!isBuiltinDriver(sb.driver) && !target.extension_sandbox));
  const missing = sb.key_last4 === "";
  const driverName = sandboxDriverDisplayName(sb.driver, driversQuery.data?.items, (key) =>
    i18n.exists(`machines:sandbox.drivers.${key}`)
      ? t(`machines:sandbox.drivers.${key}` as never)
      : undefined,
  );
  const capabilityFlags = enabledSandboxCapabilities(sb.capabilities);
  const customImageHelp =
    sb.settings.custom_images === false
      ? t("machines:targetSettings.customImagesDisabled")
      : sb.capabilities.custom_image
        ? i18n.exists(`machines:sandbox.customImageHelp.${sb.driver}`)
          ? t(`machines:sandbox.customImageHelp.${sb.driver}` as never)
          : t("machines:sandbox.customImageHelp.supported")
        : i18n.exists(`machines:sandbox.customImageUnsupportedHelp.${sb.driver}`)
          ? t(`machines:sandbox.customImageUnsupportedHelp.${sb.driver}` as never)
          : t("machines:sandbox.customImageHelp.unsupported");
  const behaviorKey = JSON.stringify({
    rev: sb.configuration_revision ?? null,
    settings: sb.settings,
    entry: sb.platform_entry,
    migration: sb.platform_entry_migration,
    egress: sb.egress_mode,
  });

  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("machines:sandbox.title")}</CardTitle>
          {editing || readOnly ? null : (
            <CardAction>
              <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
                <PencilIcon data-icon="inline-start" />
                {t("machines:sandbox.editConfig")}
              </Button>
            </CardAction>
          )}
        </CardHeader>
        <CardContent className="flex flex-col gap-5">
          {editing && !readOnly ? (
            <SandboxConfigEditor tenant={tenant} target={target} onDone={() => setEditing(false)} />
          ) : (
            <dl className="grid grid-cols-[minmax(0,8rem)_minmax(0,1fr)] gap-x-4 gap-y-2 text-xs">
              <dt className="text-muted-foreground">{t("machines:sandbox.driver")}</dt>
              <dd>{driverName}</dd>
              <dt className="text-muted-foreground">{t("machines:sandbox.hosting")}</dt>
              <dd>{t(`machines:sandbox.hostings.${sb.hosting}`)}</dd>
              <dt className="text-muted-foreground">{t("machines:sandbox.endpoint")}</dt>
              <dd className="font-mono break-all">{sb.endpoint}</dd>
              {sb.sandbox_url ? (
                <>
                  <dt className="text-muted-foreground">{t("machines:sandbox.sandboxUrl")}</dt>
                  <dd className="font-mono break-all">{sb.sandbox_url}</dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">{t("machines:sandbox.platformEntry")}</dt>
              <dd>{t(`machines:sandbox.platformEntries.${sb.platform_entry}`)}</dd>
              {sb.egress_policy === "cluster" ||
              (sb.configuration_schema?.allows_cluster_egress ?? sb.driver === "opensandbox") ? (
                <>
                  <dt className="text-muted-foreground">{t("machines:sandbox.egressPolicy")}</dt>
                  <dd>{t(`machines:sandbox.egressPolicies.${sb.egress_policy}`)}</dd>
                </>
              ) : (
                <>
                  <dt className="text-muted-foreground">
                    {t("machines:sandbox.egressMode.label")}
                  </dt>
                  <dd>{t(`machines:sandbox.egressMode.modes.${sb.egress_mode}`)}</dd>
                </>
              )}
              {(["team_id", "project_id", "region"] as const).map((k) =>
                sb.options[k] ? (
                  <Fragment key={k}>
                    <dt className="text-muted-foreground">{t(`machines:sandbox.options.${k}`)}</dt>
                    <dd className="font-mono break-all">{sb.options[k]}</dd>
                  </Fragment>
                ) : null,
              )}
              {sb.configuration_schema?.option_specs
                ?.filter((spec) => spec.storage === "extra_options")
                .map((spec) => (
                  <Fragment key={spec.key}>
                    <dt className="text-muted-foreground break-words">{spec.label || spec.key}</dt>
                    <dd className="font-mono break-all">{sb.extra_options?.[spec.key] || "—"}</dd>
                  </Fragment>
                ))}
              <dt className="text-muted-foreground">{t("machines:sandbox.hibernate")}</dt>
              <dd className="flex flex-col gap-1">
                <span>{t(`machines:sandbox.hibernates.${sb.capabilities.hibernate}`)}</span>
                {sb.capabilities.hibernate === "stop" ? (
                  <span className="text-muted-foreground">
                    {t("machines:sandbox.hibernateStopHelp")}
                  </span>
                ) : null}
              </dd>
              <dt className="text-muted-foreground">{t("machines:sandbox.persistence")}</dt>
              <dd>{t(`machines:sandbox.persistences.${sb.capabilities.persistence}`)}</dd>
              {sb.capabilities.max_run_seconds > 0 ||
              (sb.configuration_schema?.supports_session_cap ?? supportsSessionCap(sb.driver)) ? (
                <>
                  <dt className="text-muted-foreground">{t("machines:sandbox.maxRun")}</dt>
                  <dd className="tabular-nums">
                    {sb.capabilities.max_run_seconds > 0
                      ? t("machines:sandbox.maxRunValue", {
                          hours: Math.round((sb.capabilities.max_run_seconds / 3600) * 10) / 10,
                        })
                      : t("machines:sandbox.maxRunNone")}
                  </dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">{t("machines:sandbox.limits")}</dt>
              <dd className="tabular-nums">
                {hasLimits(sb.limits) ? formatLimits(sb.limits) : t("machines:sandbox.noLimits")}
              </dd>
              <dt className="text-muted-foreground">{t("machines:sandbox.capabilities.label")}</dt>
              <dd className="flex flex-wrap gap-1">
                {capabilityFlags.length > 0 ? (
                  capabilityFlags.map((flag) => (
                    <Badge key={flag} variant="secondary">
                      {t(`machines:sandbox.capabilities.${flag}`)}
                    </Badge>
                  ))
                ) : (
                  <span className="text-muted-foreground">
                    {t("machines:sandbox.capabilities.none")}
                  </span>
                )}
              </dd>
              <dt className="text-muted-foreground">{t("machines:sandbox.customImage")}</dt>
              <dd className="flex flex-col gap-1">
                <span>
                  {t(
                    `machines:sandbox.customImages.${sb.capabilities.custom_image ? "supported" : "unsupported"}`,
                  )}
                </span>
                <span className="text-muted-foreground">{customImageHelp}</span>
              </dd>
              {sb.hosting === "saas" ? (
                <>
                  <dt className="text-muted-foreground">{t("machines:sandbox.region")}</dt>
                  <dd>{sb.region}</dd>
                  <dt className="text-muted-foreground">{t("machines:sandbox.dataProcessor")}</dt>
                  <dd>{sb.data_processor}</dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">{t("machines:sandbox.concurrency")}</dt>
              <dd className="tabular-nums">
                {t("machines:sandbox.concurrencyValue", {
                  running: sb.running_instances,
                  max: sb.max_concurrency,
                })}
              </dd>
              {missing ? null : (
                <>
                  <dt className="text-muted-foreground">{t("machines:sandbox.apiKey")}</dt>
                  <dd className="font-mono text-muted-foreground">
                    {maskSecretLast4(sb.key_last4)}
                  </dd>
                </>
              )}
              {sb.check ? (
                <>
                  <dt className="text-muted-foreground">{t("machines:k8sApi.checkedAt")}</dt>
                  <dd className="tabular-nums">{formatDateTime(sb.check.checked_at)}</dd>
                </>
              ) : null}
            </dl>
          )}
          {readOnly ? (
            <p role="alert">{t("machines:sandbox.unsupported")}</p>
          ) : sb.driver_offered ? null : (
            <DriverNotOfferedAlert driver={driverName} />
          )}
          {sb.templates?.length ? <SandboxTemplates templates={sb.templates} /> : null}
          {readOnly && sb.check ? <SandboxCheckResult check={sb.check} /> : null}
          {!readOnly ? (
            <div className="flex flex-col gap-3 border-t pt-4">
              {missing || replacing ? (
                <SandboxCredentialForm
                  tenant={tenant}
                  revision={revision}
                  targetId={target.id}
                  onSaved={() => setReplacing(false)}
                  onCancel={missing ? undefined : () => setReplacing(false)}
                />
              ) : (
                <>
                  {sb.check ? <SandboxCheckResult check={sb.check} /> : null}
                  <div className="flex gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={verify.isPending}
                      onClick={() => verify.mutate()}
                    >
                      {verify.isPending ? <Spinner data-icon="inline-start" /> : null}
                      {t("machines:sandbox.verify")}
                    </Button>
                    <Button variant="ghost" size="sm" onClick={() => setReplacing(true)}>
                      {t("machines:sandbox.replace")}
                    </Button>
                  </div>
                </>
              )}
            </div>
          ) : null}
        </CardContent>
      </Card>
      {!readOnly ? (
        <SandboxBehaviorAndEntryForm
          key={behaviorKey}
          tenant={tenant}
          targetId={target.id}
          revision={revision}
          sb={sb}
        />
      ) : null}
    </div>
  );
}

function SandboxBehaviorAndEntryForm({
  tenant,
  targetId,
  revision,
  sb,
}: {
  tenant: string;
  targetId: string;
  revision?: SandboxRevision;
  sb: SandboxConfig;
}) {
  const { t } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();

  const driverCustomImage = sb.capabilities.custom_image || sb.settings.custom_images === false;
  const [settingsDraft, setSettingsDraft] = useState<SandboxSettingsDraft>(() =>
    initialSandboxSettingsDraft(sb.settings),
  );
  const [entry, setEntry] = useState<PlatformEntry>(sb.platform_entry);
  const [migration, setMigration] = useState<Migration>(sb.platform_entry_migration);
  const [egressMode, setEgressMode] = useState<EgressMode>(sb.egress_mode);
  const [egressAck, setEgressAck] = useState(false);

  const showMigration =
    sb.relay_available && (sb.platform_entry_editable || sb.instances_on_other_entry > 0);
  const showEgress =
    sb.egress_modes.includes("platform") || sb.egress_mode === "platform" || sb.egress_pending > 0;

  const settingsState = evaluateSandboxSettings({
    draft: settingsDraft,
    settings: sb.settings,
    driver: sb.driver,
    schema: sb.configuration_schema,
    driverCustomImage,
  });

  const egressPreview = useQuery({
    ...egressTranslationQuery(tenant, targetId),
    enabled: showEgress && egressMode === "platform",
  });

  const entryChanged = entry !== sb.platform_entry;
  const migrationChanged = showMigration && migration !== sb.platform_entry_migration;
  const egressChanged = showEgress && egressMode !== sb.egress_mode;
  const egressBlocked =
    egressChanged &&
    egressMode === "platform" &&
    (!egressAck || !egressPreview.data || Boolean(egressPreview.data.error));

  const dirty = settingsState.dirty || entryChanged || migrationChanged || egressChanged;
  const canSave = dirty && settingsState.valid && !egressBlocked;

  const save = useApiMutation({
    mutationFn: () => {
      const body: components["schemas"]["UpdateTargetRequest"] = {
        ...revision,
        ...(settingsState.dirty ? { sandbox_settings: settingsState.patch } : {}),
        ...(entryChanged ? { platform_entry: entry } : {}),
        ...(migrationChanged ? { platform_entry_migration: migration } : {}),
        ...(egressChanged
          ? egressMode === "platform"
            ? { egress_mode: egressMode, acknowledge_egress_losses: egressAck }
            : { egress_mode: egressMode }
          : {}),
      };
      return api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body,
      });
    },
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
    success: t("machines:sandbox.behaviorAndEntrySaved"),
    toastError: false,
  });

  const reloadTarget = () => {
    save.reset();
    void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, targetId) });
  };

  return (
    <Card>
      <form
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          if (canSave && !save.isPending && !isStaleSandboxRevision(save.error)) {
            save.mutate();
          }
        }}
      >
        <CardHeader>
          <CardTitle>{t("machines:sandbox.behaviorAndEntryTitle")}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {isStaleSandboxRevision(save.error) ? (
            <SandboxStaleRevisionAlert error={save.error} onReload={reloadTarget} />
          ) : save.error ? (
            <ErrorAlert error={save.error} />
          ) : null}

          <FieldGroup>
            {settingsState.hasAny ? (
              <SandboxTargetSettingsFields
                draft={settingsDraft}
                strictSupported={settingsState.strictSupported}
                driverCustomImage={driverCustomImage}
                snapshotSettings={settingsState.snapshotSettings}
                shapeSupported={settingsState.shapeSupported}
                retentionValid={settingsState.retentionValid}
                expirationValid={settingsState.expirationValid}
                disabled={save.isPending}
                onChange={(patch) => setSettingsDraft((prev) => ({ ...prev, ...patch }))}
              />
            ) : null}

            <div className="flex flex-col gap-2">
              <PlatformEntryField
                value={entry}
                relayAvailable={sb.relay_available}
                relaySelectable={sb.relay_selectable}
                locked={!sb.platform_entry_editable}
                onChange={setEntry}
                disabled={save.isPending}
              />
              {sb.instances_on_other_entry > 0 ? (
                <p className="text-xs text-muted-foreground tabular-nums">
                  {t("machines:sandbox.instancesOnOtherEntry", {
                    count: sb.instances_on_other_entry,
                  })}
                </p>
              ) : null}
            </div>

            {showMigration ? (
              <div className="grid gap-4 sm:grid-cols-2">
                <Field>
                  <FieldLabel>{t("machines:sandbox.platformEntryMigration")}</FieldLabel>
                  <OptionSelect
                    label={t("machines:sandbox.platformEntryMigration")}
                    value={migration}
                    disabled={save.isPending}
                    options={PLATFORM_ENTRY_MIGRATIONS.map((v) => ({
                      value: v,
                      label: t(`machines:sandbox.platformEntryMigrations.${v}`),
                    }))}
                    onChange={(v) => setMigration(v as Migration)}
                  />
                  <FieldDescription>
                    {t(`machines:sandbox.platformEntryMigrationHelp.${migration}`)}
                  </FieldDescription>
                </Field>
              </div>
            ) : null}

            {showEgress ? (
              <EgressModeFields
                targetId={targetId}
                current={sb.egress_mode}
                mode={egressMode}
                modes={sb.egress_modes}
                pending={sb.egress_pending}
                acknowledged={egressAck}
                disabled={save.isPending}
                preview={egressPreview}
                onModeChange={(next) => {
                  setEgressMode(next);
                  setEgressAck(false);
                }}
                onAcknowledgedChange={setEgressAck}
              />
            ) : null}
          </FieldGroup>

          {dirty || !settingsState.valid ? (
            <div className="flex flex-col gap-1">
              {settingsState.dirty ? (
                <p className="text-xs text-muted-foreground">
                  {t(
                    settingsState.snapshotSettings
                      ? "machines:targetSettings.effectWithSnapshots"
                      : "machines:targetSettings.effect",
                  )}
                </p>
              ) : null}
              {entryChanged ? (
                <p className="text-xs text-muted-foreground">
                  {t("machines:sandbox.platformEntryEffect")}
                </p>
              ) : null}
              {egressChanged ? (
                <p className="text-xs text-muted-foreground">
                  {t(`machines:sandbox.egressMode.effect.${egressMode}`)}
                </p>
              ) : null}
            </div>
          ) : null}
        </CardContent>
        {dirty || !settingsState.valid ? (
          <CardFooter className="justify-end gap-2">
            <Button
              type="submit"
              disabled={!canSave || save.isPending || isStaleSandboxRevision(save.error)}
            >
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </CardFooter>
        ) : null}
      </form>
    </Card>
  );
}

type PlatformEntryEditorProps = {
  tenant: string;
  revision?: SandboxRevision;
  targetId: string;
  current: PlatformEntry;
  relayAvailable: boolean;
  relaySelectable: boolean;
  editable: boolean;
  onOtherEntry: number;
};

export function PlatformEntryEditor({
  tenant,
  targetId,
  revision,
  current,
  relayAvailable,
  relaySelectable,
  editable,
  onOtherEntry,
}: PlatformEntryEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();
  const [entry, setEntry] = useState<PlatformEntry>(current);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: { ...revision, platform_entry: entry },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
    success: t("machines:sandbox.platformEntrySaved"),
    toastError: false,
  });
  const reloadTarget = () => {
    save.reset();
    void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, targetId) });
  };
  return (
    <div className="flex flex-col gap-2">
      {isStaleSandboxRevision(save.error) ? (
        <SandboxStaleRevisionAlert error={save.error} onReload={reloadTarget} />
      ) : save.error ? (
        <ErrorAlert error={save.error} />
      ) : null}
      <PlatformEntryField
        value={entry}
        relayAvailable={relayAvailable}
        relaySelectable={relaySelectable}
        locked={!editable}
        onChange={setEntry}
        disabled={save.isPending}
      />
      {onOtherEntry > 0 ? (
        <p className="text-xs text-muted-foreground tabular-nums">
          {t("machines:sandbox.instancesOnOtherEntry", { count: onOtherEntry })}
        </p>
      ) : null}
      {entry !== current ? (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">
            {t("machines:sandbox.platformEntryEffect")}
          </p>
          <div>
            <Button
              size="sm"
              disabled={save.isPending || isStaleSandboxRevision(save.error)}
              onClick={() => save.mutate()}
            >
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

const TEMPLATE_PAGE_SIZE = 20;

type SandboxTemplate = components["schemas"]["SandboxTemplate"];
type IndexedSandboxTemplate = { template: SandboxTemplate; haystack: string };

const sandboxTemplateIndexCache = new WeakMap<
  readonly SandboxTemplate[],
  IndexedSandboxTemplate[]
>();

function getIndexedSandboxTemplates(
  templates: readonly SandboxTemplate[],
): IndexedSandboxTemplate[] {
  const cached = sandboxTemplateIndexCache.get(templates);
  if (cached) return cached;
  const entries = templates.map((template) => ({
    template,
    haystack:
      `${template.name} ${template.image} ${template.status} ${template.error ?? ""}`.toLowerCase(),
  }));
  sandboxTemplateIndexCache.set(templates, entries);
  return entries;
}

type SandboxTemplatesProps = { templates: Array<SandboxTemplate> };

function SandboxTemplates({ templates }: SandboxTemplatesProps) {
  const { t } = useTranslation(["machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const [page, setPage] = useState(0);
  const [prevSearchScope, setPrevSearchScope] = useState("");

  const needle = deferredSearch.trim().toLowerCase();
  const urgentNeedle = searchText.trim().toLowerCase();
  if (prevSearchScope !== urgentNeedle) {
    setPrevSearchScope(urgentNeedle);
    if (page !== 0) setPage(0);
  }

  let filteredTemplates: readonly SandboxTemplate[];
  if (!needle) {
    filteredTemplates = templates;
  } else {
    const indexed = getIndexedSandboxTemplates(templates);
    const matched: SandboxTemplate[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(needle)) matched.push(entry.template);
    }
    filteredTemplates = matched;
  }

  const totalPages = Math.max(1, Math.ceil(filteredTemplates.length / TEMPLATE_PAGE_SIZE));
  const currentPage = Math.min(prevSearchScope === urgentNeedle ? page : 0, totalPages - 1);
  const startIndex = currentPage * TEMPLATE_PAGE_SIZE;
  const visibleTemplates =
    filteredTemplates.length > TEMPLATE_PAGE_SIZE
      ? filteredTemplates.slice(startIndex, startIndex + TEMPLATE_PAGE_SIZE)
      : filteredTemplates;
  const showControls = templates.length > TEMPLATE_PAGE_SIZE || Boolean(searchText);

  return (
    <div className="flex flex-col gap-2">
      <p className="text-xs font-medium">{t("machines:sandbox.templates")}</p>
      {showControls ? (
        <InputGroup className="max-w-sm">
          <InputGroupInput
            placeholder={t("common:search.placeholderGeneric")}
            aria-label={t("common:search.placeholderGeneric")}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
          />
          <InputGroupAddon>
            <SearchIcon />
          </InputGroupAddon>
          {searchText ? (
            <InputGroupAddon align="inline-end">
              <InputGroupButton
                size="icon-xs"
                aria-label={t("common:actions.clear")}
                onClick={() => setSearchText("")}
              >
                <XIcon />
              </InputGroupButton>
            </InputGroupAddon>
          ) : null}
        </InputGroup>
      ) : null}
      {visibleTemplates.length === 0 ? (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed p-3">
          <p className="text-xs text-muted-foreground">{t("common:table.noMatch")}</p>
          {searchText ? (
            <Button type="button" variant="outline" size="sm" onClick={() => setSearchText("")}>
              {t("common:actions.clear")}
            </Button>
          ) : null}
        </div>
      ) : (
        <ul className="flex flex-col divide-y border-y text-xs">
          {visibleTemplates.map((tpl) => (
            <li key={tpl.name} className="flex flex-col gap-1 px-3 py-2">
              <div className="flex items-center justify-between gap-2">
                <span className="font-mono break-all">{tpl.image}</span>
                <StatusBadge kind="template" status={tpl.status} />
              </div>
              <div className="flex justify-between gap-2 text-muted-foreground tabular-nums">
                <span>
                  {tpl.cpu_count === 0 && tpl.memory_mb === 0
                    ? t("machines:sandbox.imageSync")
                    : t("machines:sandbox.templateResources", {
                        cpu: tpl.cpu_count,
                        memory: tpl.memory_mb,
                      })}
                </span>
                <span>{formatDateTime(tpl.updated_at)}</span>
              </div>
              {tpl.error ? (
                <p role="alert" className="break-all whitespace-pre-wrap text-destructive">
                  {tpl.error}
                </p>
              ) : null}
            </li>
          ))}
        </ul>
      )}
      {totalPages > 1 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("common:table.showingOf", {
              shown: visibleTemplates.length,
              total: filteredTemplates.length,
            })}{" "}
            ({currentPage + 1} / {totalPages})
          </span>
          <div className="flex items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={currentPage === 0}
              onClick={() => setPage(currentPage - 1)}
            >
              <ChevronLeftIcon data-icon="inline-start" />
              {t("common:table.prev")}
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={currentPage >= totalPages - 1}
              onClick={() => setPage(currentPage + 1)}
            >
              {t("common:table.next")}
              <ChevronRightIcon data-icon="inline-end" />
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}
