import type { components } from "@opengent/sdk";
import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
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
  type UpstreamModel,
} from "~/features/model-gateway/api";
import { UpstreamModelPicker } from "~/features/model-gateway/components/UpstreamModelPicker";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type ModelPrice = components["schemas"]["ModelPrice"];

type CatalogDialogProps = {
  tenant: string;
  provider: GatewayProvider;
  initial: CatalogEntry | null;
  /** 新建时预填的上游模型（模型同步列出的"上游有、目录没有"），保存前仍可修改。 */
  prefill?: UpstreamModel;
  onClose: () => void;
};

/** 新建时按供应商已配置的协议端点或上游类型预选协议。 */
function defaultProtocols(p: GatewayProvider): Protocol[] {
  const configured: Protocol[] = [];
  if (p.chat_base_url) configured.push("chat");
  if (p.responses_base_url) configured.push("responses");
  if (p.anthropic_base_url) configured.push("anthropic");
  if (configured.length > 0) return configured;
  if (p.base_api === "anthropic") return ["anthropic"];
  if (p.base_api === "responses") return ["responses"];
  if (p.base_api === "chat") return ["chat"];
  if (p.upstream_provider === "anthropic") return ["anthropic"];
  if (p.upstream_provider === "openai") return ["responses", "chat"];
  return ["chat"];
}

/** 每百万 Token 的价格：十进制字符串，最多 7 位整数、10 位小数，且不超过 1,000,000（与接口 ModelPrice 一致）。 */
export const PRICE_RE = /^[0-9]{1,7}(\.[0-9]{1,10})?$/;
const validPrice = (v: string) => PRICE_RE.test(v) && Number(v) <= 1_000_000;
const PRICE_FIELDS = ["input", "output", "cache_read", "cache_write"] as const;
const PRICE_LABEL = {
  input: "priceInput",
  output: "priceOutput",
  cache_read: "priceCacheRead",
  cache_write: "priceCacheWrite",
} as const;

/**
 * 发布后端模型到模型目录。`backend_model` 与 `backend_route_ref`（外部平台的分组 / 通道）是条目的身份，创建后不能修改。
 * 新建时可以"从上游获取"模型列表并选择后端模型（UpstreamModelPicker）。
 */
export function CatalogDialog({ tenant, provider, initial, prefill, onClose }: CatalogDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [error, setError] = useState<unknown>(null);
  const external = provider.provider_kind === "external_connector";
  const schema = z
    .object({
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
      // 价格（M6 L 阶段 3）：开启时输入与输出必填，缓存读 / 写可留空。
      price_enabled: z.boolean(),
      input: z.string().trim(),
      output: z.string().trim(),
      cache_read: z.string().trim(),
      cache_write: z.string().trim(),
    })
    .superRefine((v, ctx) => {
      if (!v.price_enabled) return;
      for (const key of PRICE_FIELDS) {
        const value = v[key];
        if (value === "") {
          if (key === "input" || key === "output") {
            ctx.addIssue({
              code: "custom",
              path: [key],
              message: t("modelGateway:validation.priceRequired"),
            });
          }
        } else if (!validPrice(value)) {
          ctx.addIssue({
            code: "custom",
            path: [key],
            message: t("modelGateway:validation.price"),
          });
        }
      }
    });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      backend_model: initial?.backend_model ?? prefill?.id ?? "",
      backend_route_ref: initial?.backend_route_ref ?? "",
      model_slug: initial?.model_slug ?? "",
      display_name: initial?.display_name ?? prefill?.display_name?.slice(0, 128) ?? "",
      protocols: initial?.protocols ?? defaultProtocols(provider),
      context_tokens: initial?.context_tokens
        ? String(initial.context_tokens)
        : prefill?.context_tokens
          ? String(prefill.context_tokens)
          : "",
      enabled: initial?.enabled ?? true,
      price_enabled: initial?.price !== undefined,
      input: initial?.price?.input_per_mtok ?? "",
      output: initial?.price?.output_per_mtok ?? "",
      cache_read: initial?.price?.cache_read_per_mtok ?? "",
      cache_write: initial?.price?.cache_write_per_mtok ?? "",
    },
  });
  const priceEnabled = useWatch({ control: form.control, name: "price_enabled" });
  const { errors } = form.formState;
  const save = useApiMutation({
    mutationFn: (v: Values) => {
      const price: ModelPrice | undefined = v.price_enabled
        ? {
            currency: "USD",
            input_per_mtok: v.input,
            output_per_mtok: v.output,
            ...(v.cache_read ? { cache_read_per_mtok: v.cache_read } : {}),
            ...(v.cache_write ? { cache_write_per_mtok: v.cache_write } : {}),
          }
        : undefined;
      const common = {
        model_slug: v.model_slug,
        display_name: v.display_name,
        protocols: v.protocols,
        enabled: v.enabled,
      };
      if (initial) {
        return api.modelGateway.updateModelCatalogEntry({
          path: { provider: provider.id, model: initial.id },
          // 0 表示未知（清空上下文长度）；price 整体替换，关闭价格时用 clear_price 删除。
          body: {
            ...common,
            context_tokens: v.context_tokens ? Number(v.context_tokens) : 0,
            ...(price ? { price } : initial.price ? { clear_price: true } : {}),
          },
        });
      }
      return api.modelGateway.createModelCatalogEntry({
        path: { provider: provider.id },
        body: {
          ...common,
          backend_model: v.backend_model,
          backend_route_ref: v.backend_route_ref || undefined,
          context_tokens: v.context_tokens ? Number(v.context_tokens) : undefined,
          price,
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
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgm-backend">
                    {t("modelGateway:models.fields.backendModel")}
                  </FieldLabel>
                  <HelpTip content={t("modelGateway:models.backendHelp")} />
                </div>
                <Input
                  id="mgm-backend"
                  className="font-mono"
                  disabled={initial !== null}
                  aria-invalid={Boolean(errors.backend_model)}
                  {...form.register("backend_model")}
                />
                <FieldError errors={[errors.backend_model]} />
                {initial === null ? (
                  <UpstreamModelPicker
                    provider={provider}
                    onPick={(m) => {
                      form.setValue("backend_model", m.id, { shouldValidate: true });
                      // 只补空着的字段，不覆盖管理员已经填写的内容。
                      if (m.display_name && !form.getValues("display_name")) {
                        form.setValue("display_name", m.display_name.slice(0, 128));
                      }
                      if (m.context_tokens && !form.getValues("context_tokens")) {
                        form.setValue("context_tokens", String(m.context_tokens));
                      }
                    }}
                  />
                ) : null}
              </Field>
              {external ? (
                <Field data-invalid={Boolean(errors.backend_route_ref)}>
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor="mgm-route-ref">
                      {t("modelGateway:models.fields.routeRef")}
                    </FieldLabel>
                    <HelpTip content={t("modelGateway:models.routeRefHelp")} />
                  </div>
                  <Input
                    id="mgm-route-ref"
                    className="font-mono"
                    disabled={initial !== null}
                    aria-invalid={Boolean(errors.backend_route_ref)}
                    {...form.register("backend_route_ref")}
                  />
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
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="mgm-context">
                    {t("modelGateway:models.fields.contextTokens")}
                  </FieldLabel>
                  <HelpTip content={t("modelGateway:models.contextHelp")} />
                </div>
                <Input
                  id="mgm-context"
                  inputMode="numeric"
                  className="tabular-nums"
                  aria-invalid={Boolean(errors.context_tokens)}
                  {...form.register("context_tokens")}
                />
                <FieldError errors={[errors.context_tokens]} />
              </Field>
              <FieldSet>
                <div className="flex items-center gap-1.5">
                  <FieldLegend variant="label" className="mb-0">
                    {t("modelGateway:models.priceLegend")}
                  </FieldLegend>
                  <HelpTip content={t("modelGateway:models.priceHelp")} />
                </div>
                <Field orientation="horizontal">
                  <Controller
                    control={form.control}
                    name="price_enabled"
                    render={({ field }) => (
                      <Switch
                        id="mgm-price-enabled"
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    )}
                  />
                  <FieldLabel htmlFor="mgm-price-enabled">
                    {t("modelGateway:models.setPrice")}
                  </FieldLabel>
                </Field>
                {priceEnabled ? (
                  <div className="grid gap-4 sm:grid-cols-2">
                    <Field className="sm:col-span-2">
                      <FieldLabel>{t("modelGateway:models.currency")}</FieldLabel>
                      <FieldDescription>{t("modelGateway:models.usdCurrency")}</FieldDescription>
                    </Field>
                    {PRICE_FIELDS.map((key) => (
                      <Field key={key} data-invalid={Boolean(errors[key])}>
                        <FieldLabel htmlFor={`mgm-price-${key}`}>
                          {t(`modelGateway:models.${PRICE_LABEL[key]}`)}
                        </FieldLabel>
                        <Input
                          id={`mgm-price-${key}`}
                          inputMode="decimal"
                          className="tabular-nums"
                          aria-invalid={Boolean(errors[key])}
                          {...form.register(key)}
                        />
                        <FieldError errors={[errors[key]]} />
                      </Field>
                    ))}
                    <FieldDescription className="sm:col-span-2">
                      {t("modelGateway:models.cachePriceHelp")}
                    </FieldDescription>
                  </div>
                ) : null}
              </FieldSet>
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
