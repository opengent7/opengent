import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorRequestId } from "~/api/errors";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxTargetSettings"];
type ResourceShape = NonNullable<Settings["resource_shape"]>;

export const RESOURCE_SHAPES = ["round_up", "reject"] as const satisfies readonly ResourceShape[];

export const STRICT_CHECK_REASONS = [
  "daytona_network_tier_unknown",
  "daytona_registry_permission",
  "vercel_plan_unknown",
] as const;

function supportsStrictChecks(driver: string): boolean {
  return STRICT_CHECK_REASONS.some((reason) => reason.startsWith(`${driver}_`));
}

function hasSnapshotSettings(settings: Settings): boolean {
  return (
    settings.snapshot_retention !== undefined ||
    settings.snapshot_expiration_days !== undefined ||
    settings.resource_shape !== undefined
  );
}

export function strictCheckReason(
  error: string | undefined,
): (typeof STRICT_CHECK_REASONS)[number] | null {
  if (!error) return null;
  return STRICT_CHECK_REASONS.find((r) => error.startsWith(`${r}:`)) ?? null;
}

function intInRange(v: string, lo: number, hi: number): boolean {
  if (!/^\d+$/.test(v)) return false;
  const n = Number(v);
  return n >= lo && n <= hi;
}

export type SandboxSettingsDraft = {
  strict: boolean;
  customImages: boolean;
  retention: string;
  expiration: string;
  shape: ResourceShape;
};

export function initialSandboxSettingsDraft(settings: Settings): SandboxSettingsDraft {
  return {
    strict: settings.strict_account_checks ?? false,
    customImages: settings.custom_images ?? true,
    retention: String(settings.snapshot_retention ?? 1),
    expiration: String(settings.snapshot_expiration_days ?? 0),
    shape: settings.resource_shape ?? "round_up",
  };
}

export function evaluateSandboxSettings(input: {
  draft: SandboxSettingsDraft;
  settings: Settings;
  driver: string;
  schema?: components["schemas"]["SandboxConfigurationSchema"];
  driverCustomImage: boolean;
}) {
  const { draft, settings, driver, schema, driverCustomImage } = input;
  const strictSupported = supportsStrictChecks(driver);
  const snapshotSettings = schema?.supports_snapshot_settings ?? hasSnapshotSettings(settings);
  const shapeSupported = schema?.supports_resource_shape ?? snapshotSettings;
  const hasAny = strictSupported || driverCustomImage || snapshotSettings || shapeSupported;
  const retentionValid = !snapshotSettings || intInRange(draft.retention, 1, 10);
  const expirationValid = !snapshotSettings || intInRange(draft.expiration, 0, 365);
  const patch: Settings = {};
  if (strictSupported && draft.strict !== (settings.strict_account_checks ?? false)) {
    patch.strict_account_checks = draft.strict;
  }
  if (driverCustomImage && draft.customImages !== (settings.custom_images ?? true)) {
    patch.custom_images = draft.customImages;
  }
  if (snapshotSettings) {
    if (retentionValid && Number(draft.retention) !== (settings.snapshot_retention ?? 1)) {
      patch.snapshot_retention = Number(draft.retention);
    }
    if (expirationValid && Number(draft.expiration) !== (settings.snapshot_expiration_days ?? 0)) {
      patch.snapshot_expiration_days = Number(draft.expiration);
    }
  }
  if (shapeSupported && draft.shape !== (settings.resource_shape ?? "round_up")) {
    patch.resource_shape = draft.shape;
  }
  const dirty = Object.keys(patch).length > 0;
  return {
    strictSupported,
    snapshotSettings,
    shapeSupported,
    hasAny,
    retentionValid,
    expirationValid,
    valid: retentionValid && expirationValid,
    patch,
    dirty,
  };
}

export function SandboxStaleRevisionAlert({
  error,
  onReload,
}: {
  error: unknown;
  onReload: () => void;
}) {
  const { t } = useTranslation(["machines", "common"]);
  const requestId = errorRequestId(error);
  return (
    <Alert variant="destructive" data-api-error="">
      <CircleAlertIcon />
      <AlertDescription>
        <p>{t("machines:sandbox.stale")}</p>
        {requestId ? (
          <div className="flex items-center gap-1">
            <p className="font-mono text-xs">{t("common:errors.requestId", { id: requestId })}</p>
            <CopyButton value={requestId} label={requestId} />
          </div>
        ) : null}
        <div className="pt-1">
          <Button type="button" variant="outline" size="xs" onClick={onReload}>
            {t("machines:sandbox.reload")}
          </Button>
        </div>
      </AlertDescription>
    </Alert>
  );
}

type SandboxTargetSettingsFieldsProps = {
  draft: SandboxSettingsDraft;
  strictSupported: boolean;
  driverCustomImage: boolean;
  snapshotSettings: boolean;
  shapeSupported: boolean;
  retentionValid: boolean;
  expirationValid: boolean;
  disabled?: boolean;
  onChange: (patch: Partial<SandboxSettingsDraft>) => void;
};

export function SandboxTargetSettingsFields({
  draft,
  strictSupported,
  driverCustomImage,
  snapshotSettings,
  shapeSupported,
  retentionValid,
  expirationValid,
  disabled = false,
  onChange,
}: SandboxTargetSettingsFieldsProps) {
  const { t } = useTranslation("machines");
  return (
    <>
      {strictSupported ? (
        <Field orientation="horizontal">
          <Switch
            id="sandbox-strict-checks"
            checked={draft.strict}
            disabled={disabled}
            onCheckedChange={(strict) => onChange({ strict })}
          />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-strict-checks">
              {t("targetSettings.strictAccountChecks")}
            </FieldLabel>
            <HelpTip
              content={t(`targetSettings.strictAccountChecksHelp.${draft.strict ? "on" : "off"}`)}
            />
          </div>
        </Field>
      ) : null}
      {driverCustomImage ? (
        <Field orientation="horizontal">
          <Switch
            id="sandbox-custom-images"
            checked={draft.customImages}
            disabled={disabled}
            onCheckedChange={(customImages) => onChange({ customImages })}
          />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-custom-images">
              {t("targetSettings.customImages")}
            </FieldLabel>
            <HelpTip
              content={t(`targetSettings.customImagesHelp.${draft.customImages ? "on" : "off"}`)}
            />
          </div>
        </Field>
      ) : null}
      {snapshotSettings ? (
        <>
          <Field data-invalid={!retentionValid || undefined}>
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-snapshot-retention">
                {t("targetSettings.snapshotRetention")}
              </FieldLabel>
              <HelpTip content={t("targetSettings.snapshotRetentionHelp")} />
            </div>
            <Input
              id="sandbox-snapshot-retention"
              className="w-32 tabular-nums"
              inputMode="numeric"
              aria-invalid={!retentionValid || undefined}
              value={draft.retention}
              disabled={disabled}
              onChange={(e) => onChange({ retention: e.target.value.trim() })}
            />
            {!retentionValid ? (
              <FieldError>{t("targetSettings.snapshotRetentionInvalid")}</FieldError>
            ) : null}
          </Field>
          <Field data-invalid={!expirationValid || undefined}>
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-snapshot-expiration">
                {t("targetSettings.snapshotExpirationDays")}
              </FieldLabel>
              <HelpTip content={t("targetSettings.snapshotExpirationDaysHelp")} />
            </div>
            <Input
              id="sandbox-snapshot-expiration"
              className="w-32 tabular-nums"
              inputMode="numeric"
              aria-invalid={!expirationValid || undefined}
              value={draft.expiration}
              disabled={disabled}
              onChange={(e) => onChange({ expiration: e.target.value.trim() })}
            />
            {!expirationValid ? (
              <FieldError>{t("targetSettings.snapshotExpirationDaysInvalid")}</FieldError>
            ) : null}
          </Field>
          {expirationValid && Number(draft.expiration) > 0 ? (
            <Alert className="*:[svg]:text-warning">
              <TriangleAlertIcon />
              <AlertTitle>{t("targetSettings.snapshotExpiryRisk.title")}</AlertTitle>
              <AlertDescription>
                {t("targetSettings.snapshotExpiryRisk.description")}
              </AlertDescription>
            </Alert>
          ) : null}
        </>
      ) : null}
      {shapeSupported ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("targetSettings.resourceShape")}</FieldLabel>
            <HelpTip content={t(`targetSettings.resourceShapeHelp.${draft.shape}`)} />
          </div>
          <OptionSelect
            label={t("targetSettings.resourceShape")}
            value={draft.shape}
            disabled={disabled}
            className="w-full sm:w-72"
            options={RESOURCE_SHAPES.map((v) => ({
              value: v,
              label: t(`targetSettings.resourceShapes.${v}`),
            }))}
            onChange={(v) => onChange({ shape: v as ResourceShape })}
          />
        </Field>
      ) : null}
    </>
  );
}

type SandboxTargetSettingsEditorProps = {
  tenant: string;
  revision?: SandboxRevision;
  targetId: string;
  driver: string;
  schema?: components["schemas"]["SandboxConfigurationSchema"];
  settings: Settings;
  driverCustomImage: boolean;
};

export function SandboxTargetSettingsEditor({
  tenant,
  targetId,
  revision,
  driver,
  schema,
  settings,
  driverCustomImage,
}: SandboxTargetSettingsEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();
  const [draft, setDraft] = useState<SandboxSettingsDraft>(() =>
    initialSandboxSettingsDraft(settings),
  );
  const state = evaluateSandboxSettings({
    draft,
    settings,
    driver,
    schema,
    driverCustomImage,
  });
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: { ...revision, sandbox_settings: state.patch },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
    success: t("machines:targetSettings.saved"),
    toastError: false,
  });
  if (!state.hasAny) {
    return null;
  }
  const reloadTarget = () => {
    save.reset();
    void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, targetId) });
  };
  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs font-medium">{t("machines:targetSettings.title")}</p>
      {isStaleSandboxRevision(save.error) ? (
        <SandboxStaleRevisionAlert error={save.error} onReload={reloadTarget} />
      ) : save.error ? (
        <ErrorAlert error={save.error} />
      ) : null}
      <FieldGroup>
        <SandboxTargetSettingsFields
          draft={draft}
          strictSupported={state.strictSupported}
          driverCustomImage={driverCustomImage}
          snapshotSettings={state.snapshotSettings}
          shapeSupported={state.shapeSupported}
          retentionValid={state.retentionValid}
          expirationValid={state.expirationValid}
          disabled={save.isPending}
          onChange={(patch) => setDraft((prev) => ({ ...prev, ...patch }))}
        />
      </FieldGroup>
      {state.dirty || !state.valid ? (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">
            {t(
              state.snapshotSettings
                ? "machines:targetSettings.effectWithSnapshots"
                : "machines:targetSettings.effect",
            )}
          </p>
          <div>
            <Button
              size="sm"
              disabled={
                !state.dirty || !state.valid || save.isPending || isStaleSandboxRevision(save.error)
              }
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

type DriverNotOfferedAlertProps = { driver: string };

export function DriverNotOfferedAlert({ driver }: DriverNotOfferedAlertProps) {
  const { t } = useTranslation("machines");
  return (
    <Alert className="*:[svg]:text-warning">
      <TriangleAlertIcon />
      <AlertTitle>{t("targetSettings.driverNotOffered.title")}</AlertTitle>
      <AlertDescription>
        {t("targetSettings.driverNotOffered.description", { driver })}
      </AlertDescription>
    </Alert>
  );
}
