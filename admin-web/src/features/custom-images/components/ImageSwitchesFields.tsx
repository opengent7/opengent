import { LockIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { AdvancedSection } from "~/components/AdvancedSection";
import { HelpTip } from "~/components/HelpTip";
import { Badge } from "~/components/ui/badge";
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
  type ImagePolicySwitchFloor,
  maxGraceHours,
  REVISION_ROLLOUTS,
  SECRET_SCAN_SCOPES,
  type SecretScanScope,
  type TenantImageSwitches,
  UPGRADE_WHEN_NOT_READY,
  VERIFICATION_MODES,
  verificationAllowed,
} from "~/features/custom-images/switches";

type ImageSwitchesFieldsProps = {
  value: TenantImageSwitches;
  savedSecretScanScope?: SecretScanScope;
  requireProjectApproval: boolean;
  floor: ImagePolicySwitchFloor;
  disabled?: boolean;
  defaultOpen?: boolean;
  onChange: (patch: Partial<TenantImageSwitches>) => void;
};

export function ImageSwitchesFields({
  value: v,
  savedSecretScanScope,
  requireProjectApproval,
  floor,
  disabled = false,
  defaultOpen = false,
  onChange,
}: ImageSwitchesFieldsProps) {
  const { t } = useTranslation("customImages");
  const maxGrace = maxGraceHours(floor);
  const showGraceHours = v.blocked_runtime_action === "fallback";
  const graceInvalid = showGraceHours && !graceHoursValid(v.blocked_runtime_grace_hours, floor);
  const showSecretScanScope =
    savedSecretScanScope === "files_only" || v.secret_scan_scope === "files_only";
  const showBlockedAction = floor.allow_blocked_runtime_stay;
  const showRequireTenantVerification = v.verification_mode !== "never";

  return (
    <AdvancedSection
      title={t("imageSwitches.advancedTitle")}
      defaultOpen={defaultOpen || showSecretScanScope}
      forceOpen={graceInvalid}
      testId="image-switches-advanced"
    >
      <FieldSet>
        <FieldLegend className="sr-only">{t("imageSwitches.title")}</FieldLegend>

        {requireProjectApproval ? (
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
        ) : null}

        {showSecretScanScope ? (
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
            {v.secret_scan_scope === "files_only" ? (
              <FieldDescription className="text-warning-foreground">
                {t("imageSwitches.secretScanScopeWeakWarning")}
              </FieldDescription>
            ) : null}
          </Field>
        ) : null}

        <Field>
          <div className="flex flex-wrap items-center gap-2">
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("imageSwitches.verificationMode")}</FieldLabel>
              <HelpTip content={t("imageSwitches.verificationModeHelp")} />
            </div>
            {floor.verification_min_mode !== "never" ? (
              <Badge variant="outline" className="text-xs font-normal text-muted-foreground">
                <LockIcon data-icon="inline-start" />
                {t("imageSwitches.verificationFloorBadge", {
                  mode: t(`imageSwitches.verificationModes.${floor.verification_min_mode}`),
                })}
              </Badge>
            ) : null}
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

        {showRequireTenantVerification ? (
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
        ) : null}

        {showBlockedAction ? (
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
              {BLOCKED_RUNTIME_ACTIONS.map((x) => (
                <ToggleGroupItem key={x} value={x}>
                  {t(`imageSwitches.blockedActions.${x}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </Field>
        ) : null}

        {showGraceHours ? (
          <Field data-invalid={graceInvalid || undefined}>
            <div className="flex flex-wrap items-center gap-2">
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="image-switch-grace-hours">
                  {t("imageSwitches.graceHours")}
                </FieldLabel>
                <HelpTip content={t("imageSwitches.graceHoursHelp", { max: maxGrace })} />
              </div>
              {floor.blocked_runtime_max_grace_hours < GRACE_HOURS_RANGE[1] ? (
                <Badge variant="outline" className="text-xs font-normal text-muted-foreground">
                  <LockIcon data-icon="inline-start" />
                  {t("imageSwitches.graceMaxBadge", { max: maxGrace })}
                </Badge>
              ) : null}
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
                onChange({
                  blocked_runtime_grace_hours:
                    e.target.value.trim() === "" ? Number.NaN : Number(e.target.value),
                })
              }
            />
            {graceInvalid ? (
              <FieldError>
                {t("imageSwitches.graceHoursRange", { min: GRACE_HOURS_RANGE[0], max: maxGrace })}
              </FieldError>
            ) : null}
          </Field>
        ) : null}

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
              x[0] &&
              onChange({ revision_rollout: x[0] as TenantImageSwitches["revision_rollout"] })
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
    </AdvancedSection>
  );
}
