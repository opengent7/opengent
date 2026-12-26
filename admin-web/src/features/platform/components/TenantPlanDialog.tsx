import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { configKeys } from "~/features/config/api";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys, plansQuery } from "~/features/platform/api";
import {
  PlanQuotasForm,
  type PlanQuotas,
  planQuotasValid,
} from "~/features/platform/components/PlanQuotasForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Tenant = components["schemas"]["Tenant"];
type TenantPlanDialogProps = { tenant: Tenant; onClose: () => void };

export function TenantPlanDialog({ tenant, onClose }: TenantPlanDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const plans = useQuery(plansQuery());
  const [plan, setPlan] = useState(tenant.plan_id);
  const [overrides, setOverrides] = useState<PlanQuotas>(tenant.quota_overrides);
  const [error, setError] = useState<unknown>(null);
  const defaults = plans.data?.items.find((p) => p.id === plan)?.default_quotas;
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.setPlan({
        path: { tenant: tenant.id },
        body: { plan_id: plan, quota_overrides: overrides },
      }),
    invalidate: [
      platformKeys.tenants(),
      tenantKeys.detail(tenant.slug),
      configKeys.quotas(tenant.slug),
    ],
    success: t("platform:tenants.planSaved"),
    onSuccess: onClose,
    toastError: false,
  });
  const dirty =
    plan !== tenant.plan_id || JSON.stringify(overrides) !== JSON.stringify(tenant.quota_overrides);
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("platform:tenants.planTitle", { name: tenant.name })}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field className="w-64">
            <FieldLabel>{t("platform:tenants.plan")}</FieldLabel>
            <OptionSelect
              label={t("platform:tenants.plan")}
              value={plan}
              options={(plans.data?.items ?? []).map((p) => ({ value: p.id, label: p.name }))}
              onChange={setPlan}
            />
          </Field>
          <Field>
            <FieldLabel>{t("platform:tenants.overrides")}</FieldLabel>
            <PlanQuotasForm
              idPrefix="tenant-override"
              value={overrides}
              onChange={setOverrides}
              placeholders={defaults}
            />
            <FieldDescription>{t("platform:tenants.overridesHelp")}</FieldDescription>
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!planQuotasValid(overrides) || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
