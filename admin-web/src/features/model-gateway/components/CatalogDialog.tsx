import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  BACKEND_MODEL_RE,
  type CatalogEntry,
  type GatewayProvider,
  MODEL_SLUG_RE,
  modelGatewayKeys,
  type Protocol,
  PROTOCOLS,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type CatalogDialogProps = {
  tenant: string;
  provider: GatewayProvider;
  initial: CatalogEntry | null;
  onClose: () => void;
};

/** 新建时按上游供应商预选协议。 */
function defaultProtocols(p: GatewayProvider): Protocol[] {
  if (p.upstream_provider === "anthropic") return ["anthropic"];
  if (p.upstream_provider === "openai") return ["responses", "chat"];
  return ["chat"];
}

/**
 * 发布后端模型到模型目录。`backend_model` 与 `backend_route_ref`（外部平台的分组 / 通道）是条目的身份，创建后不能修改。
 */
export function CatalogDialog({ tenant, provider, initial, onClose }: CatalogDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const external = provider.provider_kind === "external_connector";
  const schema = z.object({
    backend_model: z
      .string()
      .trim()
      .regex(BACKEND_MODEL_RE, t("modelGateway:validation.backendModel")),
    backend_route_ref: z.string().trim().max(256),
    model_slug: z.string().trim().regex(MODEL_SLUG_RE, t("modelGateway:validation.modelSlug")),
    display_name: z.string().trim().max(128),
    protocols: z.array(z.enum(PROTOCOLS)).min(1, t("modelGateway:validation.protocols")),
    context_tokens: z
      .string()
      .trim()
      .refine(
        (v) => v === "" || (/^\d+$/.test(v) && Number(v) <= 100_000_000),
        t("modelGateway:validation.contextTokens"),
      ),
    enabled: z.boolean(),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      backend_model: initial?.backend_model ?? "",
      backend_route_ref: initial?.backend_route_ref ?? "",
      model_slug: initial?.model_slug ?? "",
      display_name: initial?.display_name ?? "",
      protocols: initial?.protocols ?? defaultProtocols(provider),
      context_tokens: initial?.context_tokens ? String(initial.context_tokens) : "",
      enabled: initial?.enabled ?? true,
    },
  });
  const { errors } = form.formState;
  const save = useApiMutation({
    mutationFn: (v: Values) => {
      const common = {
        model_slug: v.model_slug,
        display_name: v.display_name,
        protocols: v.protocols,
        enabled: v.enabled,
      };
      if (initial) {
        return api.modelGateway.updateModelCatalogEntry({
          path: { provider: provider.id, model: initial.id },
          // 0 表示未知（清空上下文长度）。
          body: { ...common, context_tokens: v.context_tokens ? Number(v.context_tokens) : 0 },
        });
      }
      return api.modelGateway.createModelCatalogEntry({
        path: { provider: provider.id },
        body: {
          ...common,
          backend_model: v.backend_model,
          backend_route_ref: v.backend_route_ref || undefined,
          context_tokens: v.context_tokens ? Number(v.context_tokens) : undefined,
        },
      });
    },
    invalidate: [modelGatewayKeys.models(tenant, provider.id)],
    success: initial ? t("modelGateway:models.updated") : t("modelGateway:models.created"),
    error: (err) => gatewayErrorMessage(err, "modelSave"),
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !save.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("modelGateway:models.edit", { name: initial.model_slug })
              : t("modelGateway:models.create")}
          </DialogTitle>
          <DialogDescription>{t("modelGateway:models.dialogDescription")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            save.mutate(v, { onError: setError });
          })}
        >
          <div className="max-h-[65vh] overflow-y-auto">
            <FieldGroup>
              {error ? (
                <ErrorAlert error={error} message={gatewayErrorMessage(error, "modelSave")} />
              ) : null}
              <Field data-invalid={Boolean(errors.backend_model)}>
                <FieldLabel htmlFor="mgm-backend">
                  {t("modelGateway:models.fields.backendModel")}
                </FieldLabel>
                <Input
                  id="mgm-backend"
                  className="font-mono"
                  disabled={initial !== null}
                  aria-invalid={Boolean(errors.backend_model)}
                  {...form.register("backend_model")}
                />
                <FieldDescription>{t("modelGateway:models.backendHelp")}</FieldDescription>
                <FieldError errors={[errors.backend_model]} />
              </Field>
              {external ? (
                <Field data-invalid={Boolean(errors.backend_route_ref)}>
                  <FieldLabel htmlFor="mgm-route-ref">
                    {t("modelGateway:models.fields.routeRef")}
                  </FieldLabel>
                  <Input
                    id="mgm-route-ref"
                    className="font-mono"
                    disabled={initial !== null}
                    aria-invalid={Boolean(errors.backend_route_ref)}
                    {...form.register("backend_route_ref")}
                  />
                  <FieldDescription>{t("modelGateway:models.routeRefHelp")}</FieldDescription>
                  <FieldError errors={[errors.backend_route_ref]} />
                </Field>
              ) : null}
              <Field data-invalid={Boolean(errors.model_slug)}>
                <FieldLabel htmlFor="mgm-slug">{t("modelGateway:models.fields.slug")}</FieldLabel>
                <Input
                  id="mgm-slug"
                  className="font-mono"
                  aria-invalid={Boolean(errors.model_slug)}
                  {...form.register("model_slug")}
                />
                <FieldError errors={[errors.model_slug]} />
              </Field>
              <Field data-invalid={Boolean(errors.display_name)}>
                <FieldLabel htmlFor="mgm-name">
                  {t("modelGateway:models.fields.displayName")}
                </FieldLabel>
                <Input
                  id="mgm-name"
                  aria-invalid={Boolean(errors.display_name)}
                  {...form.register("display_name")}
                />
                <FieldError errors={[errors.display_name]} />
              </Field>
              <FieldSet data-invalid={Boolean(errors.protocols)}>
                <FieldLegend variant="label">
                  {t("modelGateway:models.fields.protocols")}
                </FieldLegend>
                <Controller
                  control={form.control}
                  name="protocols"
                  render={({ field }) => (
                    <div className="flex flex-wrap gap-4">
                      {PROTOCOLS.map((p) => (
                        <Field key={p} orientation="horizontal">
                          <Checkbox
                            id={`mgm-protocol-${p}`}
                            checked={field.value.includes(p)}
                            onCheckedChange={(c) =>
                              field.onChange(
                                c ? [...field.value, p] : field.value.filter((x) => x !== p),
                              )
                            }
                          />
                          <FieldLabel htmlFor={`mgm-protocol-${p}`} className="font-normal">
                            {t(`modelGateway:protocols.${p}`)}
                          </FieldLabel>
                        </Field>
                      ))}
                    </div>
                  )}
                />
                <FieldError errors={[errors.protocols]} />
              </FieldSet>
              <Field data-invalid={Boolean(errors.context_tokens)}>
                <FieldLabel htmlFor="mgm-context">
                  {t("modelGateway:models.fields.contextTokens")}
                </FieldLabel>
                <Input
                  id="mgm-context"
                  inputMode="numeric"
                  className="tabular-nums"
                  aria-invalid={Boolean(errors.context_tokens)}
                  {...form.register("context_tokens")}
                />
                <FieldDescription>{t("modelGateway:models.contextHelp")}</FieldDescription>
                <FieldError errors={[errors.context_tokens]} />
              </Field>
              <Field orientation="horizontal">
                <Controller
                  control={form.control}
                  name="enabled"
                  render={({ field }) => (
                    <Switch
                      id="mgm-enabled"
                      checked={field.value}
                      onCheckedChange={field.onChange}
                    />
                  )}
                />
                <FieldLabel htmlFor="mgm-enabled">
                  {t("modelGateway:models.fields.enabled")}
                </FieldLabel>
              </Field>
            </FieldGroup>
          </div>
          <DialogFooter className="mt-6">
            <Button type="button" variant="ghost" disabled={save.isPending} onClick={onClose}>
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
