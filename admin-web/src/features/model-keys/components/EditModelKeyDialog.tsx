import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { meQuery } from "~/features/auth/api";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import {
  type ModelVirtualKey,
  myModelKeyModelsQuery,
  myProjectInstancesQuery,
} from "~/features/model-keys/api";
import { parseModelPatterns } from "~/features/model-keys/patterns";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

export type UpdateModelKeyInput = {
  name: string;
  model_patterns: string[];
  route_group_ids: string[];
  instance_id?: string;
  budget_usd_daily: number;
  budget_usd_monthly: number;
  budget_tokens_daily: number;
  max_concurrency: number;
};

export function buildUpdateModelKeyBody(input: UpdateModelKeyInput, includeInstance: boolean) {
  return {
    name: input.name,
    model_patterns: input.model_patterns,
    route_group_ids: input.route_group_ids,
    ...(includeInstance ? { instance_id: input.instance_id ?? "" } : {}),
    budget_usd_daily: input.budget_usd_daily,
    budget_usd_monthly: input.budget_usd_monthly,
    budget_tokens_daily: input.budget_tokens_daily,
    max_concurrency: input.max_concurrency,
  };
}

type EditModelKeyDialogProps = {
  tenant: string;
  modelKey: ModelVirtualKey;
  scope?: "mine" | "tenant";
  allowInstancePicker?: boolean;
  onSave: (input: UpdateModelKeyInput) => Promise<void>;
  onClose: () => void;
};

type FormValues = {
  name: string;
  model_patterns: string;
  route_group_ids: string[];
  instance_id: string;
  budget_usd_daily: string;
  budget_usd_monthly: string;
  budget_tokens_daily: string;
  max_concurrency: string;
};

const INACTIVE_INSTANCE_STATES = new Set(["archived", "purged", "delete_pending", "deleting"]);
const MIN_POSITIVE_BUDGET_USD = 0.0001;
const MAX_BUDGET_USD_DAILY = 1_000_000;
const MAX_BUDGET_USD_MONTHLY = 10_000_000;
const MAX_BUDGET_TOKENS_DAILY = 100_000_000_000;
const MAX_ROUTE_GROUPS = 20;

function parseNonNegativeFloat(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0 || n > max || (n > 0 && n < MIN_POSITIVE_BUDGET_USD)) {
    return null;
  }
  return n;
}

function parseNonNegativeInt(raw: string, max: number): number | null {
  const s = raw.trim();
  if (!s) return 0;
  if (!/^\d+$/.test(s)) return null;
  const n = Number.parseInt(s, 10);
  if (!Number.isSafeInteger(n) || n < 0 || n > max) return null;
  return n;
}

export function EditModelKeyDialog({
  tenant,
  modelKey,
  scope = "mine",
  allowInstancePicker = false,
  onSave,
  onClose,
}: EditModelKeyDialogProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const id = useId();
  const me = useQuery(meQuery());
  const userId = me.data?.user.id ?? "";
  const [error, setError] = useState<unknown>(null);

  const schema = z.object({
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
      .refine((v) => parseNonNegativeInt(v, 1000) !== null, t("modelKeys:validation.concurrency")),
  });

  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: modelKey.name,
      model_patterns: modelKey.model_patterns.join(", "),
      route_group_ids: modelKey.route_group_ids,
      instance_id: modelKey.instance_id ?? "",
      budget_usd_daily:
        modelKey.budget_usd_daily !== undefined ? String(modelKey.budget_usd_daily) : "",
      budget_usd_monthly:
        modelKey.budget_usd_monthly !== undefined ? String(modelKey.budget_usd_monthly) : "",
      budget_tokens_daily:
        modelKey.budget_tokens_daily !== undefined ? String(modelKey.budget_tokens_daily) : "",
      max_concurrency:
        modelKey.max_concurrency !== undefined ? String(modelKey.max_concurrency) : "",
    },
  });

  const currentPatternsRaw = useWatch({ control: form.control, name: "model_patterns" });
  const selectedRouteGroupIds = useWatch({ control: form.control, name: "route_group_ids" });

  const isTenantAdminScope = scope === "tenant";
  const myModelsQuery = useQuery({
    ...myModelKeyModelsQuery(tenant, modelKey.project_id, userId),
    enabled: !isTenantAdminScope,
    retry: false,
  });
  const tenantRouteGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: isTenantAdminScope,
    retry: false,
  });
  const instancesQuery = useQuery({
    ...myProjectInstancesQuery(tenant, modelKey.project_id, userId),
    enabled: allowInstancePicker && !isTenantAdminScope,
    retry: false,
  });

  const uniqueModels = new Map<string, { slug: string; name?: string }>();
  const uniqueRouteGroups = new Map<string, { id: string; slug: string; name?: string }>();
  if (isTenantAdminScope) {
    for (const group of tenantRouteGroupsQuery.data ?? []) {
      if (group.status !== "published") continue;
      if (
        group.allowed_project_ids &&
        group.allowed_project_ids.length > 0 &&
        !group.allowed_project_ids.includes(modelKey.project_id)
      ) {
        continue;
      }
      if (!uniqueModels.has(group.model_slug)) {
        uniqueModels.set(group.model_slug, { slug: group.model_slug, name: group.name });
      }
      if (!uniqueRouteGroups.has(group.id)) {
        uniqueRouteGroups.set(group.id, {
          id: group.id,
          slug: group.model_slug,
          name: group.name,
        });
      }
    }
  } else {
    for (const item of myModelsQuery.data?.items ?? []) {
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
  }
  for (const existingId of modelKey.route_group_ids) {
    if (!uniqueRouteGroups.has(existingId)) {
      uniqueRouteGroups.set(existingId, { id: existingId, slug: existingId });
    }
  }
  const availableModels = [...uniqueModels.values()];
  const availableRouteGroups = [...uniqueRouteGroups.values()];
  const parsedCurrentPatterns = parseModelPatterns(currentPatternsRaw) ?? [];
  const bindableInstances = (instancesQuery.data?.items ?? []).filter(
    (inst) => !INACTIVE_INSTANCE_STATES.has(inst.state),
  );

  const toggleModelSlug = (slug: string) => {
    const next = parsedCurrentPatterns.includes(slug)
      ? parsedCurrentPatterns.filter((p) => p !== slug)
      : [...parsedCurrentPatterns, slug];
    form.setValue("model_patterns", next.join(", "), { shouldValidate: true, shouldDirty: true });
  };
  const toggleRouteGroup = (groupId: string) => {
    const next = selectedRouteGroupIds.includes(groupId)
      ? selectedRouteGroupIds.filter((g) => g !== groupId)
      : [...selectedRouteGroupIds, groupId];
    form.setValue("route_group_ids", next, { shouldValidate: true, shouldDirty: true });
  };

  const { errors, isSubmitting, isDirty } = form.formState;
  const guard = useDirtyGuard({
    dirty: isDirty,
    blocked: isSubmitting,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>
            {t("modelKeys:edit.title", {
              name: modelKey.name || `ogvk.…${modelKey.last4}`,
            })}
          </DialogTitle>
          <DialogDescription>{t("modelKeys:edit.description")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async (values) => {
            setError(null);
            try {
              await onSave({
                name: values.name.trim(),
                model_patterns: parseModelPatterns(values.model_patterns) ?? [],
                route_group_ids: values.route_group_ids,
                instance_id: values.instance_id,
                budget_usd_daily:
                  parseNonNegativeFloat(values.budget_usd_daily, MAX_BUDGET_USD_DAILY) ?? 0,
                budget_usd_monthly:
                  parseNonNegativeFloat(values.budget_usd_monthly, MAX_BUDGET_USD_MONTHLY) ?? 0,
                budget_tokens_daily:
                  parseNonNegativeInt(values.budget_tokens_daily, MAX_BUDGET_TOKENS_DAILY) ?? 0,
                max_concurrency: parseNonNegativeInt(values.max_concurrency, 1000) ?? 0,
              });
              onClose();
            } catch (err) {
              setError(err);
            }
          })}
        >
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field>
              <FieldLabel>{t("modelKeys:fields.project")}</FieldLabel>
              <Input value={modelKey.project_name} disabled readOnly />
            </Field>
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor={`${id}-name`}>{t("modelKeys:fields.name")}</FieldLabel>
              <Input
                id={`${id}-name`}
                autoComplete="off"
                disabled={isSubmitting}
                aria-invalid={Boolean(errors.name)}
                {...form.register("name")}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            <Field data-invalid={Boolean(errors.model_patterns)}>
              <FieldLabel htmlFor={`${id}-patterns`}>
                {t("modelKeys:fields.modelPatterns")}
              </FieldLabel>
              <Input
                id={`${id}-patterns`}
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                placeholder="claude-*"
                disabled={isSubmitting}
                {...form.register("model_patterns")}
              />
              {availableModels.length > 0 ? (
                <div className="flex flex-wrap gap-1.5 pt-1">
                  {availableModels.map((m) => {
                    const picked = parsedCurrentPatterns.includes(m.slug);
                    return (
                      <Button
                        key={m.slug}
                        type="button"
                        variant={picked ? "default" : "outline"}
                        size="xs"
                        className="h-6 font-mono text-[11px]"
                        disabled={isSubmitting}
                        onClick={() => toggleModelSlug(m.slug)}
                      >
                        {m.slug}
                      </Button>
                    );
                  })}
                </div>
              ) : null}
              <FieldDescription>{t("modelKeys:patternsHelp")}</FieldDescription>
              <FieldError errors={[errors.model_patterns]} />
            </Field>
            {availableRouteGroups.length > 0 ? (
              <Field data-invalid={Boolean(errors.route_group_ids)}>
                <FieldLabel>{t("modelKeys:fields.routeGroups")}</FieldLabel>
                <div className="flex max-h-32 flex-col gap-1.5 overflow-y-auto rounded-md border p-2">
                  {availableRouteGroups.map((g) => (
                    <label
                      key={g.id}
                      className="flex cursor-pointer items-center justify-between gap-2 text-xs"
                    >
                      <span className="flex items-center gap-2">
                        <Checkbox
                          checked={selectedRouteGroupIds.includes(g.id)}
                          disabled={isSubmitting}
                          onCheckedChange={() => toggleRouteGroup(g.id)}
                        />
                        <span className="font-mono">{g.slug}</span>
                        {g.name && g.name !== g.slug ? (
                          <span className="text-muted-foreground">{g.name}</span>
                        ) : null}
                      </span>
                      <Badge variant="outline" className="font-mono text-[10px]">
                        {g.id}
                      </Badge>
                    </label>
                  ))}
                </div>
                <FieldDescription>{t("modelKeys:routeGroupsHelp")}</FieldDescription>
                <FieldError errors={[errors.route_group_ids]} />
              </Field>
            ) : null}
            {allowInstancePicker ? (
              <Controller
                control={form.control}
                name="instance_id"
                render={({ field }) => (
                  <Field>
                    <FieldLabel>{t("modelKeys:fields.instance")}</FieldLabel>
                    <OptionSelect
                      label={t("modelKeys:fields.instance")}
                      value={field.value || "__none__"}
                      disabled={isSubmitting || instancesQuery.isPending}
                      options={[
                        { value: "__none__", label: t("modelKeys:noInstanceBinding") },
                        ...(field.value &&
                        !bindableInstances.some((inst) => inst.id === field.value)
                          ? [{ value: field.value, label: field.value }]
                          : []),
                        ...bindableInstances.map((inst) => ({
                          value: inst.id,
                          label: `${inst.name} (${inst.id.slice(-6)})`,
                        })),
                      ]}
                      onChange={(v) => field.onChange(v === "__none__" ? "" : v)}
                    />
                    <FieldDescription>{t("modelKeys:instanceHelp")}</FieldDescription>
                  </Field>
                )}
              />
            ) : null}
            <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3">
              <p className="text-xs font-medium text-muted-foreground">
                {t("modelKeys:budgetSection")}
              </p>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field data-invalid={Boolean(errors.budget_usd_daily)}>
                  <FieldLabel htmlFor={`${id}-usd-daily`}>
                    {t("modelKeys:fields.budgetUsdDaily")}
                  </FieldLabel>
                  <Input
                    id={`${id}-usd-daily`}
                    type="number"
                    min={0}
                    step="0.01"
                    className="tabular-nums"
                    placeholder={t("modelKeys:unlimited")}
                    disabled={isSubmitting}
                    {...form.register("budget_usd_daily")}
                  />
                  <FieldError errors={[errors.budget_usd_daily]} />
                </Field>
                <Field data-invalid={Boolean(errors.budget_usd_monthly)}>
                  <FieldLabel htmlFor={`${id}-usd-monthly`}>
                    {t("modelKeys:fields.budgetUsdMonthly")}
                  </FieldLabel>
                  <Input
                    id={`${id}-usd-monthly`}
                    type="number"
                    min={0}
                    step="0.01"
                    className="tabular-nums"
                    placeholder={t("modelKeys:unlimited")}
                    disabled={isSubmitting}
                    {...form.register("budget_usd_monthly")}
                  />
                  <FieldError errors={[errors.budget_usd_monthly]} />
                </Field>
                <Field data-invalid={Boolean(errors.budget_tokens_daily)}>
                  <FieldLabel htmlFor={`${id}-tok-daily`}>
                    {t("modelKeys:fields.budgetTokensDaily")}
                  </FieldLabel>
                  <Input
                    id={`${id}-tok-daily`}
                    type="number"
                    min={0}
                    step={1}
                    className="tabular-nums"
                    placeholder={t("modelKeys:unlimited")}
                    disabled={isSubmitting}
                    {...form.register("budget_tokens_daily")}
                  />
                  <FieldError errors={[errors.budget_tokens_daily]} />
                </Field>
                <Field data-invalid={Boolean(errors.max_concurrency)}>
                  <FieldLabel htmlFor={`${id}-max-conc`}>
                    {t("modelKeys:fields.maxConcurrency")}
                  </FieldLabel>
                  <Input
                    id={`${id}-max-conc`}
                    type="number"
                    min={0}
                    max={1000}
                    step={1}
                    className="tabular-nums"
                    placeholder={t("modelKeys:unlimited")}
                    disabled={isSubmitting}
                    {...form.register("max_concurrency")}
                  />
                  <FieldError errors={[errors.max_concurrency]} />
                </Field>
              </div>
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={isSubmitting}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={isSubmitting || !isDirty}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.save")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
