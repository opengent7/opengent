import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { Link, useBlocker, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import { useState } from "react";
import { Controller, FormProvider, useForm, useFormState, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { customImageKeys } from "~/features/custom-images/api";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import { SpecErrorAlert } from "~/features/custom-images/components/SpecErrorAlert";
import { SpecFields } from "~/features/custom-images/components/SpecFields";
import { SpecPreview } from "~/features/custom-images/components/SpecPreview";
import { imageErrorMessage } from "~/features/custom-images/errors";
import {
  EMPTY_SPEC_FORM,
  KEY_RE,
  type SpecFormValues,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";
import { useImageReadOnly, useImageScopes } from "~/features/custom-images/useImageAccess";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { suggestSlug } from "~/features/projects/slug";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type CreateCustomImagePageProps = { tenant: string; project?: string };

export function CreateCustomImagePage({ tenant, project }: CreateCustomImagePageProps) {
  const { t } = useTranslation(["customImages", "nav", "common"]);
  const navigate = useNavigate();
  const readOnly = useImageReadOnly();
  const scopes = useImageScopes();
  const [scopeValid, setScopeValid] = useState(true);
  const projects = useQuery(tenantProjectsQuery(tenant));
  const projectOptions = (projects.data ?? [])
    .filter((p) => p.status === "active")
    .filter((p) => scopes.projectIds === "all" || scopes.projectIds.includes(p.id))
    .map((p) => ({ value: p.id, label: p.name }));
  const [error, setError] = useState<unknown>(null);

  const schema = z
    .object({
      scope: z.enum(["tenant", "project"]),
      project_id: z.string(),
      key: z.string().trim().regex(KEY_RE, t("customImages:validation.key")),
      name: z
        .string()
        .trim()
        .min(1, t("customImages:validation.name"))
        .max(100, t("customImages:validation.name")),
      description: z.string().trim().max(500, t("customImages:validation.description")),
      allowed_project_ids: z.array(z.string()),
      auto_rebuild: z.boolean(),
      spec: specFormSchema(),
    })
    .superRefine((v, ctx) => {
      if (v.scope === "project" && !v.project_id) {
        ctx.addIssue({
          code: "custom",
          path: ["project_id"],
          message: t("customImages:validation.project"),
        });
      }
    });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      scope: scopes.tenantScope && !project ? "tenant" : "project",
      project_id: project ?? "",
      key: "",
      name: "",
      description: "",
      allowed_project_ids: [],
      auto_rebuild: true,
      spec: EMPTY_SPEC_FORM,
    },
  });
  const { errors } = form.formState;
  const { isDirty, dirtyFields } = useFormState({ control: form.control });
  // 未保存草稿保护：站内跳转弹确认，刷新 / 关闭标签页交给浏览器原生提示；保存成功跳转带 ignoreBlocker 绕过。
  const blocker = useBlocker({
    shouldBlockFn: () => isDirty,
    enableBeforeUnload: isDirty,
    withResolver: true,
  });
  const scope = useWatch({ control: form.control, name: "scope" });
  const specValues = useWatch({ control: form.control, name: "spec" }) as SpecFormValues;

  const create = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.create({
        body: {
          key: v.key,
          name: v.name,
          description: v.description,
          auto_rebuild: v.auto_rebuild,
          spec: toSpec(v.spec),
          ...(v.scope === "project"
            ? { project_id: v.project_id }
            : { allowed_project_ids: v.allowed_project_ids }),
        },
      }),
    invalidate: [customImageKeys.all(tenant)],
    success: t("customImages:created"),
    error: (err) => imageErrorMessage(err, "save"),
    onSuccess: (img) =>
      navigate({
        to: "/t/$tenantSlug/config/custom-images/$imageId",
        params: { tenantSlug: tenant, imageId: img.id },
        ignoreBlocker: true,
      }),
  });

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Button
          variant="link"
          className="h-7 w-fit px-0 text-muted-foreground hover:text-foreground hover:no-underline"
          nativeButton={false}
          render={<Link to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }} />}
        >
          <ChevronLeftIcon data-icon="inline-start" />
          {t("nav:items.customImages")}
        </Button>
        <PageHeader title={t("customImages:create")} />
      </div>
      <FormProvider {...form}>
        <form
          noValidate
          className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,32rem)]"
          onSubmit={form.handleSubmit((v) => {
            if (readOnly || (v.scope === "tenant" && !scopeValid)) return;
            setError(null);
            create.mutate(v, { onError: setError });
          })}
        >
          <div className="flex min-w-0 flex-col gap-6">
            <ImageReadOnlyNote />
            {error ? <SpecErrorAlert error={error} context="save" /> : null}
            <Card>
              <CardHeader>
                <CardTitle>{t("customImages:basics")}</CardTitle>
              </CardHeader>
              <CardContent>
                <FieldGroup>
                  <Field>
                    <FieldLabel>{t("customImages:fields.scope")}</FieldLabel>
                    <Controller
                      control={form.control}
                      name="scope"
                      render={({ field }) => (
                        <ToggleGroup
                          variant="outline"
                          aria-label={t("customImages:fields.scope")}
                          value={[field.value]}
                          onValueChange={(v) => {
                            const next = v[0] as Values["scope"] | undefined;
                            if (next) field.onChange(next);
                          }}
                        >
                          <ToggleGroupItem value="tenant" disabled={!scopes.tenantScope}>
                            {t("customImages:scope.tenant")}
                          </ToggleGroupItem>
                          <ToggleGroupItem value="project">
                            {t("customImages:scope.project")}
                          </ToggleGroupItem>
                        </ToggleGroup>
                      )}
                    />
                    <FieldDescription>{t(`customImages:scope.${scope}Help`)}</FieldDescription>
                  </Field>
                  {scope === "project" ? (
                    <Field data-invalid={Boolean(errors.project_id)}>
                      <FieldLabel>{t("customImages:fields.project")}</FieldLabel>
                      <Controller
                        control={form.control}
                        name="project_id"
                        render={({ field }) => (
                          <OptionSelect
                            label={t("customImages:fields.project")}
                            value={field.value || undefined}
                            placeholder={t("customImages:pickProject")}
                            options={projectOptions}
                            onChange={field.onChange}
                          />
                        )}
                      />
                      <FieldError errors={[errors.project_id]} />
                    </Field>
                  ) : (
                    <Field>
                      <FieldLabel>{t("customImages:fields.allowedProjects")}</FieldLabel>
                      <Controller
                        control={form.control}
                        name="allowed_project_ids"
                        render={({ field }) => (
                          <ProjectScopePicker
                            tenant={tenant}
                            idPrefix="cim-allowed"
                            label={t("customImages:fields.allowedProjects")}
                            value={field.value}
                            onChange={field.onChange}
                            onValidChange={setScopeValid}
                            disabled={readOnly}
                          />
                        )}
                      />
                    </Field>
                  )}
                  <Field data-invalid={Boolean(errors.name)}>
                    <FieldLabel htmlFor="cim-name">{t("customImages:fields.name")}</FieldLabel>
                    <Input
                      id="cim-name"
                      aria-invalid={Boolean(errors.name)}
                      {...form.register("name", {
                        onChange: (e: { target: { value: string } }) => {
                          if (!dirtyFields.key) {
                            form.setValue("key", suggestSlug(e.target.value), {
                              shouldValidate: Boolean(errors.key),
                            });
                          }
                        },
                      })}
                    />
                    <FieldError errors={[errors.name]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.key)}>
                    <FieldLabel htmlFor="cim-key">{t("customImages:fields.key")}</FieldLabel>
                    <Input
                      id="cim-key"
                      className="font-mono"
                      aria-invalid={Boolean(errors.key)}
                      {...form.register("key")}
                    />
                    <FieldDescription>{t("customImages:keyHelp")}</FieldDescription>
                    <FieldError errors={[errors.key]} />
                  </Field>
                  <Field data-invalid={Boolean(errors.description)}>
                    <FieldLabel htmlFor="cim-description">
                      {t("customImages:fields.description")}
                    </FieldLabel>
                    <Textarea
                      id="cim-description"
                      rows={2}
                      aria-invalid={Boolean(errors.description)}
                      {...form.register("description")}
                    />
                    <FieldError errors={[errors.description]} />
                  </Field>
                  <Field orientation="horizontal">
                    <Controller
                      control={form.control}
                      name="auto_rebuild"
                      render={({ field }) => (
                        <Switch
                          id="cim-auto-rebuild"
                          checked={field.value}
                          onCheckedChange={field.onChange}
                        />
                      )}
                    />
                    <FieldContent>
                      <FieldLabel htmlFor="cim-auto-rebuild">
                        {t("customImages:fields.autoRebuild")}
                      </FieldLabel>
                      <FieldDescription>{t("customImages:autoRebuildHelp")}</FieldDescription>
                    </FieldContent>
                  </Field>
                </FieldGroup>
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t("customImages:specTitle")}</CardTitle>
              </CardHeader>
              <CardContent>
                <SpecFields />
              </CardContent>
            </Card>
            <div className="flex justify-end gap-2">
              <Button
                type="button"
                variant="ghost"
                disabled={create.isPending}
                nativeButton={false}
                render={
                  <Link to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }} />
                }
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                disabled={readOnly || (scope === "tenant" && !scopeValid) || create.isPending}
              >
                {create.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.create")}
              </Button>
            </div>
          </div>
          <div className="min-w-0">
            <SpecPreview tenant={tenant} spec={toSpec(specValues)} />
          </div>
        </form>
      </FormProvider>
      <ConfirmDialog
        open={blocker.status === "blocked"}
        onOpenChange={(open) => {
          if (!open) blocker.reset?.();
        }}
        title={t("common:unsavedChanges.title")}
        description={t("common:unsavedChanges.description")}
        confirmLabel={t("common:unsavedChanges.discard")}
        destructive
        onConfirm={async () => {
          blocker.proceed?.();
        }}
      />
    </div>
  );
}
