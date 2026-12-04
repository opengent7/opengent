import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { VERIFICATION_MODES, type VerificationMode } from "~/features/custom-images/switches";
import {
  type ImageBuildSettingsForm,
  NODE_IMAGE_GC_FIELDS,
  type SwitchRangeField,
} from "~/features/platform/imageBuild";

const SUPER_ADMIN_ACCESS = ["full", "read_only"] as const satisfies readonly NonNullable<
  ImageBuildSettingsForm["super_admin_tenant_image_access"]
>[];

type ImageBuildSwitchCardsProps = {
  value: ImageBuildSettingsForm;
  errors: Partial<Record<SwitchRangeField, readonly [number, number]>>;
  onChange: (next: ImageBuildSettingsForm) => void;
};

/**
 * 镜像构建设置中的镜像开关（2026-10-24）：租户开关的平台限制（在线验证频率下限、是否允许拉黑时保留原版本与等待上限）、
 * 超级管理员在租户视图中的权限与审计、节点侧镜像回收阈值。与限额一起由 ImageBuildSettings 保存。
 */
export function ImageBuildSwitchCards({ value: v, errors, onChange }: ImageBuildSwitchCardsProps) {
  const { t } = useTranslation(["platform", "customImages"]);
  const graceError = errors.blocked_runtime_max_grace_hours;
  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:imageBuild.switchFloor")}</CardTitle>
          <CardDescription>{t("platform:imageBuild.switchFloorHelp")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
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
          </FieldGroup>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:imageBuild.accessAudit")}</CardTitle>
          <CardDescription>{t("platform:imageBuild.accessAuditHelp")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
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
            <Field orientation="horizontal">
              <Switch
                id="ibs-audit-tokens"
                checked={v.audit_registry_tokens}
                onCheckedChange={(c) => onChange({ ...v, audit_registry_tokens: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="ibs-audit-tokens">
                  {t("platform:imageBuild.auditRegistryTokens")}
                </FieldLabel>
                <HelpTip content={t("platform:imageBuild.auditRegistryTokensHelp")} />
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
                  {t("platform:imageBuild.notifyK8sWarnings")}
                </FieldLabel>
                <HelpTip content={t("platform:imageBuild.notifyK8sWarningsHelp")} />
              </div>
            </Field>
          </FieldGroup>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:imageBuild.nodeGC")}</CardTitle>
          <CardDescription>{t("platform:imageBuild.nodeGCHelp")}</CardDescription>
        </CardHeader>
        <CardContent>
          <div className="grid gap-4 sm:grid-cols-2">
            {NODE_IMAGE_GC_FIELDS.map((k) => {
              const err = errors[`node_image_gc.${k}`];
              return (
                <Field key={k} data-invalid={Boolean(err)}>
                  <FieldLabel htmlFor={`ibs-gc-${k}`}>
                    {t(`platform:imageBuild.nodeGCFields.${k}`)}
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
                      {t("platform:imageBuild.errors.range", { min: err[0], max: err[1] })}
                    </FieldError>
                  ) : null}
                </Field>
              );
            })}
          </div>
        </CardContent>
      </Card>
    </>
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
      onChange={(e) => onChange(Number.parseInt(e.target.value, 10))}
    />
  );
}
