import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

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
import { type CustomImage, customImageKeys } from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type ImageSettingsCardProps = { tenant: string; image: CustomImage };

/** 镜像设置：名称、说明、自动重建与租户公用镜像的可用项目（规范的修改走新修订）。 */
export function ImageSettingsCard({ tenant, image }: ImageSettingsCardProps) {
  const { t } = useTranslation(["customImages", "common"]);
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
    error: (err) => imageErrorMessage(err, "update"),
    onSuccess: (img) =>
      form.reset({
        name: img.name,
        description: img.description,
        auto_rebuild: img.auto_rebuild,
        allowed_project_ids: img.allowed_project_ids,
      }),
  });
  return (
    <Card className="max-w-2xl">
      <form
        noValidate
        onSubmit={form.handleSubmit((v) => {
          setError(null);
          save.mutate(v, { onError: setError });
        })}
      >
        <CardHeader>
          <CardTitle>{t("customImages:tabs.settings")}</CardTitle>
          <CardDescription>{t("customImages:settingsHelp")}</CardDescription>
        </CardHeader>
        <CardContent className="pt-4">
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={imageErrorMessage(error, "update")} />
            ) : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor="cim-edit-name">{t("customImages:fields.name")}</FieldLabel>
              <Input
                id="cim-edit-name"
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
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                )}
              />
              <FieldContent>
                <FieldLabel htmlFor="cim-edit-auto-rebuild">
                  {t("customImages:fields.autoRebuild")}
                </FieldLabel>
                <FieldDescription>{t("customImages:autoRebuildHelp")}</FieldDescription>
              </FieldContent>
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
                    />
                  )}
                />
              </Field>
            ) : null}
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end pt-4">
          <Button type="submit" disabled={!isDirty || save.isPending}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}
