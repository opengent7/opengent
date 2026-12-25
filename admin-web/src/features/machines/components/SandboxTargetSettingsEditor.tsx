import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import type { components } from "@opengent/sdk";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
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
  const strictSupported = supportsStrictChecks(driver);
  const snapshotSettings = schema?.supports_snapshot_settings ?? hasSnapshotSettings(settings);
  const shapeSupported = schema?.supports_resource_shape ?? snapshotSettings;
  const [strict, setStrict] = useState(settings.strict_account_checks ?? false);
  const [customImages, setCustomImages] = useState(settings.custom_images ?? true);
  const [retention, setRetention] = useState(String(settings.snapshot_retention ?? 1));
  const [expiration, setExpiration] = useState(String(settings.snapshot_expiration_days ?? 0));
  const [shape, setShape] = useState<ResourceShape>(settings.resource_shape ?? "round_up");
  const retentionValid = !snapshotSettings || intInRange(retention, 1, 10);
  const expirationValid = !snapshotSettings || intInRange(expiration, 0, 365);
  const patch: Settings = {};
  if (strict !== (settings.strict_account_checks ?? false)) patch.strict_account_checks = strict;
  if (customImages !== (settings.custom_images ?? true)) patch.custom_images = customImages;
  if (snapshotSettings) {
    if (retentionValid && Number(retention) !== (settings.snapshot_retention ?? 1))
      patch.snapshot_retention = Number(retention);
    if (expirationValid && Number(expiration) !== (settings.snapshot_expiration_days ?? 0))
      patch.snapshot_expiration_days = Number(expiration);
  }
  if (shapeSupported && shape !== (settings.resource_shape ?? "round_up"))
    patch.resource_shape = shape;
  const dirty = Object.keys(patch).length > 0;
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: { ...revision, sandbox_settings: patch },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
    success: t("machines:targetSettings.saved"),
    toastError: false,
  });
  if (!strictSupported && !driverCustomImage && !snapshotSettings && !shapeSupported) {
    return null;
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs font-medium">{t("machines:targetSettings.title")}</p>
      {save.error ? (
        <ErrorAlert
          error={save.error}
          message={isStaleSandboxRevision(save.error) ? t("machines:sandbox.stale") : undefined}
        />
      ) : null}
      <FieldGroup>
        {strictSupported ? (
          <Field orientation="horizontal">
            <Switch
              id="sandbox-strict-checks"
              checked={strict}
              disabled={save.isPending}
              onCheckedChange={setStrict}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-strict-checks">
                {t("machines:targetSettings.strictAccountChecks")}
              </FieldLabel>
              <HelpTip
                content={t(
                  `machines:targetSettings.strictAccountChecksHelp.${strict ? "on" : "off"}`,
                )}
              />
            </div>
          </Field>
        ) : null}
        {driverCustomImage ? (
          <Field orientation="horizontal">
            <Switch
              id="sandbox-custom-images"
              checked={customImages}
              disabled={save.isPending}
              onCheckedChange={setCustomImages}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-custom-images">
                {t("machines:targetSettings.customImages")}
              </FieldLabel>
              <HelpTip
                content={t(
                  `machines:targetSettings.customImagesHelp.${customImages ? "on" : "off"}`,
                )}
              />
            </div>
          </Field>
        ) : null}
        {snapshotSettings ? (
          <>
            <Field data-invalid={!retentionValid || undefined}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sandbox-snapshot-retention">
                  {t("machines:targetSettings.snapshotRetention")}
                </FieldLabel>
                <HelpTip content={t("machines:targetSettings.snapshotRetentionHelp")} />
              </div>
              <Input
                id="sandbox-snapshot-retention"
                className="w-32 tabular-nums"
                inputMode="numeric"
                aria-invalid={!retentionValid || undefined}
                value={retention}
                disabled={save.isPending}
                onChange={(e) => setRetention(e.target.value.trim())}
              />
            </Field>
            <Field data-invalid={!expirationValid || undefined}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sandbox-snapshot-expiration">
                  {t("machines:targetSettings.snapshotExpirationDays")}
                </FieldLabel>
                <HelpTip content={t("machines:targetSettings.snapshotExpirationDaysHelp")} />
              </div>
              <Input
                id="sandbox-snapshot-expiration"
                className="w-32 tabular-nums"
                inputMode="numeric"
                aria-invalid={!expirationValid || undefined}
                value={expiration}
                disabled={save.isPending}
                onChange={(e) => setExpiration(e.target.value.trim())}
              />
            </Field>
            {expirationValid && Number(expiration) > 0 ? (
              <Alert className="*:[svg]:text-warning">
                <TriangleAlertIcon />
                <AlertTitle>{t("machines:targetSettings.snapshotExpiryRisk.title")}</AlertTitle>
                <AlertDescription>
                  {t("machines:targetSettings.snapshotExpiryRisk.description")}
                </AlertDescription>
              </Alert>
            ) : null}
          </>
        ) : null}
        {shapeSupported ? (
          <Field>
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("machines:targetSettings.resourceShape")}</FieldLabel>
              <HelpTip content={t(`machines:targetSettings.resourceShapeHelp.${shape}`)} />
            </div>
            <OptionSelect
              label={t("machines:targetSettings.resourceShape")}
              value={shape}
              disabled={save.isPending}
              className="w-72"
              options={RESOURCE_SHAPES.map((v) => ({
                value: v,
                label: t(`machines:targetSettings.resourceShapes.${v}`),
              }))}
              onChange={(v) => setShape(v as ResourceShape)}
            />
          </Field>
        ) : null}
      </FieldGroup>
      {dirty || !retentionValid || !expirationValid ? (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">{t("machines:targetSettings.effect")}</p>
          <div>
            <Button
              size="sm"
              disabled={
                !dirty ||
                !retentionValid ||
                !expirationValid ||
                save.isPending ||
                isStaleSandboxRevision(save.error)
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
