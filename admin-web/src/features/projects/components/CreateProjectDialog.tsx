import { zodResolver } from "@hookform/resolvers/zod";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { projectListAndPagesFilters, upsertProjectInCache } from "~/features/projects/api";
import { SLUG_PATTERN, suggestSlug } from "~/features/projects/slug";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type CreateProjectDialogProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function CreateProjectDialog({ tenant, open, onOpenChange }: CreateProjectDialogProps) {
  const { t } = useTranslation(["projects", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const schema = z.object({
    name: z.string().trim().min(1, t("projects:validation.name")).max(100),
    slug: z.string().regex(SLUG_PATTERN, t("projects:validation.slug")),
    description: z.string().max(1000),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { name: "", slug: "", description: "" },
  });
  const create = useApiMutation({
    mutationFn: (v: Values) =>
      api.projects.create({ headers: { "X-OpenGent-Tenant": tenant }, body: v }),
    invalidateFilters: () => [
      ...projectListAndPagesFilters(tenant),
      { queryKey: tenantKeys.activeProjectWithMemberProbe(tenant), exact: true },
    ],
    awaitInvalidation: false,
    success: t("projects:created"),
    toastError: false,
    onSuccess: async (p) => {
      if (!(await upsertProjectInCache(queryClient, tenant, p))) return;
      close(false);
      return navigate({
        to: "/t/$tenantSlug/projects/$projectId",
        params: { tenantSlug: tenant, projectId: p.id },
      });
    },
  });

  function close(next: boolean) {
    if (!next) {
      form.reset();
      create.reset();
    }
    onOpenChange(next);
  }

  const { errors, dirtyFields, isDirty } = form.formState;
  const guard = useDirtyGuard({
    dirty: isDirty,
    blocked: create.isPending,
    onClose: () => close(false),
  });
  return (
    <Dialog open={open} onOpenChange={(next) => (next ? close(true) : guard.onOpenChange(false))}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("projects:create.title")}</DialogTitle>
        </DialogHeader>
        <form onSubmit={form.handleSubmit((v) => create.mutate(v))} noValidate>
          <FieldGroup>
            {create.error ? <ErrorAlert error={create.error} /> : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor="project-name">{t("projects:fields.name")}</FieldLabel>
              <Input
                id="project-name"
                autoFocus
                aria-invalid={Boolean(errors.name)}
                {...form.register("name", {
                  onChange: (e: { target: { value: string } }) => {
                    if (!dirtyFields.slug) form.setValue("slug", suggestSlug(e.target.value));
                  },
                })}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            <Field data-invalid={Boolean(errors.slug)}>
              <FieldLabel htmlFor="project-slug">{t("projects:fields.slug")}</FieldLabel>
              <Input
                id="project-slug"
                className="font-mono"
                aria-invalid={Boolean(errors.slug)}
                {...form.register("slug", { setValueAs: (v: string) => v.trim() })}
              />
              <FieldDescription>{t("projects:create.slugHelp")}</FieldDescription>
              <FieldError errors={[errors.slug]} />
            </Field>
            <Field data-invalid={Boolean(errors.description)}>
              <FieldLabel htmlFor="project-description">
                {t("projects:fields.description")}
              </FieldLabel>
              <Textarea
                id="project-description"
                rows={3}
                maxLength={1000}
                aria-invalid={Boolean(errors.description)}
                {...form.register("description")}
              />
              <FieldError errors={[errors.description]} />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={create.isPending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={create.isPending}>
                {create.isPending ? <Spinner data-icon="inline-start" /> : null}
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
