import type { TFunction } from "i18next";
import type { ReactNode } from "react";
import type { FieldErrors, UseFormRegisterReturn } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { parseModelPatterns } from "~/features/model-keys/patterns";

const INACTIVE_INSTANCE_STATES = new Set(["archived", "purged", "delete_pending", "deleting"]);
const MIN_POSITIVE_BUDGET_USD = 0.0001;
export const MAX_BUDGET_USD_DAILY = 1_000_000;
export const MAX_BUDGET_USD_MONTHLY = 10_000_000;
export const MAX_BUDGET_TOKENS_DAILY = 100_000_000_000;
export const MAX_CONCURRENCY = 1000;
export const MAX_ROUTE_GROUPS = 20;

export type ModelKeySharedFormValues = {
  name: string;
  model_patterns: string;
  route_group_ids: string[];
  instance_id: string;
  budget_usd_daily: string;
  budget_usd_monthly: string;
  budget_tokens_daily: string;
  max_concurrency: string;
};

export type ModelOption = { slug: string; name?: string };
export type RouteGroupOption = { id: string; slug: string; name?: string };
export type BindableInstance = { id: string; name: string; state: string };

export function parseNonNegativeFloat(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0 || n > max || (n > 0 && n < MIN_POSITIVE_BUDGET_USD)) {
    return null;
  }
  return n;
}

export function parseNonNegativeInt(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  if (!/^\d+$/.test(s)) return null;
  const n = Number.parseInt(s, 10);
  if (!Number.isSafeInteger(n) || n < 0 || n > max) return null;
  return n;
}

export function parseOptionalPositiveFloat(raw: string, max: number): number | undefined | null {
  const n = parseNonNegativeFloat(raw, max);
  if (n === null) return null;
  return n === 0 ? undefined : n;
}

export function parseOptionalPositiveInt(raw: string, max: number): number | undefined | null {
  const n = parseNonNegativeInt(raw, max);
  if (n === null) return null;
  return n === 0 ? undefined : n;
}

export function modelKeySharedSchemaFields(t: TFunction<["modelKeys", "common"]>) {
  return {
    name: z.string().trim().max(100, t("modelKeys:validation.name")),
    model_patterns: z
      .string()
      .refine((v) => parseModelPatterns(v) !== null, t("modelKeys:validation.patterns")),
    route_group_ids: z
      .array(z.string())
      .max(MAX_ROUTE_GROUPS, t("modelKeys:validation.routeGroupsMax", { max: MAX_ROUTE_GROUPS })),
    instance_id: z.string(),
    budget_usd_daily: z
      .string()
      .refine(
        (v) => parseNonNegativeFloat(v, MAX_BUDGET_USD_DAILY) !== null,
        t("modelKeys:validation.budget"),
      ),
    budget_usd_monthly: z
      .string()
      .refine(
        (v) => parseNonNegativeFloat(v, MAX_BUDGET_USD_MONTHLY) !== null,
        t("modelKeys:validation.budget"),
      ),
    budget_tokens_daily: z
      .string()
      .refine(
        (v) => parseNonNegativeInt(v, MAX_BUDGET_TOKENS_DAILY) !== null,
        t("modelKeys:validation.budget"),
      ),
    max_concurrency: z
      .string()
      .refine(
        (v) => parseNonNegativeInt(v, MAX_CONCURRENCY) !== null,
        t("modelKeys:validation.concurrency"),
      ),
  };
}

export function collectModelAndRouteGroupOptions(
  items: ReadonlyArray<{ slug: string; name?: string; route_group_id?: string }>,
  extraRouteGroupIds: readonly string[] = [],
): { availableModels: ModelOption[]; availableRouteGroups: RouteGroupOption[] } {
  const uniqueModels = new Map<string, ModelOption>();
  const uniqueRouteGroups = new Map<string, RouteGroupOption>();
  for (const item of items) {
    if (!uniqueModels.has(item.slug)) {
      uniqueModels.set(item.slug, { slug: item.slug, name: item.name });
    }
    if (item.route_group_id && !uniqueRouteGroups.has(item.route_group_id)) {
      uniqueRouteGroups.set(item.route_group_id, {
        id: item.route_group_id,
        slug: item.slug,
        name: item.name,
      });
    }
  }
  for (const existingId of extraRouteGroupIds) {
    if (!uniqueRouteGroups.has(existingId)) {
      uniqueRouteGroups.set(existingId, { id: existingId, slug: existingId });
    }
  }
  return {
    availableModels: [...uniqueModels.values()],
    availableRouteGroups: [...uniqueRouteGroups.values()],
  };
}

export function filterBindableInstances<T extends BindableInstance>(items: readonly T[]): T[] {
  return items.filter((inst) => !INACTIVE_INSTANCE_STATES.has(inst.state));
}

export function toggleStringItem(items: readonly string[], value: string): string[] {
  return items.includes(value) ? items.filter((item) => item !== value) : [...items, value];
}

type ModelKeyFormFieldsProps = {
  id: string;
  disabled: boolean;
  errors: FieldErrors<ModelKeySharedFormValues>;
  register: (name: keyof ModelKeySharedFormValues) => UseFormRegisterReturn;
  afterName?: ReactNode;
  modelsLoading?: boolean;
  availableModels: ModelOption[];
  availableRouteGroups: RouteGroupOption[];
  selectedPatterns: string[];
  selectedRouteGroupIds: string[];
  onToggleModelSlug: (slug: string) => void;
  onToggleRouteGroup: (groupId: string) => void;
  instancePicker?: {
    value: string;
    loading: boolean;
    instances: BindableInstance[];
    onChange: (value: string) => void;
  };
};

export function ModelKeyFormFields({
  id,
  disabled,
  errors,
  register,
  afterName,
  modelsLoading = false,
  availableModels,
  availableRouteGroups,
  selectedPatterns,
  selectedRouteGroupIds,
  onToggleModelSlug,
  onToggleRouteGroup,
  instancePicker,
}: ModelKeyFormFieldsProps) {
  const { t } = useTranslation("modelKeys");

  return (
    <>
      <Field data-invalid={Boolean(errors.name)}>
        <FieldLabel htmlFor={`${id}-name`}>{t("fields.name")}</FieldLabel>
        <Input
          id={`${id}-name`}
          autoComplete="off"
          disabled={disabled}
          aria-invalid={Boolean(errors.name)}
          {...register("name")}
        />
        <FieldError errors={[errors.name]} />
      </Field>
      {afterName}
      <Field data-invalid={Boolean(errors.model_patterns)}>
        <FieldLabel htmlFor={`${id}-patterns`}>{t("fields.modelPatterns")}</FieldLabel>
        <Input
          id={`${id}-patterns`}
          autoComplete="off"
          spellCheck={false}
          className="font-mono"
          placeholder="claude-*"
          disabled={disabled}
          {...register("model_patterns")}
        />
        {modelsLoading ? (
          <p className="text-xs text-muted-foreground">{t("modelsLoading")}</p>
        ) : availableModels.length > 0 ? (
          <div className="flex flex-col gap-1.5 pt-1">
            <span className="text-xs text-muted-foreground">{t("quickPickModels")}</span>
            <div className="flex flex-wrap gap-1.5">
              {availableModels.map((m) => {
                const picked = selectedPatterns.includes(m.slug);
                return (
                  <Button
                    key={m.slug}
                    type="button"
                    variant={picked ? "default" : "outline"}
                    size="xs"
                    className="h-6 font-mono text-xs"
                    disabled={disabled}
                    onClick={() => onToggleModelSlug(m.slug)}
                  >
                    {m.slug}
                  </Button>
                );
              })}
            </div>
          </div>
        ) : null}
        <FieldDescription>{t("patternsHelp")}</FieldDescription>
        <FieldError errors={[errors.model_patterns]} />
      </Field>
      {availableRouteGroups.length > 0 ? (
        <Field data-invalid={Boolean(errors.route_group_ids)}>
          <FieldLabel>{t("fields.routeGroups")}</FieldLabel>
          <div className="flex max-h-32 flex-col gap-1.5 overflow-y-auto rounded-md border p-2">
            {availableRouteGroups.map((g) => (
              <label
                key={g.id}
                className="flex cursor-pointer items-center justify-between gap-2 text-xs"
              >
                <span className="flex items-center gap-2">
                  <Checkbox
                    checked={selectedRouteGroupIds.includes(g.id)}
                    disabled={disabled}
                    onCheckedChange={() => onToggleRouteGroup(g.id)}
                  />
                  <span className="font-mono">{g.slug}</span>
                  {g.name && g.name !== g.slug ? (
                    <span className="text-muted-foreground">{g.name}</span>
                  ) : null}
                </span>
                <Badge variant="outline" className="font-mono text-xs">
                  {g.id}
                </Badge>
              </label>
            ))}
          </div>
          <FieldDescription>{t("routeGroupsHelp")}</FieldDescription>
          <FieldError errors={[errors.route_group_ids]} />
        </Field>
      ) : null}
      {instancePicker ? (
        <Field>
          <FieldLabel>{t("fields.instance")}</FieldLabel>
          <OptionSelect
            label={t("fields.instance")}
            value={instancePicker.value || "__none__"}
            disabled={disabled || instancePicker.loading}
            options={[
              { value: "__none__", label: t("noInstanceBinding") },
              ...(instancePicker.value &&
              !instancePicker.instances.some((inst) => inst.id === instancePicker.value)
                ? [{ value: instancePicker.value, label: instancePicker.value }]
                : []),
              ...instancePicker.instances.map((inst) => ({
                value: inst.id,
                label: `${inst.name} (${inst.id.slice(-6)})`,
              })),
            ]}
            onChange={(v) => instancePicker.onChange(v === "__none__" ? "" : v)}
          />
          <FieldDescription>{t("instanceHelp")}</FieldDescription>
        </Field>
      ) : null}
      <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3">
        <p className="text-xs font-medium text-muted-foreground">{t("budgetSection")}</p>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field data-invalid={Boolean(errors.budget_usd_daily)}>
            <FieldLabel htmlFor={`${id}-usd-daily`}>{t("fields.budgetUsdDaily")}</FieldLabel>
            <Input
              id={`${id}-usd-daily`}
              type="number"
              min={0}
              step="0.01"
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("budget_usd_daily")}
            />
            <FieldError errors={[errors.budget_usd_daily]} />
          </Field>
          <Field data-invalid={Boolean(errors.budget_usd_monthly)}>
            <FieldLabel htmlFor={`${id}-usd-monthly`}>{t("fields.budgetUsdMonthly")}</FieldLabel>
            <Input
              id={`${id}-usd-monthly`}
              type="number"
              min={0}
              step="0.01"
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("budget_usd_monthly")}
            />
            <FieldError errors={[errors.budget_usd_monthly]} />
          </Field>
          <Field data-invalid={Boolean(errors.budget_tokens_daily)}>
            <FieldLabel htmlFor={`${id}-tok-daily`}>{t("fields.budgetTokensDaily")}</FieldLabel>
            <Input
              id={`${id}-tok-daily`}
              type="number"
              min={0}
              step={1}
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("budget_tokens_daily")}
            />
            <FieldError errors={[errors.budget_tokens_daily]} />
          </Field>
          <Field data-invalid={Boolean(errors.max_concurrency)}>
            <FieldLabel htmlFor={`${id}-max-conc`}>{t("fields.maxConcurrency")}</FieldLabel>
            <Input
              id={`${id}-max-conc`}
              type="number"
              min={0}
              max={MAX_CONCURRENCY}
              step={1}
              className="tabular-nums"
              placeholder={t("unlimited")}
              disabled={disabled}
              {...register("max_concurrency")}
            />
            <FieldError errors={[errors.max_concurrency]} />
          </Field>
        </div>
      </div>
    </>
  );
}
