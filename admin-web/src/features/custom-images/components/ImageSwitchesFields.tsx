import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  BLOCKED_RUNTIME_ACTIONS,
  GRACE_HOURS_RANGE,
  graceHoursValid,
  type ImagePolicySwitches,
  type ImagePolicySwitchFloor,
  maxGraceHours,
  REVISION_ROLLOUTS,
  SECRET_SCAN_SCOPES,
  type TenantImageSwitches,
  UPGRADE_WHEN_NOT_READY,
  VERIFICATION_MODES,
  verificationAllowed,
} from "~/features/custom-images/switches";

type ImageSwitchesFieldsProps = {
  value: TenantImageSwitches;
  floor: ImagePolicySwitchFloor;
  effective: ImagePolicySwitches;
  disabled?: boolean;
  onChange: (patch: Partial<TenantImageSwitches>) => void;
};

/**
 * 租户镜像开关（"构建与发布"，2026-10-24）：审批前构建、疑似密钥检测范围、在线验证频率、租户公用镜像必须验证、Runtime
 * 被拉黑时的处理与等待时长、升级时镜像未就绪的处理、发布新修订的生效方式。平台限制（`switch_floor`）之外的选项不可选，
 * 并显示叠加平台限制后实际执行的值。
 */
export function ImageSwitchesFields({
  value: v,
  floor,
  effective,
  disabled = false,
  onChange,
}: ImageSwitchesFieldsProps) {
  const { t } = useTranslation("customImages");
  const maxGrace = maxGraceHours(floor);
  const graceInvalid = !graceHoursValid(v.blocked_runtime_grace_hours, floor);
  const stayLocked = !floor.allow_blocked_runtime_stay;
  return (
    <FieldSet>
      <FieldLegend>{t("imageSwitches.title")}</FieldLegend>
      <FieldDescription>{t("imageSwitches.description")}</FieldDescription>
      <Alert>
        <AlertTitle>{t("imageSwitches.floorTitle")}</AlertTitle>
        <AlertDescription>
          <p>
            {t("imageSwitches.floorHelp")}{" "}
            {t("imageSwitches.floorSummary", {
              mode: t(`imageSwitches.verificationModes.${floor.verification_min_mode}`),
              stay: floor.allow_blocked_runtime_stay ? "yes" : "no",
              hours: floor.blocked_runtime_max_grace_hours,
            })}
          </p>
          <p>
            {t("imageSwitches.effective")}{" "}
            {t("imageSwitches.effectiveSummary", {
              mode: t(`imageSwitches.verificationModes.${effective.verification_mode}`),
              action: t(`imageSwitches.blockedActions.${effective.blocked_runtime_action}`),
              hours: effective.blocked_runtime_grace_hours,
            })}
          </p>
        </AlertDescription>
      </Alert>
      <Field orientation="horizontal" data-disabled={disabled || undefined}>
        <Switch
          id="image-switch-build-before-approval"
          checked={v.build_before_approval}
          disabled={disabled}
          onCheckedChange={(c) => onChange({ build_before_approval: c })}
        />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="image-switch-build-before-approval">
            {t("imageSwitches.buildBeforeApproval")}
          </FieldLabel>
          <HelpTip content={t("imageSwitches.buildBeforeApprovalHelp")} />
        </div>
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("imageSwitches.secretScanScope")}</FieldLabel>
          <HelpTip content={t("imageSwitches.secretScanScopeHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("imageSwitches.secretScanScope")}
          value={[v.secret_scan_scope]}
          disabled={disabled}
          onValueChange={(x) =>
            x[0] &&
            onChange({ secret_scan_scope: x[0] as TenantImageSwitches["secret_scan_scope"] })
          }
        >
          {SECRET_SCAN_SCOPES.map((x) => (
            <ToggleGroupItem key={x} value={x}>
              {t(`imageSwitches.secretScanScopes.${x}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("imageSwitches.verificationMode")}</FieldLabel>
          <HelpTip content={t("imageSwitches.verificationModeHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("imageSwitches.verificationMode")}
          value={[v.verification_mode]}
          disabled={disabled}
          onValueChange={(x) =>
            x[0] &&
            onChange({ verification_mode: x[0] as TenantImageSwitches["verification_mode"] })
          }
        >
          {VERIFICATION_MODES.map((x) => {
            const allowed = verificationAllowed(x, floor.verification_min_mode);
            return (
              <ToggleGroupItem
                key={x}
                value={x}
                disabled={!allowed}
                title={allowed ? undefined : t("imagePolicy.belowFloor")}
              >
                {t(`imageSwitches.verificationModes.${x}`)}
              </ToggleGroupItem>
            );
          })}
        </ToggleGroup>
      </Field>
      <Field orientation="horizontal" data-disabled={disabled || undefined}>
        <Switch
          id="image-switch-require-tenant-verification"
          checked={v.require_tenant_image_verification}
          disabled={disabled}
          onCheckedChange={(c) => onChange({ require_tenant_image_verification: c })}
        />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="image-switch-require-tenant-verification">
            {t("imageSwitches.requireTenantVerification")}
          </FieldLabel>
          <HelpTip content={t("imageSwitches.requireTenantVerificationHelp")} />
        </div>
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("imageSwitches.blockedAction")}</FieldLabel>
          <HelpTip content={t("imageSwitches.blockedActionHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("imageSwitches.blockedAction")}
          value={[v.blocked_runtime_action]}
          disabled={disabled}
          onValueChange={(x) =>
            x[0] &&
            onChange({
              blocked_runtime_action: x[0] as TenantImageSwitches["blocked_runtime_action"],
            })
          }
        >
          {BLOCKED_RUNTIME_ACTIONS.map((x) => {
            const locked = x === "stay" && stayLocked;
            return (
              <ToggleGroupItem
                key={x}
                value={x}
                disabled={locked}
                title={locked ? t("imagePolicy.belowFloor") : undefined}
              >
                {t(`imageSwitches.blockedActions.${x}`)}
              </ToggleGroupItem>
            );
          })}
        </ToggleGroup>
        {stayLocked ? (
          <FieldDescription>{t("imageSwitches.stayNotAllowed")}</FieldDescription>
        ) : null}
      </Field>
      <Field data-invalid={graceInvalid || undefined}>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="image-switch-grace-hours">
            {t("imageSwitches.graceHours")}
          </FieldLabel>
          <HelpTip content={t("imageSwitches.graceHoursHelp", { max: maxGrace })} />
        </div>
        <Input
          id="image-switch-grace-hours"
          type="number"
          min={GRACE_HOURS_RANGE[0]}
          max={maxGrace}
          inputMode="numeric"
          className="w-32 tabular-nums"
          disabled={disabled}
          aria-invalid={graceInvalid}
          value={
            Number.isFinite(v.blocked_runtime_grace_hours) ? v.blocked_runtime_grace_hours : ""
          }
          onChange={(e) =>
            onChange({ blocked_runtime_grace_hours: Number.parseInt(e.target.value, 10) })
          }
        />
        {graceInvalid ? (
          <FieldError>
            {t("imageSwitches.graceHoursRange", { min: GRACE_HOURS_RANGE[0], max: maxGrace })}
          </FieldError>
        ) : null}
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("imageSwitches.upgradeNotReady")}</FieldLabel>
          <HelpTip content={t("imageSwitches.upgradeNotReadyHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("imageSwitches.upgradeNotReady")}
          value={[v.upgrade_when_image_not_ready]}
          disabled={disabled}
          onValueChange={(x) =>
            x[0] &&
            onChange({
              upgrade_when_image_not_ready:
                x[0] as TenantImageSwitches["upgrade_when_image_not_ready"],
            })
          }
        >
          {UPGRADE_WHEN_NOT_READY.map((x) => (
            <ToggleGroupItem key={x} value={x}>
              {t(`imageSwitches.upgradeNotReadyOptions.${x}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("imageSwitches.revisionRollout")}</FieldLabel>
          <HelpTip content={t("imageSwitches.revisionRolloutHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("imageSwitches.revisionRollout")}
          value={[v.revision_rollout]}
          disabled={disabled}
          onValueChange={(x) =>
            x[0] && onChange({ revision_rollout: x[0] as TenantImageSwitches["revision_rollout"] })
          }
        >
          {REVISION_ROLLOUTS.map((x) => (
            <ToggleGroupItem key={x} value={x}>
              {t(`imageSwitches.rollouts.${x}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
    </FieldSet>
  );
}
