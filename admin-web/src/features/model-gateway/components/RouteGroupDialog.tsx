import { zodResolver } from "@hookform/resolvers/zod";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
import { Textarea } from "~/components/ui/textarea";
import { MODEL_SLUG_RE, modelGatewayKeys, type RouteGroup } from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type RouteGroupDialogProps = {
  tenant: string;
  initial: RouteGroup | null;
  onClose: () => void;
  onSaved?: (group: RouteGroup) => void;
};

/**
 * 新建路由组草稿，或修改名称、对外模型名与说明（修改时带 expected_version，并发修改返回 CONFLICT）。已发布的路由组改对外模型名立即
 * 生效、旧名不再可用（第 238 项），改名时提示正在使用旧名的会话需要重新选择模型。
 */
export function RouteGroupDialog({ tenant, initial, onClose, onSaved }: RouteGroupDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({
    name: z
      .string()
      .trim()
      .min(1, t("modelGateway:validation.name"))
      .max(100, t("modelGateway:validation.name")),
    model_slug: z.string().trim().regex(MODEL_SLUG_RE, t("modelGateway:validation.modelSlug")),
    description: z.string().trim().max(1000, t("modelGateway:validation.description")),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: initial?.name ?? "",
      model_slug: initial?.model_slug ?? "",
      description: initial?.description ?? "",
    },
  });
  const { errors } = form.formState;
  const slug = useWatch({ control: form.control, name: "model_slug" }) ?? "";
  const renamingPublished =
    Boolean(initial?.published_revision_id) && slug.trim() !== (initial?.model_slug ?? "");
  const save = useApiMutation({
    mutationFn: (v: Values) =>
      initial
        ? api.modelRouteGroups.update({
            path: { route_group: initial.id },
            body: { ...v, expected_version: initial.draft_version },
          })
        : api.modelRouteGroups.create({ body: { ...v, strategy: "order" } }),
    invalidate: [
      modelGatewayKeys.routeGroups(tenant),
      ...(initial ? [modelGatewayKeys.routeGroup(tenant, initial.id)] : []),
    ],
    success: initial
      ? t("modelGateway:routeGroups.updated")
      : t("modelGateway:routeGroups.created"),
    error: (err) => gatewayErrorMessage(err, "routeGroupSave"),
    onSuccess: (result) => {
      onSaved?.(result);
      onClose();
    },
  });
  return (
    <Dialog open onOpenChange={(o) => !o && !save.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("modelGateway:routeGroups.edit", { name: initial.name })
              : t("modelGateway:routeGroups.create")}
          </DialogTitle>
          <DialogDescription>{t("modelGateway:routeGroups.dialogDescription")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            save.mutate(v, { onError: setError });
          })}
        >
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={gatewayErrorMessage(error, "routeGroupSave")} />
            ) : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor="mrg-name">
                {t("modelGateway:routeGroups.fields.name")}
              </FieldLabel>
              <Input
                id="mrg-name"
                autoFocus
                aria-invalid={Boolean(errors.name)}
                {...form.register("name")}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            <Field data-invalid={Boolean(errors.model_slug)}>
              <FieldLabel htmlFor="mrg-slug">
                {t("modelGateway:routeGroups.fields.slug")}
              </FieldLabel>
              <Input
                id="mrg-slug"
                className="font-mono"
                aria-invalid={Boolean(errors.model_slug)}
                {...form.register("model_slug")}
              />
              <FieldDescription>{t("modelGateway:routeGroups.slugHelp")}</FieldDescription>
              <FieldError errors={[errors.model_slug]} />
            </Field>
            {renamingPublished ? (
              <Alert data-testid="route-group-rename-warning">
                <TriangleAlertIcon />
                <AlertTitle>{t("modelGateway:routeGroups.renameWarningTitle")}</AlertTitle>
                <AlertDescription>
                  {t("modelGateway:routeGroups.renameWarning", { slug: initial?.model_slug })}
                </AlertDescription>
              </Alert>
            ) : null}
            <Field data-invalid={Boolean(errors.description)}>
              <FieldLabel htmlFor="mrg-description">
                {t("modelGateway:routeGroups.fields.description")}
              </FieldLabel>
              <Textarea
                id="mrg-description"
                aria-invalid={Boolean(errors.description)}
                {...form.register("description")}
              />
              <FieldError errors={[errors.description]} />
            </Field>
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button type="button" variant="outline" disabled={save.isPending} onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
