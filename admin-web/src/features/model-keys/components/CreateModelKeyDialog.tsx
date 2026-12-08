import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import type { CreatedModelVirtualKey } from "~/features/model-keys/api";
import { ModelKeyOnceDialog } from "~/features/model-keys/components/ModelKeyOnceDialog";
import { parseModelPatterns } from "~/features/model-keys/patterns";
import { tenantProjectsQuery } from "~/features/tenants/api";

export type CreateModelKeyInput = {
  project_id: string;
  name: string;
  ttl_days: number;
  model_patterns: string[];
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
  budget_usd_daily: string;
  budget_usd_monthly: string;
  budget_tokens_daily: string;
  max_concurrency: string;
};

function parseOptionalPositiveFloat(raw: string): number | undefined | null {
  const s = raw.trim();
  if (!s) return undefined;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0 || n > 1_000_000) return null;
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
    budget_usd_daily: z
      .string()
      .refine((v) => parseOptionalPositiveFloat(v) !== null, t("modelKeys:validation.budget")),
    budget_usd_monthly: z
      .string()
      .refine((v) => parseOptionalPositiveFloat(v) !== null, t("modelKeys:validation.budget")),
    budget_tokens_daily: z
      .string()
      .refine(
        (v) => parseOptionalPositiveInt(v, 1_000_000_000_000) !== null,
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
      budget_usd_daily: "",
      budget_usd_monthly: "",
      budget_tokens_daily: "",
      max_concurrency: "",
    },
  });
  const { errors, isSubmitting } = form.formState;
  const close = () => {
    setIssued(null);
    setDismissed(true);
    onClose();
  };
  if (dismissed) return null;
  if (issued !== null)
    return <ModelKeyOnceDialog token={issued.token} endpoints={issued.endpoints} onClose={close} />;
  const active = (projects.data ?? []).filter((p) => p.status === "active");

  return (
    <Dialog open onOpenChange={(open) => !open && !isSubmitting && close()}>
      <DialogContent className="sm:max-w-lg">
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
                  budget_usd_daily:
                    parseOptionalPositiveFloat(values.budget_usd_daily) ?? undefined,
                  budget_usd_monthly:
                    parseOptionalPositiveFloat(values.budget_usd_monthly) ?? undefined,
                  budget_tokens_daily:
                    parseOptionalPositiveInt(values.budget_tokens_daily, 1_000_000_000_000) ??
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
            <Controller
              control={form.control}
              name="project_id"
              render={({ field }) => (
                <Field data-invalid={Boolean(errors.project_id)}>
                  <FieldLabel>{t("modelKeys:fields.project")}</FieldLabel>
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
                    onChange={field.onChange}
                  />
                  <FieldDescription>{t("modelKeys:projectHelp")}</FieldDescription>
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
              <FieldLabel htmlFor={`${id}-ttl`}>{t("modelKeys:fields.ttlDays")}</FieldLabel>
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
              <FieldDescription>{t("modelKeys:ttlHelp", { max: maxTTLDays })}</FieldDescription>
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
              <FieldDescription>{t("modelKeys:patternsHelp")}</FieldDescription>
              <FieldError errors={[errors.model_patterns]} />
            </Field>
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
              <Button type="button" variant="outline" disabled={isSubmitting} onClick={close}>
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
    </Dialog>
  );
}
