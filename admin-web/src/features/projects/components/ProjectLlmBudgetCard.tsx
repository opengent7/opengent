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
        <CardDescription>{t("projects:llmBudget.description")}</CardDescription>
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
        <CardContent className="flex justify-center py-6">
          <Spinner />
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
  const initialDaily = budget.budget_usd_daily !== undefined ? String(budget.budget_usd_daily) : "";
  const initialMonthly =
    budget.budget_usd_monthly !== undefined ? String(budget.budget_usd_monthly) : "";
  const initialTokens =
    budget.budget_tokens_daily !== undefined ? String(budget.budget_tokens_daily) : "";

  const [usdDaily, setUsdDaily] = useState(initialDaily);
  const [usdMonthly, setUsdMonthly] = useState(initialMonthly);
  const [tokensDaily, setTokensDaily] = useState(initialTokens);
  const [validationError, setValidationError] = useState<string | null>(null);

  const dirty =
    usdDaily.trim() !== initialDaily ||
    usdMonthly.trim() !== initialMonthly ||
    tokensDaily.trim() !== initialTokens;

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const save = useApiMutation({
    mutationFn: () => {
      const d = parseBoundedUsd(usdDaily, MAX_BUDGET_USD_DAILY);
      const m = parseBoundedUsd(usdMonthly, MAX_BUDGET_USD_MONTHLY);
      const tok = parseBoundedTokens(tokensDaily);
      if (d === null || m === null || tok === null) {
        throw new Error(t("projects:llmBudget.invalidBounds"));
      }
      return api.projects.updateLlmBudget({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: projectId },
        body: {
          budget_usd_daily: d,
          budget_usd_monthly: m,
          budget_tokens_daily: tok,
        },
      });
    },
    invalidate: [projectKeys.llmBudget(tenant, projectId)],
    success: t("projects:llmBudget.saved"),
    onSuccess: (updated) => {
      setUsdDaily(updated.budget_usd_daily !== undefined ? String(updated.budget_usd_daily) : "");
      setUsdMonthly(
        updated.budget_usd_monthly !== undefined ? String(updated.budget_usd_monthly) : "",
      );
      setTokensDaily(
        updated.budget_tokens_daily !== undefined ? String(updated.budget_tokens_daily) : "",
      );
      setValidationError(null);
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
    <>
      <CardContent className="flex flex-col gap-5">
        <div className="grid gap-3 sm:grid-cols-3">
          {meters.map((m) => {
            const ratio = m.limit && m.limit > 0 ? Math.min(1, m.used / m.limit) : 0;
            const barTone =
              ratio >= 0.95 ? "bg-destructive" : ratio >= 0.75 ? "bg-warning" : "bg-primary";
            return (
              <div key={m.key} className="flex flex-col gap-1.5 rounded-lg border bg-muted/20 p-3">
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
          <Field>
            <FieldLabel htmlFor={`${id}-daily`}>
              {t("projects:llmBudget.budgetUsdDaily")}
            </FieldLabel>
            <Input
              id={`${id}-daily`}
              type="number"
              min={0}
              max={MAX_BUDGET_USD_DAILY}
              step="0.01"
              className="tabular-nums"
              disabled={!canEdit || save.isPending}
              placeholder={t("projects:llmBudget.unlimited")}
              value={usdDaily}
              onChange={(e) => {
                setValidationError(null);
                setUsdDaily(e.target.value);
              }}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor={`${id}-monthly`}>
              {t("projects:llmBudget.budgetUsdMonthly")}
            </FieldLabel>
            <Input
              id={`${id}-monthly`}
              type="number"
              min={0}
              max={MAX_BUDGET_USD_MONTHLY}
              step="0.01"
              className="tabular-nums"
              disabled={!canEdit || save.isPending}
              placeholder={t("projects:llmBudget.unlimited")}
              value={usdMonthly}
              onChange={(e) => {
                setValidationError(null);
                setUsdMonthly(e.target.value);
              }}
            />
          </Field>
          <Field>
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
              disabled={!canEdit || save.isPending}
              placeholder={t("projects:llmBudget.unlimited")}
              value={tokensDaily}
              onChange={(e) => {
                setValidationError(null);
                setTokensDaily(e.target.value);
              }}
            />
          </Field>
        </div>
        {validationError ? <FieldError>{validationError}</FieldError> : null}
      </CardContent>
      {canEdit ? (
        <CardFooter className="justify-end border-t pt-4">
          <Button
            type="button"
            disabled={!dirty || save.isPending}
            onClick={() => {
              const d = parseBoundedUsd(usdDaily, MAX_BUDGET_USD_DAILY);
              const m = parseBoundedUsd(usdMonthly, MAX_BUDGET_USD_MONTHLY);
              const tok = parseBoundedTokens(tokensDaily);
              if (d === null || m === null || tok === null) {
                setValidationError(t("projects:llmBudget.invalidBounds"));
                return;
              }
              save.mutate();
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      ) : null}
    </>
  );
}
