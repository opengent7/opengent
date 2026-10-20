import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { POOL_TENANT } from "~/features/machines/api";
import { allTenantsQuery, platformKeys, plansQuery } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Target = components["schemas"]["Target"];
type GrantKind = "tenant" | "plan";
const KINDS: GrantKind[] = ["tenant", "plan"];

type PoolGrantDialogProps = {
  targets: Target[];
  /** 从机器行打开时预选的机器。 */
  defaultTargetId?: string;
  onClose: () => void;
};

/** 新增资源池分配：选择机器，再选择租户或套餐（二选一；分配给套餐时该套餐下的全部租户可用）。 */
export function PoolGrantDialog({ targets, defaultTargetId, onClose }: PoolGrantDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [targetId, setTargetId] = useState(defaultTargetId ?? targets[0]?.id);
  const [kind, setKind] = useState<GrantKind>("tenant");
  const [tenantId, setTenantId] = useState<string>();
  const [planId, setPlanId] = useState<string>();
  const [error, setError] = useState<unknown>(null);
  const tenants = useQuery(allTenantsQuery());
  const plans = useQuery(plansQuery());
  const tenantOptions = (tenants.data ?? [])
    .filter((x) => x.slug !== POOL_TENANT)
    .map((x) => ({ value: x.id, label: `${x.name} (${x.slug})` }));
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
    onSuccess: onClose,
  });
  const loadError = kind === "tenant" ? tenants.error : plans.error;

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:pool.grants.addTitle")}</DialogTitle>
          <DialogDescription>{t("platform:pool.grants.addDescription")}</DialogDescription>
        </DialogHeader>
        {error ? <ErrorAlert error={error} /> : null}
        {loadError ? <ErrorAlert error={loadError} /> : null}
        <FieldGroup>
          <Field>
            <FieldLabel>{t("platform:pool.grants.target")}</FieldLabel>
            <OptionSelect
              label={t("platform:pool.grants.target")}
              value={targetId}
              options={targets.map((x) => ({ value: x.id, label: x.name }))}
              onChange={setTargetId}
            />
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
              <OptionSelect
                label={t("platform:pool.grants.kinds.tenant")}
                value={tenantId}
                options={tenantOptions}
                onChange={setTenantId}
                disabled={tenants.isPending}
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
          <Button variant="ghost" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!targetId || !assignee || create.isPending}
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
    </Dialog>
  );
}
