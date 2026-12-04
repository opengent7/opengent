import type { components } from "@opengent/sdk";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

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

/** 有"无法确认账号条件"提示、严格校验才有意义的驱动（第 121、130、143 项）。 */
const STRICT_DRIVERS = new Set(["daytona", "vercel"]);

/** 严格账号校验失败时以提示代码开头的原因（与服务端 sandbox.StrictCheck 一致）。 */
export const STRICT_CHECK_REASONS = [
  "daytona_network_tier_unknown",
  "daytona_registry_permission",
  "vercel_plan_unknown",
] as const;

export function strictCheckReason(
  error: string | undefined,
): (typeof STRICT_CHECK_REASONS)[number] | null {
  if (!error) return null;
  return STRICT_CHECK_REASONS.find((r) => error.startsWith(`${r}:`)) ?? null;
}

/** 整数输入是否在范围内（空串视为无效）。 */
function intInRange(v: string, lo: number, hi: number): boolean {
  if (!/^\d+$/.test(v)) return false;
  const n = Number(v);
  return n >= lo && n <= hi;
}

type SandboxTargetSettingsEditorProps = {
  tenant: string;
  targetId: string;
  driver: string;
  settings: Settings;
  /** 驱动本身能否运行自定义镜像（关闭设置之前的能力）。 */
  driverCustomImage: boolean;
};

/**
 * 沙箱目标创建后可以修改的设置（D-083，租户管理员）：严格账号校验、是否运行自定义镜像；Vercel 另有快照保留份数、快照过期天数与
 * 资源配比的处理。默认值都是确认时的行为。
 */
export function SandboxTargetSettingsEditor({
  tenant,
  targetId,
  driver,
  settings,
  driverCustomImage,
}: SandboxTargetSettingsEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const vercel = driver === "vercel";
  const [strict, setStrict] = useState(settings.strict_account_checks ?? false);
  const [customImages, setCustomImages] = useState(settings.custom_images ?? true);
  const [retention, setRetention] = useState(String(settings.snapshot_retention ?? 1));
  const [expiration, setExpiration] = useState(String(settings.snapshot_expiration_days ?? 0));
  const [shape, setShape] = useState<ResourceShape>(settings.resource_shape ?? "round_up");
  const retentionValid = !vercel || intInRange(retention, 1, 10);
  const expirationValid = !vercel || intInRange(expiration, 0, 365);
  const patch: Settings = {};
  if (strict !== (settings.strict_account_checks ?? false)) patch.strict_account_checks = strict;
  if (customImages !== (settings.custom_images ?? true)) patch.custom_images = customImages;
  if (vercel) {
    if (retentionValid && Number(retention) !== settings.snapshot_retention)
      patch.snapshot_retention = Number(retention);
    if (expirationValid && Number(expiration) !== settings.snapshot_expiration_days)
      patch.snapshot_expiration_days = Number(expiration);
    if (shape !== settings.resource_shape) patch.resource_shape = shape;
  }
  const dirty = Object.keys(patch).length > 0;
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: { sandbox_settings: patch },
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:targetSettings.saved"),
  });
  return (
    <div className="flex flex-col gap-3">
      <div>
        <p className="text-xs font-medium">{t("machines:targetSettings.title")}</p>
        <p className="text-xs text-muted-foreground">{t("machines:targetSettings.description")}</p>
      </div>
      <FieldGroup>
        {STRICT_DRIVERS.has(driver) ? (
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
        {vercel ? (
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
          </>
        ) : null}
      </FieldGroup>
      {dirty || !retentionValid || !expirationValid ? (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">{t("machines:targetSettings.effect")}</p>
          <div>
            <Button
              size="sm"
              disabled={!dirty || !retentionValid || !expirationValid || save.isPending}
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

/** 平台已不再提供该驱动（第 119、126 项）：不能再用它新建目标，这个目标照常工作。 */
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
