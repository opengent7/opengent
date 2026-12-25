import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PackageOpenIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { platformKeys, plansQuery } from "~/features/platform/api";
import { PlanQuotasForm, planQuotasValid } from "~/features/platform/components/PlanQuotasForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Plan = components["schemas"]["Plan"];

export function PlansPage() {
  const { t } = useTranslation(["platform", "nav"]);
  const query = useQuery(plansQuery());
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.plans")} />
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : query.data.items.length === 0 ? (
        <Empty className="min-h-64 border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <PackageOpenIcon />
            </EmptyMedia>
            <EmptyTitle>{t("platform:plans.empty")}</EmptyTitle>
            <EmptyDescription>{t("platform:plans.emptyDescription")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        query.data.items.map((p) => <PlanCard key={`${p.id}:${JSON.stringify(p)}`} plan={p} />)
      )}
    </div>
  );
}

type PlanCardProps = { plan: Plan };

function PlanCard({ plan }: PlanCardProps) {
  const { t } = useTranslation(["platform", "common", "config"]);
  const [name, setName] = useState(plan.name);
  const [maxProjects, setMaxProjects] = useState<number | undefined>(
    plan.max_projects ? plan.max_projects : undefined,
  );
  const [quotas, setQuotas] = useState(plan.default_quotas);
  const [selfService, setSelfService] = useState(plan.self_service ?? false);
  const [allowSaasSandbox, setAllowSaasSandbox] = useState(plan.allow_saas_sandbox ?? false);
  const [allowRelay, setAllowRelay] = useState(plan.allow_relay ?? false);
  const dirty =
    selfService !== (plan.self_service ?? false) ||
    allowSaasSandbox !== (plan.allow_saas_sandbox ?? false) ||
    allowRelay !== (plan.allow_relay ?? false) ||
    name !== plan.name ||
    (maxProjects ?? 0) !== (plan.max_projects ?? 0) ||
    JSON.stringify(quotas) !== JSON.stringify(plan.default_quotas);
  const nameValid = name.trim() !== "";
  const maxProjectsValid =
    maxProjects === undefined || (Number.isInteger(maxProjects) && maxProjects >= 0);
  const valid = nameValid && maxProjectsValid && planQuotasValid(quotas);
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.updatePlan({
        path: { plan: plan.id },
        body: {
          name: name.trim(),
          max_projects: maxProjects ?? 0,
          default_quotas: quotas,
          self_service: selfService,
          allow_saas_sandbox: allowSaasSandbox,
          allow_relay: allowRelay,
        },
      }),
    invalidate: [platformKeys.plans(), platformKeys.tenants()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) => queryKey[2] === "detail" || queryKey[2] === "quotas",
      },
    ],
    success: t("platform:plans.saved"),
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          {plan.name}
          <span className="font-mono text-xs font-normal text-muted-foreground">{plan.key}</span>
          {plan.is_default ? <Badge>{t("platform:plans.default")}</Badge> : null}
        </CardTitle>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="grid gap-3 sm:grid-cols-4">
            <Field className="sm:col-span-2" data-invalid={!nameValid}>
              <FieldLabel htmlFor={`plan-${plan.id}-name`}>{t("platform:plans.name")}</FieldLabel>
              <Input
                id={`plan-${plan.id}-name`}
                maxLength={100}
                aria-invalid={!nameValid}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
              {!nameValid ? <FieldError>{t("config:validation.required")}</FieldError> : null}
            </Field>
            <Field data-invalid={!maxProjectsValid}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor={`plan-${plan.id}-projects`}>
                  {t("platform:plans.maxProjects")}
                </FieldLabel>
                <HelpTip content={t("platform:plans.maxProjectsHelp")} />
              </div>
              <Input
                id={`plan-${plan.id}-projects`}
                type="number"
                min={0}
                aria-invalid={!maxProjectsValid}
                value={maxProjects ?? ""}
                placeholder={t("config:quotas.unlimited")}
                onChange={(e) =>
                  setMaxProjects(e.target.value === "" ? undefined : Number(e.target.value))
                }
              />
              {!maxProjectsValid ? <FieldError>{t("config:quotas.invalid")}</FieldError> : null}
            </Field>
          </div>
          <PlanQuotasForm idPrefix={`plan-${plan.id}`} value={quotas} onChange={setQuotas} />
          <Field orientation="horizontal">
            <FieldLabel htmlFor={`plan-${plan.id}-self-service`}>
              {t("platform:plans.selfService")}
            </FieldLabel>
            <Switch
              id={`plan-${plan.id}-self-service`}
              checked={selfService}
              onCheckedChange={setSelfService}
            />
          </Field>
          <Field orientation="horizontal">
            <div className="flex flex-auto items-center gap-1.5">
              <FieldLabel htmlFor={`plan-${plan.id}-allow-saas-sandbox`}>
                {t("platform:plans.allowSaasSandbox")}
              </FieldLabel>
              <HelpTip content={t("platform:plans.allowSaasSandboxHelp")} />
            </div>
            <Switch
              id={`plan-${plan.id}-allow-saas-sandbox`}
              checked={allowSaasSandbox}
              onCheckedChange={setAllowSaasSandbox}
            />
          </Field>
          <Field orientation="horizontal">
            <div className="flex flex-auto items-center gap-1.5">
              <FieldLabel htmlFor={`plan-${plan.id}-allow-relay`}>
                {t("platform:plans.allowRelay")}
              </FieldLabel>
              <HelpTip content={t("platform:plans.allowRelayHelp")} />
            </div>
            <Switch
              id={`plan-${plan.id}-allow-relay`}
              checked={allowRelay}
              onCheckedChange={setAllowRelay}
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button disabled={!dirty || !valid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
