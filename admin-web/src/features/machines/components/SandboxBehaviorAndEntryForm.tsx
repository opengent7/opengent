import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { egressTranslationQuery, machineKeys, tenantHeaders } from "~/features/machines/api";
import type { EgressMode } from "~/features/machines/components/EgressModeEditor";
import {
  type PlatformEntry,
  PlatformEntryField,
} from "~/features/machines/components/PlatformEntryField";
import { PLATFORM_ENTRY_MIGRATIONS } from "~/features/machines/components/PlatformEntryMigrationEditor";
import { SandboxStaleRevisionAlert } from "~/features/machines/components/SandboxAlerts";
import {
  evaluateSandboxSettings,
  initialSandboxSettingsDraft,
  type SandboxSettingsDraft,
  SandboxTargetSettingsFields,
} from "~/features/machines/components/SandboxTargetSettingsEditor";
import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";

type Target = components["schemas"]["Target"];
type SandboxConfig = NonNullable<Target["sandbox"]>;
type Migration = components["schemas"]["SandboxPlatformEntryMigration"];

const loadEgressModeFields = () =>
  import("~/features/machines/components/EgressModeEditor").then((m) => ({
    default: m.EgressModeFields,
  }));

type SandboxBehaviorAndEntryFormProps = {
  tenant: string;
  targetId: string;
  revision?: SandboxRevision;
  sb: SandboxConfig;
};

export function SandboxBehaviorAndEntryForm({
  tenant,
  targetId,
  revision,
  sb,
}: SandboxBehaviorAndEntryFormProps) {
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
              <LazyPanelBoundary
                load={loadEgressModeFields}
                fallback={<Skeleton className="h-24 w-full" />}
                componentProps={{
                  targetId,
                  current: sb.egress_mode,
                  mode: egressMode,
                  modes: sb.egress_modes,
                  pending: sb.egress_pending,
                  acknowledged: egressAck,
                  disabled: save.isPending,
                  preview: egressPreview,
                  onModeChange: (next) => {
                    setEgressMode(next);
                    setEgressAck(false);
                  },
                  onAcknowledgedChange: setEgressAck,
                }}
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
