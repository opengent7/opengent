import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { POOL_TENANT } from "~/features/machines/api";
import { platformKeys, plansQuery } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Target = components["schemas"]["Target"];
type GrantKind = "tenant" | "plan";
const KINDS: GrantKind[] = ["tenant", "plan"];

type PoolGrantDialogProps = {
  targets: Target[];
  defaultTargetId?: string;
  onClose: () => void;
};

export function PoolGrantDialog({ targets, defaultTargetId, onClose }: PoolGrantDialogProps) {
  const { t } = useTranslation(["platform", "status", "common"]);
  const [initialTargetId] = useState(
    () => defaultTargetId ?? targets.find((x) => x.status === "ready")?.id ?? targets[0]?.id,
  );
  const [targetId, setTargetId] = useState(initialTargetId);
  const [kind, setKind] = useState<GrantKind>("tenant");
  const [tenantId, setTenantId] = useState<string>();
  const [planId, setPlanId] = useState<string>();
  const [error, setError] = useState<unknown>(null);
  const plans = useQuery(plansQuery());
  const planOptions = (plans.data?.items ?? []).map((x) => ({ value: x.id, label: x.name }));
  const assignee = kind === "tenant" ? tenantId : planId;
  const create = useApiMutation({
    mutationFn: () =>
      api.poolGrants.create({
        body: {
          target_id: targetId!,
          ...(kind === "tenant" ? { tenant_id: tenantId } : { plan_id: planId }),
        },
      }),
    invalidate: [platformKeys.poolGrants()],
    success: t("platform:pool.grants.saved"),
    toastError: false,
    onSuccess: onClose,
  });
  const targetAvailable = Boolean(targetId && targets.some((x) => x.id === targetId));
  const targetRemoved = Boolean(targetId && !targetAvailable);
  const loadError = kind === "tenant" ? null : plans.error;
  const dirty = Boolean(assignee) || targetId !== initialTargetId;
  const guard = useDirtyGuard({ dirty, blocked: create.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:pool.grants.addTitle")}</DialogTitle>
          <DialogDescription>{t("platform:pool.grants.addDescription")}</DialogDescription>
        </DialogHeader>
        {error ? <ErrorAlert error={error} /> : null}
        {loadError ? <ErrorAlert error={loadError} onRetry={() => void plans.refetch()} /> : null}
        <FieldGroup>
          <Field data-invalid={targetRemoved}>
            <FieldLabel>{t("platform:pool.grants.target")}</FieldLabel>
            <OptionSelect
              label={t("platform:pool.grants.target")}
              value={targetAvailable ? targetId : undefined}
              placeholder={t("platform:pool.grants.selectTarget")}
              options={targets.map((x) => ({
                value: x.id,
                label:
                  x.status === "ready" ? x.name : `${x.name} (${t(`status:target.${x.status}`)})`,
              }))}
              onChange={setTargetId}
            />
            {targetRemoved ? (
              <FieldError>{t("platform:pool.grants.targetUnavailable")}</FieldError>
            ) : null}
          </Field>
          <Field>
            <FieldLabel>{t("platform:pool.grants.kind")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("platform:pool.grants.kind")}
              value={[kind]}
              onValueChange={(v) => {
                if (v[0] === "tenant" || v[0] === "plan") setKind(v[0]);
              }}
            >
              {KINDS.map((k) => (
                <ToggleGroupItem key={k} value={k}>
                  {t(`platform:pool.grants.kinds.${k}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <FieldDescription>{t(`platform:pool.grants.kindHelp.${kind}`)}</FieldDescription>
          </Field>
          <Field>
            <FieldLabel>{t(`platform:pool.grants.kinds.${kind}`)}</FieldLabel>
            {kind === "tenant" ? (
              <TenantPicker
                label={t("platform:pool.grants.kinds.tenant")}
                value={tenantId}
                onChange={setTenantId}
                filter={(x) => x.slug !== POOL_TENANT}
                optionLabel={(x) => `${x.name} (${x.slug})`}
                placeholder={t("platform:pool.grants.selectTenant")}
              />
            ) : (
              <OptionSelect
                label={t("platform:pool.grants.kinds.plan")}
                value={planId}
                options={planOptions}
                onChange={setPlanId}
                disabled={plans.isPending}
                placeholder={t("platform:pool.grants.selectPlan")}
              />
            )}
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={create.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!targetAvailable || !assignee || create.isPending}
            onClick={() => {
              setError(null);
              create.mutate(undefined, { onError: setError });
            }}
          >
            {create.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("platform:pool.grants.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
