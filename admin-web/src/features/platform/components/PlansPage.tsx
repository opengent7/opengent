import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PackageOpenIcon, RotateCcwIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { PageHeader } from "~/components/PageHeader";
import { SearchInput } from "~/components/SearchInput";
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
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { platformKeys, plansQuery } from "~/features/platform/api";
import {
  PLAN_QUOTA_KEYS,
  PlanQuotasForm,
  planQuotasValid,
} from "~/features/platform/components/PlanQuotasForm";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useRowWindow } from "~/hooks/useRowWindow";
import { formatNumber } from "~/lib/format";

type Plan = components["schemas"]["Plan"];

const INLINE_PLANS_LIMIT = 6;
const PLAN_ROW_HEIGHT = 56;
const PLAN_VIEWPORT_HEIGHT = 560;

function planQuotasEqual(a: Plan["default_quotas"], b: Plan["default_quotas"]): boolean {
  for (const key of PLAN_QUOTA_KEYS) {
    if (a[key] !== b[key]) return false;
  }
  return true;
}

function planEquals(a: Plan, b: Plan): boolean {
  if (a === b) return true;
  return (
    a.id === b.id &&
    a.key === b.key &&
    a.name === b.name &&
    (a.max_projects ?? 0) === (b.max_projects ?? 0) &&
    Boolean(a.is_default) === Boolean(b.is_default) &&
    Boolean(a.self_service) === Boolean(b.self_service) &&
    Boolean(a.allow_saas_sandbox) === Boolean(b.allow_saas_sandbox) &&
    Boolean(a.allow_relay) === Boolean(b.allow_relay) &&
    planQuotasEqual(a.default_quotas, b.default_quotas)
  );
}

export function PlansPage() {
  const { t } = useTranslation(["platform", "nav"]);
  const query = useQuery(plansQuery());
  const items = query.data?.items ?? [];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.plans")} />
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : items.length === 0 ? (
        <Empty className="min-h-64 border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <PackageOpenIcon />
            </EmptyMedia>
            <EmptyTitle>{t("platform:plans.empty")}</EmptyTitle>
            <EmptyDescription>{t("platform:plans.emptyDescription")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : items.length <= INLINE_PLANS_LIMIT ? (
        items.map((p) => <PlanCard key={p.id} plan={p} />)
      ) : (
        <PlansWindowedTable plans={items} />
      )}
    </div>
  );
}

function PlansWindowedTable({ plans }: { plans: Plan[] }) {
  const { t } = useTranslation(["platform", "common", "config"]);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const [editingPlanId, setEditingPlanId] = useState<string | null>(null);
  const needle = deferredSearch.trim().toLowerCase();
  const filteredPlans = needle
    ? plans.filter(
        (p) => p.name.toLowerCase().includes(needle) || p.key.toLowerCase().includes(needle),
      )
    : plans;
  const {
    range: planRows,
    ref: scroller,
    enabled: virtualize,
    scrollToRow,
  } = useRowWindow<HTMLDivElement>(filteredPlans.length, PLAN_ROW_HEIGHT, PLAN_VIEWPORT_HEIGHT, 20);
  const visiblePlans = filteredPlans.slice(planRows.startIndex, planRows.endIndex);
  const editingPlan = editingPlanId ? (plans.find((p) => p.id === editingPlanId) ?? null) : null;

  const resetSearch = () => {
    scrollToRow(0);
    setSearchText("");
  };

  return (
    <>
      <Card>
        <CardContent className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              value={searchText}
              onChange={(next) => {
                scrollToRow(0);
                setSearchText(next);
              }}
              placeholder={t("common:search.placeholderGeneric")}
            />
            {searchText.trim() ? (
              <Button variant="ghost" size="sm" onClick={resetSearch}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
          <div className="overflow-x-auto">
            <Table
              containerRef={scroller}
              containerClassName={virtualize ? "max-h-[560px] overflow-y-auto" : undefined}
            >
              <TableHeader className={virtualize ? "sticky top-0 z-10 bg-muted" : undefined}>
                <TableRow>
                  <TableHead>{t("platform:plans.name")}</TableHead>
                  <TableHead>{t("platform:quotaKeys.instances")}</TableHead>
                  <TableHead>{t("platform:plans.maxProjects")}</TableHead>
                  <TableHead className="w-28 text-right">{t("common:table.actions")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {filteredPlans.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={4} className="py-6 text-center">
                      <div className="flex flex-col items-center gap-2 text-xs text-muted-foreground">
                        <span>{t("common:table.noMatch")}</span>
                        <Button variant="outline" size="sm" onClick={resetSearch}>
                          {t("common:actions.resetFilters")}
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ) : null}
                {planRows.topSpacer > 0 ? (
                  <tr aria-hidden="true" data-slot="table-spacer">
                    <td colSpan={4} style={{ height: planRows.topSpacer, padding: 0, border: 0 }} />
                  </tr>
                ) : null}
                {visiblePlans.map((plan) => (
                  <TableRow
                    key={plan.id}
                    data-testid={`plan-row-${plan.id}`}
                    style={virtualize ? { height: PLAN_ROW_HEIGHT } : undefined}
                  >
                    <TableCell>
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium text-foreground">{plan.name}</span>
                        <span className="font-mono text-xs text-muted-foreground">{plan.key}</span>
                        {plan.is_default ? <Badge>{t("platform:plans.default")}</Badge> : null}
                      </div>
                    </TableCell>
                    <TableCell className="tabular-nums text-muted-foreground">
                      {plan.default_quotas.instances !== undefined &&
                      plan.default_quotas.instances > 0
                        ? formatNumber(plan.default_quotas.instances)
                        : t("config:quotas.unlimited")}
                    </TableCell>
                    <TableCell className="tabular-nums text-muted-foreground">
                      {plan.max_projects && plan.max_projects > 0
                        ? formatNumber(plan.max_projects)
                        : t("config:quotas.unlimited")}
                    </TableCell>
                    <TableCell className="text-right">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        onClick={() => setEditingPlanId(plan.id)}
                      >
                        {t("common:actions.edit")}
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
                {planRows.bottomSpacer > 0 ? (
                  <tr aria-hidden="true" data-slot="table-spacer">
                    <td
                      colSpan={4}
                      style={{ height: planRows.bottomSpacer, padding: 0, border: 0 }}
                    />
                  </tr>
                ) : null}
              </TableBody>
            </Table>
          </div>
        </CardContent>
      </Card>
      {editingPlan ? (
        <PlanEditorSheet
          key={editingPlan.id}
          plan={editingPlan}
          onClose={() => setEditingPlanId(null)}
        />
      ) : null}
    </>
  );
}

function usePlanEditor(plan: Plan, onSaved?: () => void) {
  const { t } = useTranslation(["platform", "common", "config"]);
  const [syncedPlan, setSyncedPlan] = useState(plan);
  const [name, setName] = useState(plan.name);
  const [maxProjects, setMaxProjects] = useState<number | undefined>(
    plan.max_projects ? plan.max_projects : undefined,
  );
  const [quotas, setQuotas] = useState(plan.default_quotas);
  const [selfService, setSelfService] = useState(plan.self_service ?? false);
  const [allowSaasSandbox, setAllowSaasSandbox] = useState(plan.allow_saas_sandbox ?? false);
  const [allowRelay, setAllowRelay] = useState(plan.allow_relay ?? false);

  if (!planEquals(syncedPlan, plan)) {
    setSyncedPlan(plan);
    setName(plan.name);
    setMaxProjects(plan.max_projects ? plan.max_projects : undefined);
    setQuotas(plan.default_quotas);
    setSelfService(plan.self_service ?? false);
    setAllowSaasSandbox(plan.allow_saas_sandbox ?? false);
    setAllowRelay(plan.allow_relay ?? false);
  }

  const dirty =
    selfService !== (plan.self_service ?? false) ||
    allowSaasSandbox !== (plan.allow_saas_sandbox ?? false) ||
    allowRelay !== (plan.allow_relay ?? false) ||
    name !== plan.name ||
    (maxProjects ?? 0) !== (plan.max_projects ?? 0) ||
    !planQuotasEqual(quotas, plan.default_quotas);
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
    onSuccess: onSaved,
  });

  return {
    name,
    setName,
    maxProjects,
    setMaxProjects,
    quotas,
    setQuotas,
    selfService,
    setSelfService,
    allowSaasSandbox,
    setAllowSaasSandbox,
    allowRelay,
    setAllowRelay,
    dirty,
    nameValid,
    maxProjectsValid,
    valid,
    save,
  };
}

function PlanFormFields({
  plan,
  editor,
}: {
  plan: Plan;
  editor: ReturnType<typeof usePlanEditor>;
}) {
  const { t } = useTranslation(["platform", "config"]);
  return (
    <FieldGroup>
      <div className="grid gap-3 sm:grid-cols-4">
        <Field className="sm:col-span-2" data-invalid={!editor.nameValid}>
          <FieldLabel htmlFor={`plan-${plan.id}-name`}>{t("platform:plans.name")}</FieldLabel>
          <Input
            id={`plan-${plan.id}-name`}
            maxLength={100}
            aria-invalid={!editor.nameValid}
            value={editor.name}
            onChange={(e) => editor.setName(e.target.value)}
          />
          {!editor.nameValid ? <FieldError>{t("config:validation.required")}</FieldError> : null}
        </Field>
        <Field data-invalid={!editor.maxProjectsValid}>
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
            aria-invalid={!editor.maxProjectsValid}
            value={editor.maxProjects ?? ""}
            placeholder={t("config:quotas.unlimited")}
            onChange={(e) =>
              editor.setMaxProjects(e.target.value === "" ? undefined : Number(e.target.value))
            }
          />
          {!editor.maxProjectsValid ? <FieldError>{t("config:quotas.invalid")}</FieldError> : null}
        </Field>
      </div>
      <PlanQuotasForm
        idPrefix={`plan-${plan.id}`}
        value={editor.quotas}
        onChange={editor.setQuotas}
      />
      <Field orientation="horizontal">
        <FieldLabel htmlFor={`plan-${plan.id}-self-service`}>
          {t("platform:plans.selfService")}
        </FieldLabel>
        <Switch
          id={`plan-${plan.id}-self-service`}
          checked={editor.selfService}
          onCheckedChange={editor.setSelfService}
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
          checked={editor.allowSaasSandbox}
          onCheckedChange={editor.setAllowSaasSandbox}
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
          checked={editor.allowRelay}
          onCheckedChange={editor.setAllowRelay}
        />
      </Field>
    </FieldGroup>
  );
}

type PlanCardProps = { plan: Plan };

function PlanCard({ plan }: PlanCardProps) {
  const { t } = useTranslation(["platform", "common"]);
  const editor = usePlanEditor(plan);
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
        <PlanFormFields plan={plan} editor={editor} />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!editor.dirty || !editor.valid || editor.save.isPending}
          onClick={() => editor.save.mutate()}
        >
          {editor.save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}

function PlanEditorSheet({ plan, onClose }: { plan: Plan; onClose: () => void }) {
  const { t } = useTranslation(["platform", "common"]);
  const editor = usePlanEditor(plan, onClose);
  const guard = useDirtyGuard({
    dirty: editor.dirty,
    blocked: editor.save.isPending,
    onClose,
  });

  return (
    <>
      <Sheet open onOpenChange={guard.onOpenChange}>
        <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-2xl">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle className="flex items-center gap-2">
              {plan.name}
              <span className="font-mono text-xs font-normal text-muted-foreground">
                {plan.key}
              </span>
              {plan.is_default ? <Badge>{t("platform:plans.default")}</Badge> : null}
            </SheetTitle>
          </SheetHeader>
          <div className="flex flex-1 flex-col gap-4 overflow-y-auto px-6 py-5">
            <PlanFormFields plan={plan} editor={editor} />
          </div>
          <SheetFooter className="border-t px-6 py-4">
            <Button
              type="button"
              variant="outline"
              disabled={editor.save.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button
              disabled={!editor.dirty || !editor.valid || editor.save.isPending}
              onClick={() => editor.save.mutate()}
            >
              {editor.save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog {...guard.confirmProps} />
    </>
  );
}
