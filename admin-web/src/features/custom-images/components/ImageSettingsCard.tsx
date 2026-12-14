import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { type CustomImage, customImageKeys } from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImageSettingsCardProps = { tenant: string; image: CustomImage; readOnly?: boolean };

export function ImageSettingsCard({ tenant, image, readOnly = false }: ImageSettingsCardProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const [scopeValid, setScopeValid] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({
    name: z
      .string()
      .trim()
      .min(1, t("customImages:validation.name"))
      .max(100, t("customImages:validation.name")),
    description: z.string().trim().max(500, t("customImages:validation.description")),
    auto_rebuild: z.boolean(),
    allowed_project_ids: z.array(z.string()),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: image.name,
      description: image.description,
      auto_rebuild: image.auto_rebuild,
      allowed_project_ids: image.allowed_project_ids,
    },
  });
  const { errors, isDirty } = form.formState;
  const save = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
        body: {
          name: v.name,
          description: v.description,
          auto_rebuild: v.auto_rebuild,
          ...(image.scope === "tenant" ? { allowed_project_ids: v.allowed_project_ids } : {}),
        },
      }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: t("customImages:saved"),
    toastError: false,
    onSuccess: (img) =>
      form.reset({
        name: img.name,
        description: img.description,
        auto_rebuild: img.auto_rebuild,
        allowed_project_ids: img.allowed_project_ids,
      }),
  });
  return (
    <Card>
      <form
        noValidate
        onSubmit={form.handleSubmit((v) => {
          if (readOnly || (image.scope === "tenant" && !scopeValid)) return;
          setError(null);
          save.mutate(v, { onError: setError });
        })}
      >
        <CardHeader>
          <CardTitle>{t("customImages:tabs.settings")}</CardTitle>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={imageErrorMessage(error, "update")} />
            ) : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor="cim-edit-name">{t("customImages:fields.name")}</FieldLabel>
              <Input
                id="cim-edit-name"
                disabled={readOnly}
                aria-invalid={Boolean(errors.name)}
                {...form.register("name")}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            <Field data-invalid={Boolean(errors.description)}>
              <FieldLabel htmlFor="cim-edit-description">
                {t("customImages:fields.description")}
              </FieldLabel>
              <Textarea
                id="cim-edit-description"
                rows={2}
                disabled={readOnly}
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
                    id="cim-edit-auto-rebuild"
                    disabled={readOnly}
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                )}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="cim-edit-auto-rebuild">
                  {t("customImages:fields.autoRebuild")}
                </FieldLabel>
                <HelpTip content={t("customImages:autoRebuildHelp")} />
              </div>
            </Field>
            {image.scope === "tenant" ? (
              <Field>
                <FieldLabel>{t("customImages:fields.allowedProjects")}</FieldLabel>
                <Controller
                  control={form.control}
                  name="allowed_project_ids"
                  render={({ field }) => (
                    <ProjectScopePicker
                      tenant={tenant}
                      idPrefix="cim-edit-allowed"
                      label={t("customImages:fields.allowedProjects")}
                      value={field.value}
                      onChange={field.onChange}
                      onValidChange={setScopeValid}
                      disabled={readOnly}
                    />
                  )}
                />
              </Field>
            ) : null}
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end">
          <Button
            type="submit"
            disabled={
              readOnly || !isDirty || (image.scope === "tenant" && !scopeValid) || save.isPending
            }
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}
