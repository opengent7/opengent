import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { PencilIcon } from "~/components/icons";
import { maskSecretLast4 } from "~/lib/format";
import { Fragment, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { api } from "~/api/client";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { StatusBadge } from "~/components/StatusBadge";
import { Spinner } from "~/components/ui/spinner";
import {
  hasDriverSchema,
  isBuiltinDriver,
  machineKeys,
  sandboxDriversQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { EgressModeEditor } from "~/features/machines/components/EgressModeEditor";
import { PlatformEntryMigrationEditor } from "~/features/machines/components/PlatformEntryMigrationEditor";
import { SandboxConfigEditor } from "~/features/machines/components/SandboxConfigEditor";
import { supportsSessionCap } from "~/features/machines/components/SandboxTargetFields";
import {
  DriverNotOfferedAlert,
  SandboxTargetSettingsEditor,
} from "~/features/machines/components/SandboxTargetSettingsEditor";
import {
  type PlatformEntry,
  PlatformEntryField,
} from "~/features/machines/components/PlatformEntryField";
import {
  SandboxCheckResult,
  SandboxCredentialForm,
} from "~/features/machines/components/SandboxCredentialForm";
import {
  sandboxRevision,
  enabledSandboxCapabilities,
  formatLimits,
  hasLimits,
  sandboxDriverDisplayName,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];

type SandboxTargetCardProps = { tenant: string; target: Target };

export function SandboxTargetCard({ tenant, target }: SandboxTargetCardProps) {
  const { t, i18n } = useTranslation(["machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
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
  return (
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
      <CardContent className="flex flex-col gap-4">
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
                <dt className="text-muted-foreground">{t("machines:sandbox.egressMode.label")}</dt>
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
                <dd className="font-mono text-muted-foreground">{maskSecretLast4(sb.key_last4)}</dd>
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
        {sb.configuration_revision !== undefined ? (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            {t("machines:sandbox.revision", { revision: sb.configuration_revision })}
            <Button
              size="sm"
              variant="outline"
              onClick={() =>
                void queryClient.invalidateQueries({
                  queryKey: machineKeys.target(tenant, target.id),
                })
              }
            >
              {t("machines:sandbox.reload")}
            </Button>
          </div>
        ) : null}
        {sb.templates?.length ? <SandboxTemplates templates={sb.templates} /> : null}
        {readOnly && sb.check ? <SandboxCheckResult check={sb.check} /> : null}
        {!readOnly ? (
          <>
            <SandboxTargetSettingsEditor
              key={`settings:${JSON.stringify(sb.settings)}`}
              tenant={tenant}
              revision={revision}
              targetId={target.id}
              schema={sb.configuration_schema}
              driver={sb.driver}
              settings={sb.settings}
              driverCustomImage={
                sb.capabilities.custom_image || sb.settings.custom_images === false
              }
            />
            <PlatformEntryEditor
              key={sb.platform_entry}
              tenant={tenant}
              revision={revision}
              targetId={target.id}
              current={sb.platform_entry}
              relayAvailable={sb.relay_available}
              relaySelectable={sb.relay_selectable}
              editable={sb.platform_entry_editable}
              onOtherEntry={sb.instances_on_other_entry}
            />
            {sb.relay_available &&
            (sb.platform_entry_editable || sb.instances_on_other_entry > 0) ? (
              <PlatformEntryMigrationEditor
                key={`migration:${sb.platform_entry_migration}`}
                tenant={tenant}
                revision={revision}
                targetId={target.id}
                current={sb.platform_entry_migration}
              />
            ) : null}
            {sb.egress_modes.includes("platform") ||
            sb.egress_mode === "platform" ||
            sb.egress_pending > 0 ? (
              <EgressModeEditor
                key={sb.egress_mode}
                tenant={tenant}
                revision={revision}
                targetId={target.id}
                current={sb.egress_mode}
                modes={sb.egress_modes}
                pending={sb.egress_pending}
              />
            ) : null}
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
          </>
        ) : null}
      </CardContent>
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
  return (
    <div className="flex flex-col gap-2">
      {save.error ? (
        <ErrorAlert
          error={save.error}
          message={isStaleSandboxRevision(save.error) ? t("machines:sandbox.stale") : undefined}
        />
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

type SandboxTemplatesProps = { templates: Array<components["schemas"]["SandboxTemplate"]> };

function SandboxTemplates({ templates }: SandboxTemplatesProps) {
  const { t } = useTranslation("machines");
  const { formatDateTime } = useTimeZoneFormats();
  return (
    <div className="flex flex-col gap-2">
      <p className="text-xs font-medium">{t("sandbox.templates")}</p>
      <ul className="flex flex-col divide-y border-y text-xs">
        {templates.map((tpl) => (
          <li key={tpl.name} className="flex flex-col gap-1 px-3 py-2">
            <div className="flex items-center justify-between gap-2">
              <span className="font-mono break-all">{tpl.image}</span>
              <StatusBadge kind="template" status={tpl.status} />
            </div>
            <div className="flex justify-between gap-2 text-muted-foreground tabular-nums">
              <span>
                {tpl.cpu_count === 0 && tpl.memory_mb === 0
                  ? t("sandbox.imageSync")
                  : t("sandbox.templateResources", { cpu: tpl.cpu_count, memory: tpl.memory_mb })}
              </span>
              <span>{formatDateTime(tpl.updated_at)}</span>
            </div>
            {tpl.error ? (
              <p role="alert" className="break-all text-destructive">
                {tpl.error}
              </p>
            ) : null}
          </li>
        ))}
      </ul>
    </div>
  );
}
