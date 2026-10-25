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
};

type CreateModelKeyDialogProps = {
  tenant: string;
  maxTTLDays: number;
  defaultTTLDays: number;
  onCreate: (input: CreateModelKeyInput) => Promise<CreatedModelVirtualKey>;
  onClose: () => void;
};

type FormValues = { project_id: string; name: string; ttl_days: number; model_patterns: string };

/** 签发模型 API Key：项目（必选，本人所在的活动项目）、名称、有效期（不超过租户上限）与可选的模型名模式。 */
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
  });
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: { project_id: "", name: "", ttl_days: defaultTTLDays, model_patterns: "" },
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
      <DialogContent className="sm:max-w-md" showCloseButton={false}>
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
            <DialogFooter>
              <Button type="button" variant="ghost" disabled={isSubmitting} onClick={close}>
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
