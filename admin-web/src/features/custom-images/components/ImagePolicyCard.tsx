import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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
import { PolicySummary } from "~/features/custom-images/components/PolicySummary";
import { imageErrorMessage } from "~/features/custom-images/errors";
import {
  BLOCK_THRESHOLDS,
  type BlockThreshold,
  clampToFloor,
  thresholdAllowed,
} from "~/features/custom-images/scan";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImagePolicyCardProps = { tenant: string };

/**
 * 租户镜像策略（plan-custom-images.md 3.1、6.1）：项目自用镜像修订是否需要审批、扫描的阻断阈值、是否阻断无修复版本的漏洞、
 * 是否允许豁免。平台下限由超级管理员设置，比下限宽松的选项不可选（服务端同样拒绝），并显示叠加后实际执行的策略。
 */
export function ImagePolicyCard({ tenant }: ImagePolicyCardProps) {
  const { t } = useTranslation("customImages");
  const query = useQuery(imagePolicyQuery(tenant));
  return (
    <Card className="max-w-2xl" role="region" aria-label={t("imagePolicy.title")}>
      <CardHeader>
        <CardTitle>{t("imagePolicy.title")}</CardTitle>
        <CardDescription>{t("imagePolicy.description")}</CardDescription>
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
        <PolicyForm key={JSON.stringify(query.data)} tenant={tenant} view={query.data} />
      )}
    </Card>
  );
}

function toPolicy(v: TenantImagePolicyView): TenantImagePolicy {
  return {
    require_project_approval: v.require_project_approval,
    scan_block_severity: v.scan_block_severity,
    scan_block_unfixed: v.scan_block_unfixed,
    allow_scan_waiver: v.allow_scan_waiver,
  };
}

type PolicyFormProps = { tenant: string; view: TenantImagePolicyView };

function PolicyForm({ tenant, view }: PolicyFormProps) {
  const { t } = useTranslation(["customImages", "common", "settings"]);
  const floor = view.platform_floor;
  const saved = toPolicy(view);
  const [p, setP] = useState(() => clampToFloor(saved, floor));
  const [error, setError] = useState<unknown>(null);
  const dirty = JSON.stringify(p) !== JSON.stringify(saved);
  const save = useApiMutation({
    mutationFn: () => api.tenants.setImagePolicy({ path: { tenant }, body: p }),
    invalidate: [customImageKeys.policy(tenant)],
    success: t("settings:saved"),
    error: (err) => imageErrorMessage(err, "policy"),
  });
  return (
    <>
      <CardContent>
        <FieldGroup>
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
              onCheckedChange={(c) => setP({ ...p, require_project_approval: c })}
            />
            <FieldContent>
              <FieldLabel htmlFor="image-policy-approval">
                {t("customImages:imagePolicy.requireApproval")}
              </FieldLabel>
              <FieldDescription>
                {t("customImages:imagePolicy.requireApprovalHelp")}
              </FieldDescription>
            </FieldContent>
          </Field>
          <Field>
            <FieldLabel>{t("customImages:imagePolicy.threshold")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("customImages:imagePolicy.threshold")}
              value={[p.scan_block_severity]}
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
            <FieldDescription>{t("customImages:imagePolicy.thresholdHelp")}</FieldDescription>
          </Field>
          <FloorSwitch
            id="image-policy-unfixed"
            label={t("customImages:imagePolicy.unfixed")}
            help={t("customImages:imagePolicy.unfixedHelp")}
            checked={p.scan_block_unfixed}
            locked={floor.block_unfixed}
            onChange={(c) => setP({ ...p, scan_block_unfixed: c })}
          />
          <FloorSwitch
            id="image-policy-waiver"
            label={t("customImages:imagePolicy.waiver")}
            help={t("customImages:imagePolicy.waiverHelp")}
            checked={p.allow_scan_waiver}
            locked={!floor.allow_waiver}
            onChange={(c) => setP({ ...p, allow_scan_waiver: c })}
          />
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button
          disabled={!dirty || save.isPending}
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
  /** 平台下限要求当前取值（不能改为更宽松的一方）。 */
  locked: boolean;
  onChange: (checked: boolean) => void;
};

function FloorSwitch({ id, label, help, checked, locked, onChange }: FloorSwitchProps) {
  const { t } = useTranslation("customImages");
  return (
    <Field orientation="horizontal" data-disabled={locked || undefined}>
      <Switch id={id} checked={checked} disabled={locked} onCheckedChange={onChange} />
      <FieldContent>
        <FieldLabel htmlFor={id}>{label}</FieldLabel>
        <FieldDescription>
          {help}
          {locked ? ` ${t("imagePolicy.lockedByFloor")}` : null}
        </FieldDescription>
      </FieldContent>
    </Field>
  );
}
