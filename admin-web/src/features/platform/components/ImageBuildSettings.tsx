import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { InfoIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { BLOCK_THRESHOLDS, type BlockThreshold } from "~/features/custom-images/scan";
import { imageBuildSettingsQuery, platformKeys } from "~/features/platform/api";
import { ImageBuildSwitchCards } from "~/features/platform/components/ImageBuildSwitchCards";
import {
  IMAGE_BUILD_LIMITS,
  IMAGE_BUILD_PLATFORMS,
  type ImageBuildSettingsForm,
  imageBuildSettingsErrors,
  switchRangeErrors,
  withSwitchDefaults,
} from "~/features/platform/imageBuild";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["ImageBuildSettings"];

/**
 * 镜像构建（plan-custom-images.md 4.5、6.1、第九节平台区）：每租户并发、超时、构建资源与产物上限、日志、可构建的架构与
 * 漏洞扫描的平台下限，以及镜像开关（ImageBuildSwitchCards）。总开关 `image_build.enabled`、仓库与漏洞库来源是部署配置，接口不返回，这里只说明。平台区"镜像构建"
 * 页的"设置"标签（ImageBuildPage）。
 */
export function ImageBuildSettings() {
  const { t } = useTranslation(["platform"]);
  const query = useQuery(imageBuildSettingsQuery());
  return (
    <div className="flex flex-col gap-6">
      <Alert>
        <InfoIcon />
        <AlertTitle>{t("platform:imageBuild.deploymentTitle")}</AlertTitle>
        <AlertDescription>{t("platform:imageBuild.deployment")}</AlertDescription>
      </Alert>
      {query.isPending ? (
        <Skeleton className="h-96" aria-busy="true" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : (
        <SettingsForm key={JSON.stringify(query.data)} settings={query.data} />
      )}
    </div>
  );
}

function SettingsForm({ settings }: { settings: Settings }) {
  const { t } = useTranslation(["platform", "settings", "common", "customImages"]);
  const saved = withSwitchDefaults(settings);
  const [v, setV] = useState<ImageBuildSettingsForm>(saved);
  const errors = imageBuildSettingsErrors(v);
  const rangeErrors = switchRangeErrors(v);
  const invalid = Object.keys(errors).length > 0 || Object.keys(rangeErrors).length > 0;
  const dirty = JSON.stringify(v) !== JSON.stringify(saved);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateImageBuildSettings({ body: v }),
    invalidate: [platformKeys.imageBuild()],
    success: t("settings:saved"),
  });
  return (
    <div className="flex flex-col gap-6">
      {save.error ? <ErrorAlert error={save.error} /> : null}
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:imageBuild.limits")}</CardTitle>
          <CardDescription>{t("platform:imageBuild.limitsHelp")}</CardDescription>
        </CardHeader>
        <CardContent>
          <div className="grid gap-4 sm:grid-cols-2">
            {IMAGE_BUILD_LIMITS.map((k) => (
              <Field key={k} data-invalid={Boolean(errors[k])}>
                <FieldLabel htmlFor={`ibs-${k}`}>{t(`platform:imageBuild.fields.${k}`)}</FieldLabel>
                <Input
                  id={`ibs-${k}`}
                  type="number"
                  min={1}
                  inputMode="numeric"
                  className="tabular-nums"
                  aria-invalid={Boolean(errors[k])}
                  value={Number.isFinite(v[k]) ? v[k] : ""}
                  onChange={(e) => setV({ ...v, [k]: Number.parseInt(e.target.value, 10) })}
                />
                {errors[k] ? (
                  <FieldError>{t(`platform:imageBuild.errors.${errors[k]}`)}</FieldError>
                ) : null}
              </Field>
            ))}
          </div>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:imageBuild.platforms")}</CardTitle>
          <CardDescription>{t("platform:imageBuild.platformsHelp")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {IMAGE_BUILD_PLATFORMS.map((p) => (
              <Field key={p} orientation="horizontal">
                <Checkbox
                  id={`ibs-platform-${p}`}
                  checked={v.platforms.includes(p)}
                  onCheckedChange={(checked) =>
                    setV({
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
            {errors.platforms ? (
              <FieldError>{t(`platform:imageBuild.errors.${errors.platforms}`)}</FieldError>
            ) : null}
          </FieldGroup>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:imageBuild.floor")}</CardTitle>
          <CardDescription>{t("platform:imageBuild.floorHelp")}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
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
                  x[0] && setV({ ...v, scan_min_block_severity: x[0] as BlockThreshold })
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
                onCheckedChange={(c) => setV({ ...v, scan_block_unfixed: c })}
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
                onCheckedChange={(c) => setV({ ...v, allow_scan_waiver: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="ibs-allow-waiver">
                  {t("platform:imageBuild.allowWaiver")}
                </FieldLabel>
                <HelpTip content={t("platform:imageBuild.allowWaiverHelp")} />
              </div>
            </Field>
          </FieldGroup>
        </CardContent>
      </Card>
      <ImageBuildSwitchCards value={v} errors={rangeErrors} onChange={setV} />
      <div className="flex justify-end">
        <Button disabled={!dirty || invalid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </div>
    </div>
  );
}
