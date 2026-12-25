import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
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
import {
  type CreatedModelVirtualKey,
  myModelKeyModelsQuery,
  myProjectInstancesQuery,
} from "~/features/model-keys/api";
import { ModelKeyOnceDialog } from "~/features/model-keys/components/ModelKeyOnceDialog";
import { parseModelPatterns } from "~/features/model-keys/patterns";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

export type CreateModelKeyInput = {
  project_id: string;
  name: string;
  ttl_days: number;
  model_patterns: string[];
  route_group_ids?: string[];
  instance_id?: string;
  budget_usd_daily?: number;
  budget_usd_monthly?: number;
  budget_tokens_daily?: number;
  max_concurrency?: number;
};

export function buildCreateModelKeyBody(input: CreateModelKeyInput) {
  return {
    project_id: input.project_id,
    name: input.name || undefined,
    ttl_days: input.ttl_days,
    model_patterns: input.model_patterns.length > 0 ? input.model_patterns : undefined,
    ...(input.route_group_ids && input.route_group_ids.length > 0
      ? { route_group_ids: input.route_group_ids }
      : {}),
    ...(input.instance_id ? { instance_id: input.instance_id } : {}),
    ...(input.budget_usd_daily !== undefined ? { budget_usd_daily: input.budget_usd_daily } : {}),
    ...(input.budget_usd_monthly !== undefined
      ? { budget_usd_monthly: input.budget_usd_monthly }
      : {}),
    ...(input.budget_tokens_daily !== undefined
      ? { budget_tokens_daily: input.budget_tokens_daily }
      : {}),
    ...(input.max_concurrency !== undefined ? { max_concurrency: input.max_concurrency } : {}),
  };
}

type CreateModelKeyDialogProps = {
  tenant: string;
  maxTTLDays: number;
  defaultTTLDays: number;
  onCreate: (input: CreateModelKeyInput) => Promise<CreatedModelVirtualKey>;
  onClose: () => void;
};

type FormValues = {
  project_id: string;
  name: string;
  ttl_days: number;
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

function parseOptionalPositiveFloat(raw: string, max: number): number | undefined | null {
  const s = raw.trim();
  if (!s) return undefined;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0 || n > max || (n > 0 && n < MIN_POSITIVE_BUDGET_USD)) {
    return null;
  }
  return n === 0 ? undefined : n;
}

function parseOptionalPositiveInt(raw: string, max: number): number | undefined | null {
  const s = raw.trim();
  if (!s) return undefined;
  if (!/^\d+$/.test(s)) return null;
  const n = Number.parseInt(s, 10);
  if (!Number.isSafeInteger(n) || n < 0 || n > max) return null;
  return n === 0 ? undefined : n;
}

export function CreateModelKeyDialog({
  tenant,
  maxTTLDays,
  defaultTTLDays,
  onCreate,
  onClose,
}: CreateModelKeyDialogProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const id = useId();
  const me = useQuery(meQuery());
  const userId = me.data?.user.id ?? "";
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [issued, setIssued] = useState<CreatedModelVirtualKey | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [dismissed, setDismissed] = useState(false);
  const schema = z.object({
    project_id: z.string().min(1, t("modelKeys:validation.project")),
    name: z.string().trim().max(100, t("modelKeys:validation.name")),
    ttl_days: z
      .number({ error: t("modelKeys:validation.ttl", { max: maxTTLDays }) })
      .int(t("modelKeys:validation.ttl", { max: maxTTLDays }))
      .min(1, t("modelKeys:validation.ttl", { max: maxTTLDays }))
      .max(maxTTLDays, t("modelKeys:validation.ttl", { max: maxTTLDays })),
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
        (v) => parseOptionalPositiveFloat(v, MAX_BUDGET_USD_DAILY) !== null,
        t("modelKeys:validation.budget"),
      ),
    budget_usd_monthly: z
      .string()
      .refine(
        (v) => parseOptionalPositiveFloat(v, MAX_BUDGET_USD_MONTHLY) !== null,
        t("modelKeys:validation.budget"),
      ),
    budget_tokens_daily: z
      .string()
      .refine(
        (v) => parseOptionalPositiveInt(v, MAX_BUDGET_TOKENS_DAILY) !== null,
        t("modelKeys:validation.budget"),
      ),
    max_concurrency: z
      .string()
      .refine(
        (v) => parseOptionalPositiveInt(v, 1000) !== null,
        t("modelKeys:validation.concurrency"),
      ),
  });
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      project_id: "",
      name: "",
      ttl_days: defaultTTLDays,
      model_patterns: "",
      route_group_ids: [],
      instance_id: "",
      budget_usd_daily: "",
      budget_usd_monthly: "",
      budget_tokens_daily: "",
      max_concurrency: "",
    },
  });
  const selectedProjectId = useWatch({ control: form.control, name: "project_id" });
  const currentPatternsRaw = useWatch({ control: form.control, name: "model_patterns" });
  const selectedRouteGroupIds = useWatch({ control: form.control, name: "route_group_ids" });
  const modelsQuery = useQuery({
    ...myModelKeyModelsQuery(tenant, selectedProjectId, userId),
    enabled: selectedProjectId !== "",
  });
  const instancesQuery = useQuery({
    ...myProjectInstancesQuery(tenant, selectedProjectId, userId),
    enabled: selectedProjectId !== "",
  });
  const { errors, isSubmitting } = form.formState;
  const close = () => {
    setIssued(null);
    setDismissed(true);
    onClose();
  };
  const guard = useDirtyGuard({
    dirty: form.formState.isDirty,
    blocked: isSubmitting,
    onClose: close,
  });
  if (dismissed) return null;
  if (issued !== null)
    return <ModelKeyOnceDialog token={issued.token} endpoints={issued.endpoints} onClose={close} />;
  const active = (projects.data ?? []).filter((p) => p.status === "active");
  const uniqueModels = new Map<string, { slug: string; name?: string; protocols: string[] }>();
  const uniqueRouteGroups = new Map<string, { id: string; slug: string; name?: string }>();
  for (const item of modelsQuery.data?.items ?? []) {
    const existing = uniqueModels.get(item.slug);
    if (existing) {
      if (!existing.protocols.includes(item.protocol)) existing.protocols.push(item.protocol);
    } else {
      uniqueModels.set(item.slug, {
        slug: item.slug,
        name: item.name,
        protocols: [item.protocol],
      });
    }
    if (item.route_group_id && !uniqueRouteGroups.has(item.route_group_id)) {
      uniqueRouteGroups.set(item.route_group_id, {
        id: item.route_group_id,
        slug: item.slug,
        name: item.name,
      });
    }
  }
  const availableModels = [...uniqueModels.values()];
  const availableRouteGroups = [...uniqueRouteGroups.values()];
  const parsedCurrentPatterns = parseModelPatterns(currentPatternsRaw) ?? [];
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
  const bindableInstances = (instancesQuery.data?.items ?? []).filter(
    (inst) => !INACTIVE_INSTANCE_STATES.has(inst.state),
  );

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("modelKeys:create")}</DialogTitle>
          <DialogDescription>{t("modelKeys:createDescription")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async (values) => {
            setError(null);
            try {
              setIssued(
                await onCreate({
                  project_id: values.project_id,
                  name: values.name.trim(),
                  ttl_days: values.ttl_days,
                  model_patterns: parseModelPatterns(values.model_patterns) ?? [],
                  route_group_ids:
                    values.route_group_ids.length > 0 ? values.route_group_ids : undefined,
                  instance_id: values.instance_id || undefined,
                  budget_usd_daily:
                    parseOptionalPositiveFloat(values.budget_usd_daily, MAX_BUDGET_USD_DAILY) ??
                    undefined,
                  budget_usd_monthly:
                    parseOptionalPositiveFloat(values.budget_usd_monthly, MAX_BUDGET_USD_MONTHLY) ??
                    undefined,
                  budget_tokens_daily:
                    parseOptionalPositiveInt(values.budget_tokens_daily, MAX_BUDGET_TOKENS_DAILY) ??
                    undefined,
                  max_concurrency:
                    parseOptionalPositiveInt(values.max_concurrency, 1000) ?? undefined,
                }),
              );
            } catch (err) {
              setError(err);
            }
          })}
        >
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            {projects.isError ? (
              <ErrorAlert error={projects.error} onRetry={() => void projects.refetch()} />
            ) : null}
            <Controller
              control={form.control}
              name="project_id"
              render={({ field }) => (
                <Field data-invalid={Boolean(errors.project_id)}>
                  <div className="flex items-center gap-1.5">
                    <FieldLabel>{t("modelKeys:fields.project")}</FieldLabel>
                    <HelpTip content={t("modelKeys:projectHelp")} />
                  </div>
                  <OptionSelect
                    label={t("modelKeys:fields.project")}
                    value={field.value || undefined}
                    placeholder={
                      projects.isPending
                        ? t("modelKeys:projectsLoading")
                        : active.length === 0
                          ? t("modelKeys:noProjects")
                          : t("modelKeys:selectProject")
                    }
                    disabled={isSubmitting || active.length === 0}
                    options={active.map((p) => ({ value: p.id, label: p.name }))}
                    onChange={(v) => {
                      field.onChange(v);
                      form.setValue("route_group_ids", []);
                      form.setValue("instance_id", "");
                    }}
                  />
                  <FieldError errors={[errors.project_id]} />
                </Field>
              )}
            />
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
            <Field data-invalid={Boolean(errors.ttl_days)}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor={`${id}-ttl`}>{t("modelKeys:fields.ttlDays")}</FieldLabel>
                <HelpTip content={t("modelKeys:ttlHelp", { max: maxTTLDays })} />
              </div>
              <Input
                id={`${id}-ttl`}
                type="number"
                min={1}
                max={maxTTLDays}
                step={1}
                className="tabular-nums"
                disabled={isSubmitting}
                aria-invalid={Boolean(errors.ttl_days)}
                {...form.register("ttl_days", { valueAsNumber: true })}
              />
              <FieldError errors={[errors.ttl_days]} />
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
              {selectedProjectId ? (
                modelsQuery.isPending ? (
                  <p className="text-xs text-muted-foreground">{t("modelKeys:modelsLoading")}</p>
                ) : availableModels.length > 0 ? (
                  <div className="flex flex-col gap-1.5 pt-1">
                    <span className="text-xs text-muted-foreground">
                      {t("modelKeys:quickPickModels")}
                    </span>
                    <div className="flex flex-wrap gap-1.5">
                      {availableModels.map((m) => {
                        const picked = parsedCurrentPatterns.includes(m.slug);
                        return (
                          <Button
                            key={m.slug}
                            type="button"
                            variant={picked ? "default" : "outline"}
                            size="xs"
                            className="h-6 font-mono text-xs"
                            disabled={isSubmitting}
                            onClick={() => toggleModelSlug(m.slug)}
                          >
                            {m.slug}
                          </Button>
                        );
                      })}
                    </div>
                  </div>
                ) : null
              ) : null}
              <FieldDescription>{t("modelKeys:patternsHelp")}</FieldDescription>
              <FieldError errors={[errors.model_patterns]} />
            </Field>
            {selectedProjectId && availableRouteGroups.length > 0 ? (
              <Field>
                <FieldLabel>{t("modelKeys:fields.routeGroups")}</FieldLabel>
                <div className="flex max-h-32 flex-col gap-1.5 overflow-y-auto rounded-md border p-2">
                  {availableRouteGroups.map((g) => {
                    const checked = selectedRouteGroupIds.includes(g.id);
                    return (
                      <label
                        key={g.id}
                        className="flex cursor-pointer items-center justify-between gap-2 text-xs"
                      >
                        <span className="flex items-center gap-2">
                          <Checkbox
                            checked={checked}
                            disabled={isSubmitting}
                            onCheckedChange={() => toggleRouteGroup(g.id)}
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
                    );
                  })}
                </div>
                <FieldDescription>{t("modelKeys:routeGroupsHelp")}</FieldDescription>
              </Field>
            ) : null}
            {selectedProjectId ? (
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
                    min={1}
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
              <Button type="submit" disabled={isSubmitting}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.create")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
