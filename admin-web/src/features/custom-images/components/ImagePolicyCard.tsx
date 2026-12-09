import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  customImageKeys,
  imagePolicyQuery,
  type TenantImagePolicy,
  type TenantImagePolicyView,
} from "~/features/custom-images/api";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import { ImageSwitchesFields } from "~/features/custom-images/components/ImageSwitchesFields";
import { PolicySummary } from "~/features/custom-images/components/PolicySummary";
import { imageErrorMessage } from "~/features/custom-images/errors";
import {
  BLOCK_THRESHOLDS,
  type BlockThreshold,
  clampToFloor,
  thresholdAllowed,
} from "~/features/custom-images/scan";
import {
  clampSwitchesToFloor,
  graceHoursValid,
  switchesOf,
  type TenantImageSwitches,
} from "~/features/custom-images/switches";
import { useImageReadOnly } from "~/features/custom-images/useImageAccess";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImagePolicyCardProps = {
  tenant: string;
  /** 表单是否存在未保存修改（用于外层抽屉的草稿保护）。 */
  onDirtyChange?: (dirty: boolean) => void;
};

export function ImagePolicyCard({ tenant, onDirtyChange }: ImagePolicyCardProps) {
  const { t } = useTranslation("customImages");
  const query = useQuery(imagePolicyQuery(tenant));
  return (
    <Card role="region" aria-label={t("imagePolicy.title")}>
      <CardHeader>
        <CardTitle>{t("imagePolicy.title")}</CardTitle>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-48" aria-busy="true" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} />
        </CardContent>
      ) : (
        <PolicyForm
          key={JSON.stringify(query.data)}
          tenant={tenant}
          view={query.data}
          onDirtyChange={onDirtyChange}
        />
      )}
    </Card>
  );
}

type PolicyState = TenantImagePolicy & TenantImageSwitches;

function toPolicy(v: TenantImagePolicyView): PolicyState {
  return {
    require_project_approval: v.require_project_approval,
    scan_block_severity: v.scan_block_severity,
    scan_block_unfixed: v.scan_block_unfixed,
    allow_scan_waiver: v.allow_scan_waiver,
    ...switchesOf(v),
  };
}

type PolicyFormProps = {
  tenant: string;
  view: TenantImagePolicyView;
  onDirtyChange?: (dirty: boolean) => void;
};

function PolicyForm({ tenant, view, onDirtyChange }: PolicyFormProps) {
  const { t } = useTranslation(["customImages", "common", "settings"]);
  const floor = view.platform_floor;
  const saved = toPolicy(view);
  const readOnly = useImageReadOnly();
  const [p, setP] = useState(() =>
    clampSwitchesToFloor(clampToFloor(saved, floor), view.switch_floor),
  );
  const [error, setError] = useState<unknown>(null);
  const dirty = JSON.stringify(p) !== JSON.stringify(saved);
  // 未保存修改以「打开时（已按平台底线收敛）的表单值」为基线，保存成功后更新基线。
  const [baseline, setBaseline] = useState(() => JSON.stringify(p));
  const unsaved = JSON.stringify(p) !== baseline;
  useEffect(() => {
    onDirtyChange?.(unsaved);
    return () => onDirtyChange?.(false);
  }, [onDirtyChange, unsaved]);
  const valid = graceHoursValid(p.blocked_runtime_grace_hours, view.switch_floor);
  const save = useApiMutation({
    mutationFn: () => api.tenants.setImagePolicy({ path: { tenant }, body: p }),
    invalidate: [customImageKeys.policy(tenant)],
    success: t("settings:saved"),
    error: (err) => imageErrorMessage(err, "policy"),
    onSuccess: () => setBaseline(JSON.stringify(p)),
  });
  return (
    <>
      <CardContent>
        <FieldGroup>
          <ImageReadOnlyNote />
          {error ? <ErrorAlert error={error} message={imageErrorMessage(error, "policy")} /> : null}
          <Alert>
            <AlertTitle>{t("customImages:imagePolicy.floorTitle")}</AlertTitle>
            <AlertDescription>
              <p>
                {t("customImages:imagePolicy.floorHelp")} <PolicySummary policy={floor} />
              </p>
              <p>
                {t("customImages:imagePolicy.effective")} <PolicySummary policy={view.effective} />
              </p>
            </AlertDescription>
          </Alert>
          <Field orientation="horizontal">
            <Switch
              id="image-policy-approval"
              checked={p.require_project_approval}
              disabled={readOnly}
              onCheckedChange={(c) => setP({ ...p, require_project_approval: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="image-policy-approval">
                {t("customImages:imagePolicy.requireApproval")}
              </FieldLabel>
              <HelpTip content={t("customImages:imagePolicy.requireApprovalHelp")} />
            </div>
          </Field>
          <Field>
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("customImages:imagePolicy.threshold")}</FieldLabel>
              <HelpTip content={t("customImages:imagePolicy.thresholdHelp")} />
            </div>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("customImages:imagePolicy.threshold")}
              value={[p.scan_block_severity]}
              disabled={readOnly}
              onValueChange={(v) =>
                v[0] && setP({ ...p, scan_block_severity: v[0] as BlockThreshold })
              }
            >
              {BLOCK_THRESHOLDS.map((x) => {
                const allowed = thresholdAllowed(x, floor.block_severity);
                return (
                  <ToggleGroupItem
                    key={x}
                    value={x}
                    disabled={!allowed}
                    title={allowed ? undefined : t("customImages:imagePolicy.belowFloor")}
                  >
                    {t(`customImages:imagePolicy.thresholds.${x}`)}
                  </ToggleGroupItem>
                );
              })}
            </ToggleGroup>
          </Field>
          <FloorSwitch
            id="image-policy-unfixed"
            label={t("customImages:imagePolicy.unfixed")}
            help={t("customImages:imagePolicy.unfixedHelp")}
            checked={p.scan_block_unfixed}
            locked={floor.block_unfixed}
            disabled={readOnly}
            onChange={(c) => setP({ ...p, scan_block_unfixed: c })}
          />
          <FloorSwitch
            id="image-policy-waiver"
            label={t("customImages:imagePolicy.waiver")}
            help={t("customImages:imagePolicy.waiverHelp")}
            checked={p.allow_scan_waiver}
            locked={!floor.allow_waiver}
            disabled={readOnly}
            onChange={(c) => setP({ ...p, allow_scan_waiver: c })}
          />
          <ImageSwitchesFields
            value={p}
            floor={view.switch_floor}
            effective={view.effective_switches}
            disabled={readOnly}
            onChange={(patch) => setP({ ...p, ...patch })}
          />
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || !valid || readOnly || save.isPending}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}

type FloorSwitchProps = {
  id: string;
  label: string;
  help: string;
  checked: boolean;
  locked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
};

function FloorSwitch({ id, label, help, checked, locked, disabled, onChange }: FloorSwitchProps) {
  const { t } = useTranslation("customImages");
  return (
    <Field orientation="horizontal" data-disabled={locked || disabled || undefined}>
      <Switch id={id} checked={checked} disabled={locked || disabled} onCheckedChange={onChange} />
      {locked ? (
        <FieldContent>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor={id}>{label}</FieldLabel>
            <HelpTip content={help} />
          </div>
          <FieldDescription>{t("imagePolicy.lockedByFloor")}</FieldDescription>
        </FieldContent>
      ) : (
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor={id}>{label}</FieldLabel>
          <HelpTip content={help} />
        </div>
      )}
    </Field>
  );
}
