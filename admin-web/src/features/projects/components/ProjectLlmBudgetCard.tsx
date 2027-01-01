import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { projectKeys, projectLlmBudgetQuery } from "~/features/projects/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type Project = components["schemas"]["Project"];
type ProjectLlmBudget = components["schemas"]["ProjectLlmBudget"];

const MIN_BUDGET_USD = 0.0001;
const MAX_BUDGET_USD_DAILY = 1_000_000;
const MAX_BUDGET_USD_MONTHLY = 10_000_000;
const MAX_BUDGET_TOKENS_DAILY = 100_000_000_000;

function formatUsd(v: number): string {
  return v >= 100 ? v.toFixed(0) : v.toFixed(2);
}

function parseBoundedUsd(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0 || n > max) return null;
  if (n > 0 && n < MIN_BUDGET_USD) return null;
  return n;
}

function parseBoundedTokens(raw: string): number | null {
  const s = raw.trim();
  if (!s) return 0;
  if (!/^\d+$/.test(s)) return null;
  const n = Number(s);
  if (!Number.isSafeInteger(n) || n < 0 || n > MAX_BUDGET_TOKENS_DAILY) return null;
  return n;
}

export function ProjectLlmBudgetCard({
  tenant,
  project,
  onDirtyChange,
}: {
  tenant: string;
  project: Project;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t } = useTranslation(["projects", "common"]);
  const canEdit = useCan("project.manage", { projectId: project.id });
  const budgetQuery = useQuery(projectLlmBudgetQuery(tenant, project.id));

  return (
    <Card data-testid="project-llm-budget">
      <CardHeader>
        <CardTitle>{t("projects:llmBudget.title")}</CardTitle>
        {canEdit ? <CardDescription>{t("projects:llmBudget.description")}</CardDescription> : null}
      </CardHeader>
      {budgetQuery.isError ? (
        <CardContent>
          <ErrorAlert error={budgetQuery.error} onRetry={() => void budgetQuery.refetch()} />
        </CardContent>
      ) : budgetQuery.data ? (
        <ProjectLlmBudgetForm
          key={JSON.stringify({
            d: budgetQuery.data.budget_usd_daily ?? null,
            m: budgetQuery.data.budget_usd_monthly ?? null,
            t: budgetQuery.data.budget_tokens_daily ?? null,
          })}
          tenant={tenant}
          projectId={project.id}
          budget={budgetQuery.data}
          canEdit={canEdit}
          onDirtyChange={onDirtyChange}
        />
      ) : (
        <CardContent>
          <Skeleton className="h-32" />
        </CardContent>
      )}
    </Card>
  );
}

function ProjectLlmBudgetForm({
  tenant,
  projectId,
  budget,
  canEdit,
  onDirtyChange,
}: {
  tenant: string;
  projectId: string;
  budget: ProjectLlmBudget;
  canEdit: boolean;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t, i18n } = useTranslation(["projects", "common"]);
  const id = useId();
  const savedDaily = budget.budget_usd_daily ?? 0;
  const savedMonthly = budget.budget_usd_monthly ?? 0;
  const savedTokens = budget.budget_tokens_daily ?? 0;

  const initialDaily = budget.budget_usd_daily !== undefined ? String(budget.budget_usd_daily) : "";
  const initialMonthly =
    budget.budget_usd_monthly !== undefined ? String(budget.budget_usd_monthly) : "";
  const initialTokens =
    budget.budget_tokens_daily !== undefined ? String(budget.budget_tokens_daily) : "";

  const [usdDaily, setUsdDaily] = useState(initialDaily);
  const [usdMonthly, setUsdMonthly] = useState(initialMonthly);
  const [tokensDaily, setTokensDaily] = useState(initialTokens);

  const parsedDaily = parseBoundedUsd(usdDaily, MAX_BUDGET_USD_DAILY);
  const parsedMonthly = parseBoundedUsd(usdMonthly, MAX_BUDGET_USD_MONTHLY);
  const parsedTokens = parseBoundedTokens(tokensDaily);

  const dailyExceedsMonthly =
    parsedDaily !== null &&
    parsedMonthly !== null &&
    parsedDaily > 0 &&
    parsedMonthly > 0 &&
    parsedDaily > parsedMonthly;

  const dailyError =
    parsedDaily === null
      ? t("projects:llmBudget.invalidDailyUsd")
      : dailyExceedsMonthly
        ? t("projects:llmBudget.dailyExceedsMonthly")
        : null;
  const monthlyError = parsedMonthly === null ? t("projects:llmBudget.invalidMonthlyUsd") : null;
  const tokensError = parsedTokens === null ? t("projects:llmBudget.invalidDailyTokens") : null;

  const valid = !dailyError && !monthlyError && !tokensError;

  const dailyDirty =
    parsedDaily === null ? usdDaily.trim() !== initialDaily : parsedDaily !== savedDaily;
  const monthlyDirty =
    parsedMonthly === null ? usdMonthly.trim() !== initialMonthly : parsedMonthly !== savedMonthly;
  const tokensDirty =
    parsedTokens === null ? tokensDaily.trim() !== initialTokens : parsedTokens !== savedTokens;

  const dirty = dailyDirty || monthlyDirty || tokensDirty;

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const save = useApiMutation({
    mutationFn: (body: components["schemas"]["UpdateProjectLlmBudgetRequest"]) =>
      api.projects.updateLlmBudget({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: projectId },
        body,
      }),
    invalidate: [projectKeys.llmBudget(tenant, projectId)],
    success: t("projects:llmBudget.saved"),
    toastError: false,
    onSuccess: (updated) => {
      setUsdDaily(updated.budget_usd_daily !== undefined ? String(updated.budget_usd_daily) : "");
      setUsdMonthly(
        updated.budget_usd_monthly !== undefined ? String(updated.budget_usd_monthly) : "",
      );
      setTokensDaily(
        updated.budget_tokens_daily !== undefined ? String(updated.budget_tokens_daily) : "",
      );
    },
  });

  const meters = [
    {
      key: "daily",
      label: t("projects:llmBudget.usageDaily", { used: formatUsd(budget.usage_usd_daily) }),
      limit: budget.budget_usd_daily,
      limitText:
        budget.budget_usd_daily !== undefined
          ? t("projects:llmBudget.usageLimit", { limit: `$${formatUsd(budget.budget_usd_daily)}` })
          : t("projects:llmBudget.unlimited"),
      used: budget.usage_usd_daily,
    },
    {
      key: "monthly",
      label: t("projects:llmBudget.usageMonthly", { used: formatUsd(budget.usage_usd_monthly) }),
      limit: budget.budget_usd_monthly,
      limitText:
        budget.budget_usd_monthly !== undefined
          ? t("projects:llmBudget.usageLimit", {
              limit: `$${formatUsd(budget.budget_usd_monthly)}`,
            })
          : t("projects:llmBudget.unlimited"),
      used: budget.usage_usd_monthly,
    },
    {
      key: "tokens",
      label: t("projects:llmBudget.usageTokensDaily", {
        used: formatNumber(budget.usage_tokens_daily, i18n.language),
      }),
      limit: budget.budget_tokens_daily,
      limitText:
        budget.budget_tokens_daily !== undefined
          ? t("projects:llmBudget.usageLimit", {
              limit: formatNumber(budget.budget_tokens_daily, i18n.language),
            })
          : t("projects:llmBudget.unlimited"),
      used: budget.usage_tokens_daily,
    },
  ];

  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        if (!canEdit || !dirty || !valid || save.isPending) return;
        if (parsedDaily === null || parsedMonthly === null || parsedTokens === null) return;
        save.mutate({
          budget_usd_daily: parsedDaily,
          budget_usd_monthly: parsedMonthly,
          budget_tokens_daily: parsedTokens,
        });
      }}
    >
      <CardContent className="flex flex-col gap-5">
        {save.error ? <ErrorAlert error={save.error} /> : null}
        <div className="grid gap-3 sm:grid-cols-3">
          {meters.map((m) => {
            const ratio = m.limit && m.limit > 0 ? Math.min(1, m.used / m.limit) : 0;
            const barTone =
              ratio >= 0.95 ? "bg-destructive" : ratio >= 0.75 ? "bg-warning" : "bg-primary";
            return (
              <div key={m.key} className="flex flex-col gap-1.5 rounded-lg bg-muted/30 p-3">
                <div className="flex items-baseline justify-between gap-2 text-xs">
                  <span className="font-medium tabular-nums">{m.label}</span>
                  <span className="text-muted-foreground tabular-nums">{m.limitText}</span>
                </div>
                {m.limit && m.limit > 0 ? (
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                    <div
                      className={cn("h-full rounded-full transition-all", barTone)}
                      style={{ width: `${Math.round(ratio * 100)}%` }}
                    />
                  </div>
                ) : null}
              </div>
            );
          })}
        </div>

        <div className="grid gap-4 sm:grid-cols-3">
          <Field data-invalid={Boolean(dailyError) || undefined}>
            <FieldLabel htmlFor={`${id}-daily`}>
              {t("projects:llmBudget.budgetUsdDaily")}
            </FieldLabel>
            <Input
              id={`${id}-daily`}
              type="number"
              min={0}
              max={MAX_BUDGET_USD_DAILY}
              step="any"
              className="tabular-nums"
              aria-invalid={Boolean(dailyError) || undefined}
              disabled={!canEdit || save.isPending}
              placeholder={t("projects:llmBudget.unlimited")}
              value={usdDaily}
              onChange={(e) => setUsdDaily(e.target.value)}
            />
            {dailyError ? <FieldError>{dailyError}</FieldError> : null}
          </Field>
          <Field data-invalid={Boolean(monthlyError) || undefined}>
            <FieldLabel htmlFor={`${id}-monthly`}>
              {t("projects:llmBudget.budgetUsdMonthly")}
            </FieldLabel>
            <Input
              id={`${id}-monthly`}
              type="number"
              min={0}
              max={MAX_BUDGET_USD_MONTHLY}
              step="any"
              className="tabular-nums"
              aria-invalid={Boolean(monthlyError) || undefined}
              disabled={!canEdit || save.isPending}
              placeholder={t("projects:llmBudget.unlimited")}
              value={usdMonthly}
              onChange={(e) => setUsdMonthly(e.target.value)}
            />
            {monthlyError ? <FieldError>{monthlyError}</FieldError> : null}
          </Field>
          <Field data-invalid={Boolean(tokensError) || undefined}>
            <FieldLabel htmlFor={`${id}-tokens`}>
              {t("projects:llmBudget.budgetTokensDaily")}
            </FieldLabel>
            <Input
              id={`${id}-tokens`}
              type="number"
              min={0}
              max={MAX_BUDGET_TOKENS_DAILY}
              step={1}
              className="tabular-nums"
              aria-invalid={Boolean(tokensError) || undefined}
              disabled={!canEdit || save.isPending}
              placeholder={t("projects:llmBudget.unlimited")}
              value={tokensDaily}
              onChange={(e) => setTokensDaily(e.target.value)}
            />
            {tokensError ? <FieldError>{tokensError}</FieldError> : null}
          </Field>
        </div>
      </CardContent>
      {canEdit ? (
        <CardFooter className="justify-end">
          <Button type="submit" disabled={!dirty || !valid || save.isPending}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      ) : null}
    </form>
  );
}
