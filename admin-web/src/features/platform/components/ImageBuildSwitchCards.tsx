import { useTranslation } from "react-i18next";

import { AdvancedSection } from "~/components/AdvancedSection";
import { HelpTip } from "~/components/HelpTip";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { BLOCK_THRESHOLDS, type BlockThreshold } from "~/features/custom-images/scan";
import { VERIFICATION_MODES, type VerificationMode } from "~/features/custom-images/switches";
import {
  IMAGE_BUILD_PLATFORMS,
  type ImageBuildLimit,
  type ImageBuildSettingsError,
  type ImageBuildSettingsForm,
  NODE_IMAGE_GC_FIELDS,
  type SwitchRangeField,
} from "~/features/platform/imageBuild";

const SUPER_ADMIN_ACCESS = ["full", "read_only"] as const satisfies readonly NonNullable<
  ImageBuildSettingsForm["super_admin_tenant_image_access"]
>[];

const CORE_LIMITS: readonly ImageBuildLimit[] = [
  "max_concurrent_per_tenant",
  "cpu_cores",
  "memory_gib",
];

const ADVANCED_LIMITS: readonly ImageBuildLimit[] = [
  "build_timeout_minutes",
  "total_timeout_minutes",
  "disk_gib",
  "max_added_gib",
  "log_mib",
  "log_retention_days",
];

type PolicyFloorCardProps = {
  value: ImageBuildSettingsForm;
  rangeErrors: Partial<Record<SwitchRangeField, readonly [number, number]>>;
  onChange: (next: ImageBuildSettingsForm) => void;
};

export function ImageBuildPolicyFloorCard({
  value: v,
  rangeErrors,
  onChange,
}: PolicyFloorCardProps) {
  const { t } = useTranslation(["platform", "customImages"]);
  const graceError = rangeErrors.blocked_runtime_max_grace_hours;

  return (
    <Card data-testid="image-build-policy-floor-card">
      <CardHeader>
        <CardTitle>{t("platform:imageBuild.policyFloorCardTitle")}</CardTitle>
        <CardDescription>{t("platform:imageBuild.policyFloorCardHelp")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="flex flex-col gap-3">
            <span className="text-xs font-medium text-foreground">
              {t("platform:imageBuild.floor")}
            </span>
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel>{t("platform:imageBuild.minSeverity")}</FieldLabel>
                <HelpTip content={t("platform:imageBuild.minSeverityHelp")} />
              </div>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("platform:imageBuild.minSeverity")}
                value={[v.scan_min_block_severity]}
                onValueChange={(x) =>
                  x[0] && onChange({ ...v, scan_min_block_severity: x[0] as BlockThreshold })
                }
              >
                {BLOCK_THRESHOLDS.map((x) => (
                  <ToggleGroupItem key={x} value={x}>
                    {t(`customImages:imagePolicy.thresholds.${x}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="ibs-block-unfixed"
                checked={v.scan_block_unfixed}
                onCheckedChange={(c) => onChange({ ...v, scan_block_unfixed: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="ibs-block-unfixed">
                  {t("platform:imageBuild.blockUnfixed")}
                </FieldLabel>
                <HelpTip content={t("platform:imageBuild.blockUnfixedHelp")} />
              </div>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="ibs-allow-waiver"
                checked={v.allow_scan_waiver}
                onCheckedChange={(c) => onChange({ ...v, allow_scan_waiver: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="ibs-allow-waiver">
                  {t("platform:imageBuild.allowWaiver")}
                </FieldLabel>
                <HelpTip content={t("platform:imageBuild.allowWaiverHelp")} />
              </div>
            </Field>
          </div>

          <div className="flex flex-col gap-3 border-t pt-4">
            <div className="flex flex-col gap-0.5">
              <span className="text-xs font-medium text-foreground">
                {t("platform:imageBuild.switchFloor")}
              </span>
              <p className="text-xs text-muted-foreground">
                {t("platform:imageBuild.switchFloorHelp")}
              </p>
            </div>
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel>{t("platform:imageBuild.verificationMinMode")}</FieldLabel>
                <HelpTip content={t("platform:imageBuild.verificationMinModeHelp")} />
              </div>
              <ToggleGroup
                variant="outline"
                size="sm"
                className="flex-wrap"
                aria-label={t("platform:imageBuild.verificationMinMode")}
                value={[v.verification_min_mode]}
                onValueChange={(x) =>
                  x[0] && onChange({ ...v, verification_min_mode: x[0] as VerificationMode })
                }
              >
                {VERIFICATION_MODES.map((x) => (
                  <ToggleGroupItem key={x} value={x}>
                    {t(`customImages:imageSwitches.verificationModes.${x}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="ibs-allow-stay"
                checked={v.allow_blocked_runtime_stay}
                onCheckedChange={(c) => onChange({ ...v, allow_blocked_runtime_stay: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="ibs-allow-stay">
                  {t("platform:imageBuild.allowBlockedStay")}
                </FieldLabel>
                <HelpTip content={t("platform:imageBuild.allowBlockedStayHelp")} />
              </div>
            </Field>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field data-invalid={Boolean(graceError)}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="ibs-max-grace">
                    {t("platform:imageBuild.maxGraceHours")}
                  </FieldLabel>
                  <HelpTip content={t("platform:imageBuild.maxGraceHoursHelp")} />
                </div>
                <NumberInput
                  id="ibs-max-grace"
                  value={v.blocked_runtime_max_grace_hours}
                  invalid={Boolean(graceError)}
                  onChange={(n) => onChange({ ...v, blocked_runtime_max_grace_hours: n })}
                />
                {graceError ? (
                  <FieldError>
                    {t("platform:imageBuild.errors.range", {
                      min: graceError[0],
                      max: graceError[1],
                    })}
                  </FieldError>
                ) : null}
              </Field>
            </div>
          </div>

          <div className="flex flex-col gap-3 border-t pt-4">
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel>{t("platform:imageBuild.superAdminAccess")}</FieldLabel>
                <HelpTip content={t("platform:imageBuild.superAdminAccessHelp")} />
              </div>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("platform:imageBuild.superAdminAccess")}
                value={[v.super_admin_tenant_image_access]}
                onValueChange={(x) =>
                  x[0] &&
                  onChange({
                    ...v,
                    super_admin_tenant_image_access: x[0] as (typeof SUPER_ADMIN_ACCESS)[number],
                  })
                }
              >
                {SUPER_ADMIN_ACCESS.map((x) => (
                  <ToggleGroupItem key={x} value={x}>
                    {t(`platform:imageBuild.superAdminAccessOptions.${x}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </Field>
          </div>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

type ResourcesCardProps = {
  value: ImageBuildSettingsForm;
  limitErrors: Partial<Record<ImageBuildLimit | "platforms", ImageBuildSettingsError>>;
  rangeErrors: Partial<Record<SwitchRangeField, readonly [number, number]>>;
  onChange: (next: ImageBuildSettingsForm) => void;
};

export function ImageBuildResourcesCard({
  value: v,
  limitErrors,
  rangeErrors,
  onChange,
}: ResourcesCardProps) {
  const { t } = useTranslation("platform");
  const hasAdvancedLimitError = ADVANCED_LIMITS.some((k) => Boolean(limitErrors[k]));
  const hasGcError = NODE_IMAGE_GC_FIELDS.some((k) => Boolean(rangeErrors[`node_image_gc.${k}`]));
  const hasAdvancedError = hasAdvancedLimitError || hasGcError;

  return (
    <Card data-testid="image-build-resources-card">
      <CardHeader>
        <CardTitle>{t("imageBuild.resourcesCardTitle")}</CardTitle>
        <CardDescription>{t("imageBuild.resourcesCardHelp")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="flex flex-col gap-2">
            <span className="text-xs font-medium text-foreground">{t("imageBuild.platforms")}</span>
            <div className="flex flex-wrap gap-4">
              {IMAGE_BUILD_PLATFORMS.map((p) => (
                <Field key={p} orientation="horizontal" className="w-fit">
                  <Checkbox
                    id={`ibs-platform-${p}`}
                    checked={v.platforms.includes(p)}
                    onCheckedChange={(checked) =>
                      onChange({
                        ...v,
                        platforms: checked
                          ? IMAGE_BUILD_PLATFORMS.filter((x) => x === p || v.platforms.includes(x))
                          : v.platforms.filter((x) => x !== p),
                      })
                    }
                  />
                  <FieldLabel htmlFor={`ibs-platform-${p}`} className="font-mono">
                    {p}
                  </FieldLabel>
                </Field>
              ))}
            </div>
            {limitErrors.platforms ? (
              <FieldError>{t(`imageBuild.errors.${limitErrors.platforms}`)}</FieldError>
            ) : null}
          </div>

          <div className="grid gap-4 sm:grid-cols-3">
            {CORE_LIMITS.map((k) => (
              <Field key={k} data-invalid={Boolean(limitErrors[k])}>
                <FieldLabel htmlFor={`ibs-${k}`}>{t(`imageBuild.fields.${k}`)}</FieldLabel>
                <NumberInput
                  id={`ibs-${k}`}
                  value={v[k]}
                  invalid={Boolean(limitErrors[k])}
                  onChange={(n) => onChange({ ...v, [k]: n })}
                />
                {limitErrors[k] ? (
                  <FieldError>{t(`imageBuild.errors.${limitErrors[k]}`)}</FieldError>
                ) : null}
              </Field>
            ))}
          </div>

          <AdvancedSection
            title={t("imageBuild.advancedResourcesTitle")}
            description={t("imageBuild.advancedResourcesHelp")}
            defaultOpen={v.notify_existing_k8s_warnings}
            forceOpen={hasAdvancedError}
            testId="image-build-advanced-ops"
          >
            <div className="grid gap-4 sm:grid-cols-2">
              {ADVANCED_LIMITS.map((k) => (
                <Field key={k} data-invalid={Boolean(limitErrors[k])}>
                  <FieldLabel htmlFor={`ibs-${k}`}>{t(`imageBuild.fields.${k}`)}</FieldLabel>
                  <NumberInput
                    id={`ibs-${k}`}
                    value={v[k]}
                    invalid={Boolean(limitErrors[k])}
                    onChange={(n) => onChange({ ...v, [k]: n })}
                  />
                  {limitErrors[k] ? (
                    <FieldError>{t(`imageBuild.errors.${limitErrors[k]}`)}</FieldError>
                  ) : null}
                </Field>
              ))}
            </div>

            <div className="flex flex-col gap-3 border-t pt-4">
              <div className="flex flex-col gap-0.5">
                <span className="text-xs font-medium">{t("imageBuild.nodeGC")}</span>
                <p className="text-xs text-muted-foreground">{t("imageBuild.nodeGCHelp")}</p>
              </div>
              <div className="grid gap-4 sm:grid-cols-2">
                {NODE_IMAGE_GC_FIELDS.map((k) => {
                  const err = rangeErrors[`node_image_gc.${k}`];
                  return (
                    <Field key={k} data-invalid={Boolean(err)}>
                      <FieldLabel htmlFor={`ibs-gc-${k}`}>
                        {t(`imageBuild.nodeGCFields.${k}`)}
                      </FieldLabel>
                      <NumberInput
                        id={`ibs-gc-${k}`}
                        value={v.node_image_gc[k]}
                        invalid={Boolean(err)}
                        onChange={(n) =>
                          onChange({ ...v, node_image_gc: { ...v.node_image_gc, [k]: n } })
                        }
                      />
                      {err ? (
                        <FieldError>
                          {t("imageBuild.errors.range", { min: err[0], max: err[1] })}
                        </FieldError>
                      ) : null}
                    </Field>
                  );
                })}
              </div>
            </div>

            <div className="flex flex-col gap-3 border-t pt-4">
              <Field orientation="horizontal">
                <Switch
                  id="ibs-audit-tokens"
                  checked={v.audit_registry_tokens}
                  onCheckedChange={(c) => onChange({ ...v, audit_registry_tokens: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="ibs-audit-tokens">
                    {t("imageBuild.auditRegistryTokens")}
                  </FieldLabel>
                  <HelpTip content={t("imageBuild.auditRegistryTokensHelp")} />
                </div>
              </Field>
              <Field orientation="horizontal">
                <Switch
                  id="ibs-notify-k8s"
                  checked={v.notify_existing_k8s_warnings}
                  onCheckedChange={(c) => onChange({ ...v, notify_existing_k8s_warnings: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="ibs-notify-k8s">
                    {t("imageBuild.notifyK8sWarnings")}
                  </FieldLabel>
                  <HelpTip content={t("imageBuild.notifyK8sWarningsHelp")} />
                </div>
              </Field>
            </div>
          </AdvancedSection>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}

type NumberInputProps = {
  id: string;
  value: number;
  invalid: boolean;
  onChange: (n: number) => void;
};

function NumberInput({ id, value, invalid, onChange }: NumberInputProps) {
  return (
    <Input
      id={id}
      type="number"
      min={1}
      inputMode="numeric"
      className="tabular-nums"
      aria-invalid={invalid}
      value={Number.isFinite(value) ? value : ""}
      onChange={(e) => onChange(e.target.value.trim() === "" ? Number.NaN : Number(e.target.value))}
    />
  );
}
