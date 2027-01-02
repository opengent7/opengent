import { useQuery } from "@tanstack/react-query";
import { LockIcon, TriangleAlertIcon } from "~/components/icons";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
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
  switchesEqual,
  switchesOf,
  type TenantImageSwitches,
} from "~/features/custom-images/switches";
import { useImageWriteBlocked } from "~/features/custom-images/useImageAccess";
import { useApiMutation } from "~/hooks/useApiMutation";

export type PolicyState = TenantImagePolicy & TenantImageSwitches;

export function toPolicyState(v: TenantImagePolicyView): PolicyState {
  return {
    require_project_approval: v.require_project_approval,
    scan_block_severity: v.scan_block_severity,
    scan_block_unfixed: v.scan_block_unfixed,
    allow_scan_waiver: v.allow_scan_waiver,
    ...switchesOf(v),
  };
}

export function policyStateEquals(a: PolicyState, b: PolicyState): boolean {
  return (
    a.require_project_approval === b.require_project_approval &&
    a.scan_block_severity === b.scan_block_severity &&
    a.scan_block_unfixed === b.scan_block_unfixed &&
    a.allow_scan_waiver === b.allow_scan_waiver &&
    switchesEqual(a, b)
  );
}

function policyViewKey(v: TenantImagePolicyView): string {
  return [
    v.require_project_approval,
    v.scan_block_severity,
    v.scan_block_unfixed,
    v.allow_scan_waiver,
    v.build_before_approval,
    v.secret_scan_scope,
    v.verification_mode,
    v.require_tenant_image_verification,
    v.blocked_runtime_action,
    v.blocked_runtime_grace_hours,
    v.upgrade_when_image_not_ready,
    v.revision_rollout,
    v.platform_floor.block_severity,
    v.platform_floor.block_unfixed,
    v.platform_floor.allow_waiver,
    v.switch_floor.verification_min_mode,
    v.switch_floor.allow_blocked_runtime_stay,
    v.switch_floor.blocked_runtime_max_grace_hours,
  ].join("|");
}

export function clampPolicyState(view: TenantImagePolicyView): PolicyState {
  return clampSwitchesToFloor(
    clampToFloor(toPolicyState(view), view.platform_floor),
    view.switch_floor,
  );
}

export function policyFormValid(p: PolicyState, view: TenantImagePolicyView): boolean {
  return (
    p.blocked_runtime_action !== "fallback" ||
    graceHoursValid(p.blocked_runtime_grace_hours, view.switch_floor)
  );
}

export function policyBodyForSubmit(p: PolicyState, view: TenantImagePolicyView): PolicyState {
  if (
    p.blocked_runtime_action !== "fallback" &&
    !graceHoursValid(p.blocked_runtime_grace_hours, view.switch_floor)
  ) {
    return {
      ...p,
      blocked_runtime_grace_hours: clampSwitchesToFloor(switchesOf(view), view.switch_floor)
        .blocked_runtime_grace_hours,
    };
  }
  return p;
}

type ImagePolicyFieldsProps = {
  view: TenantImagePolicyView;
  value: PolicyState;
  writeBlocked: boolean;
  onChange: (next: PolicyState) => void;
};

export function ImagePolicyFields({
  view,
  value: p,
  writeBlocked,
  onChange,
}: ImagePolicyFieldsProps) {
  const { t } = useTranslation("customImages");
  const floor = view.platform_floor;
  const saved = toPolicyState(view);
  const clamped = clampPolicyState(view);
  const wasClamped = !policyStateEquals(clamped, saved);
  const rawSwitches = switchesOf(view);
  const switchesClamped = !switchesEqual(
    clampSwitchesToFloor(rawSwitches, view.switch_floor),
    rawSwitches,
  );

  return (
    <FieldGroup>
      <ImageReadOnlyNote />
      {wasClamped ? (
        <Alert data-testid="image-policy-clamped-notice">
          <TriangleAlertIcon className="text-warning-foreground" />
          <AlertTitle>{t("imagePolicy.clampedNoticeTitle")}</AlertTitle>
          <AlertDescription>{t("imagePolicy.clampedNoticeDescription")}</AlertDescription>
        </Alert>
      ) : null}
      <Field orientation="horizontal">
        <Switch
          id="image-policy-approval"
          checked={p.require_project_approval}
          disabled={writeBlocked}
          onCheckedChange={(c) => onChange({ ...p, require_project_approval: c })}
        />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="image-policy-approval">
            {t("imagePolicy.requireApproval")}
          </FieldLabel>
          <HelpTip content={t("imagePolicy.requireApprovalHelp")} />
        </div>
      </Field>
      <Field>
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("imagePolicy.threshold")}</FieldLabel>
            <HelpTip content={t("imagePolicy.thresholdHelp")} />
          </div>
          {floor.block_severity !== "NONE" ? (
            <Badge variant="outline" className="text-xs font-normal text-muted-foreground">
              <LockIcon data-icon="inline-start" />
              {t("imagePolicy.floorThresholdBadge", {
                threshold: t(`imagePolicy.thresholds.${floor.block_severity}`),
              })}
            </Badge>
          ) : null}
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("imagePolicy.threshold")}
          value={[p.scan_block_severity]}
          disabled={writeBlocked}
          onValueChange={(v) =>
            v[0] && onChange({ ...p, scan_block_severity: v[0] as BlockThreshold })
          }
        >
          {BLOCK_THRESHOLDS.map((x) => {
            const allowed = thresholdAllowed(x, floor.block_severity);
            return (
              <ToggleGroupItem
                key={x}
                value={x}
                disabled={!allowed || writeBlocked}
                title={allowed ? undefined : t("imagePolicy.belowFloor")}
              >
                {t(`imagePolicy.thresholds.${x}`)}
              </ToggleGroupItem>
            );
          })}
        </ToggleGroup>
      </Field>
      <FloorSwitch
        id="image-policy-unfixed"
        label={t("imagePolicy.unfixed")}
        help={t("imagePolicy.unfixedHelp")}
        checked={p.scan_block_unfixed}
        locked={floor.block_unfixed}
        disabled={writeBlocked}
        onChange={(c) => onChange({ ...p, scan_block_unfixed: c })}
      />
      <FloorSwitch
        id="image-policy-waiver"
        label={t("imagePolicy.waiver")}
        help={t("imagePolicy.waiverHelp")}
        checked={p.allow_scan_waiver}
        locked={!floor.allow_waiver}
        disabled={writeBlocked}
        onChange={(c) => onChange({ ...p, allow_scan_waiver: c })}
      />
      <ImageSwitchesFields
        value={p}
        savedSecretScanScope={saved.secret_scan_scope}
        requireProjectApproval={p.require_project_approval}
        floor={view.switch_floor}
        disabled={writeBlocked}
        defaultOpen={switchesClamped}
        onChange={(patch) => onChange({ ...p, ...patch })}
      />
    </FieldGroup>
  );
}

type ImagePolicyCardProps = {
  tenant: string;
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
          key={policyViewKey(query.data)}
          tenant={tenant}
          view={query.data}
          onDirtyChange={onDirtyChange}
        />
      )}
    </Card>
  );
}

type PolicyFormProps = {
  tenant: string;
  view: TenantImagePolicyView;
  onDirtyChange?: (dirty: boolean) => void;
};

function PolicyForm({ tenant, view, onDirtyChange }: PolicyFormProps) {
  const { t } = useTranslation(["customImages", "common", "settings"]);
  const saved = toPolicyState(view);
  const writeBlocked = useImageWriteBlocked();
  const [p, setP] = useState(() => clampPolicyState(view));
  const [error, setError] = useState<unknown>(null);
  const dirty = !policyStateEquals(p, saved);
  const [baseline, setBaseline] = useState<PolicyState>(() => p);
  const unsaved = !policyStateEquals(p, baseline);
  useEffect(() => {
    onDirtyChange?.(unsaved);
    return () => onDirtyChange?.(false);
  }, [onDirtyChange, unsaved]);
  const valid = policyFormValid(p, view);
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.setImagePolicy({ path: { tenant }, body: policyBodyForSubmit(p, view) }),
    invalidate: [customImageKeys.policy(tenant)],
    success: t("settings:saved"),
    toastError: false,
    onSuccess: () => setBaseline(p),
  });
  return (
    <>
      <CardContent className="flex flex-col gap-4">
        {error ? <ErrorAlert error={error} message={imageErrorMessage(error, "policy")} /> : null}
        <ImagePolicyFields view={view} value={p} writeBlocked={writeBlocked} onChange={setP} />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || !valid || writeBlocked || save.isPending}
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
      <div className="flex flex-wrap items-center gap-2">
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor={id}>{label}</FieldLabel>
          <HelpTip content={help} />
        </div>
        {locked ? (
          <Badge variant="outline" className="text-xs font-normal text-muted-foreground">
            <LockIcon data-icon="inline-start" />
            {t("imagePolicy.lockedByFloor")}
          </Badge>
        ) : null}
      </div>
    </Field>
  );
}
