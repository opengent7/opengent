import type { components } from "@opengent/sdk";
import { zodResolver } from "@hookform/resolvers/zod";
import { useQueryClient } from "@tanstack/react-query";
import { SearchIcon } from "~/components/icons";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Badge } from "~/components/ui/badge";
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
  catalogRouteFilters,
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
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { formatNumber } from "~/lib/format";

type ModelPrice = components["schemas"]["ModelPrice"];

type CatalogDialogProps = {
  tenant: string;
  provider: GatewayProvider;
  initial: CatalogEntry | null;
  prefill?: UpstreamModel;
  onClose: () => void;
};

function defaultProtocols(p: GatewayProvider): Protocol[] {
  const configured: Protocol[] = [];
  if (p.chat_base_url) configured.push("chat");
  if (p.responses_base_url) configured.push("responses");
  if (p.anthropic_base_url) configured.push("anthropic");
  if (p.gemini_base_url) configured.push("gemini");
  if (configured.length > 0) return configured;
  if (p.base_api === "anthropic") return ["anthropic"];
  if (p.base_api === "responses") return ["responses"];
  if (p.base_api === "gemini") return ["gemini"];
  if (p.base_api === "chat") return ["chat"];
  if (p.upstream_provider === "anthropic") return ["anthropic"];
  if (p.upstream_provider === "gemini") return ["gemini", "chat"];
  if (p.upstream_provider === "openai") return ["responses", "chat"];
  return ["chat"];
}

export const PRICE_RE = /^[0-9]{1,7}(\.[0-9]{1,10})?$/;
const validPrice = (v: string) => PRICE_RE.test(v) && Number(v) <= 1_000_000;
const PRICE_FIELDS = ["input", "output", "cache_read", "cache_write", "cache_write_1h"] as const;
const PRICE_LABEL = {
  input: "priceInput",
  output: "priceOutput",
  cache_read: "priceCacheRead",
  cache_write: "priceCacheWrite",
  cache_write_1h: "priceCacheWrite1h",
} as const;

function sameModelPrice(a: ModelPrice | undefined, b: ModelPrice | undefined): boolean {
  if (!a && !b) return true;
  if (!a || !b) return false;
  return (
    a.currency === b.currency &&
    a.input_per_mtok === b.input_per_mtok &&
    a.output_per_mtok === b.output_per_mtok &&
    (a.cache_read_per_mtok ?? "") === (b.cache_read_per_mtok ?? "") &&
    (a.cache_write_per_mtok ?? "") === (b.cache_write_per_mtok ?? "") &&
    (a.cache_write_1h_per_mtok ?? "") === (b.cache_write_1h_per_mtok ?? "")
  );
}

type LookupCaps = {
  outputTokens?: number;
  reasoning?: boolean;
  toolCall?: boolean;
  vision?: boolean;
  family?: string;
};

async function runLookupModelsDev(args: {
  tenant: string;
  provider: GatewayProvider;
  model: string;
  notFoundNote: string;
  appliedNote: string;
  getDisplayName: () => string;
  setFieldValue: (field: string, value: string | boolean) => void;
  setLookupBusy: (v: boolean) => void;
  setLookupNote: (note: string | null) => void;
  setLookupCaps: (caps: LookupCaps | null) => void;
}): Promise<void> {
  args.setLookupBusy(true);
  args.setLookupNote(null);
  args.setLookupCaps(null);
  try {
    const p = args.provider;
    const providerHint =
      p.upstream_provider && p.upstream_provider !== "openai_compatible"
        ? p.upstream_provider
        : p.chat_base_url ||
          p.responses_base_url ||
          p.anthropic_base_url ||
          p.gemini_base_url ||
          p.upstream_base_url ||
          p.inference_base_url ||
          undefined;
    const res = await api.modelGateway.lookupCatalogMetadata({
      headers: { "X-OpenGent-Tenant": args.tenant },
      query: {
        backend_model: args.model,
        provider_hint: providerHint,
      },
    });
    if (!res.found) {
      args.setLookupNote(args.notFoundNote);
      return;
    }
    if (res.display_name && !args.getDisplayName()) {
      args.setFieldValue("display_name", res.display_name.slice(0, 128));
    }
    if (res.context_tokens) {
      args.setFieldValue("context_tokens", String(res.context_tokens));
    }
    if (res.price) {
      args.setFieldValue("price_enabled", true);
      args.setFieldValue("input", res.price.input_per_mtok);
      args.setFieldValue("output", res.price.output_per_mtok);
      args.setFieldValue("cache_read", res.price.cache_read_per_mtok ?? "");
      args.setFieldValue("cache_write", res.price.cache_write_per_mtok ?? "");
      args.setFieldValue("cache_write_1h", res.price.cache_write_1h_per_mtok ?? "");
    }
    args.setLookupCaps({
      outputTokens: res.output_tokens,
      reasoning: res.reasoning,
      toolCall: res.tool_call,
      vision: res.vision,
      family: res.family,
    });
    args.setLookupNote(args.appliedNote);
  } catch (err) {
    args.setLookupNote(gatewayErrorMessage(err, "modelSave"));
  } finally {
    args.setLookupBusy(false);
  }
}

export function CatalogDialog({ tenant, provider, initial, prefill, onClose }: CatalogDialogProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [error, setError] = useState<unknown>(null);
  const [lookupBusy, setLookupBusy] = useState(false);
  const [lookupNote, setLookupNote] = useState<string | null>(null);
  const [lookupCaps, setLookupCaps] = useState<{
    outputTokens?: number;
    reasoning?: boolean;
    toolCall?: boolean;
    vision?: boolean;
    family?: string;
  } | null>(null);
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
      price_enabled: z.boolean(),
      input: z.string().trim(),
      output: z.string().trim(),
      cache_read: z.string().trim(),
      cache_write: z.string().trim(),
      cache_write_1h: z.string().trim(),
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
      model_slug: initial?.model_slug ?? prefill?.id ?? "",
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
      cache_write_1h: initial?.price?.cache_write_1h_per_mtok ?? "",
    },
  });
  const priceEnabled = useWatch({ control: form.control, name: "price_enabled" });
  const backendModelValue = useWatch({ control: form.control, name: "backend_model" });
  const { errors } = form.formState;

  const handleLookupModelsDev = async () => {
    const model = backendModelValue.trim();
    if (!model) return;
    await runLookupModelsDev({
      tenant,
      provider,
      model,
      notFoundNote: t("modelGateway:models.lookupNotFound"),
      appliedNote: t("modelGateway:models.lookupApplied"),
      getDisplayName: () => form.getValues("display_name"),
      setFieldValue: (field, value) =>
        form.setValue(field as never, value as never, { shouldDirty: true }),
      setLookupBusy,
      setLookupNote,
      setLookupCaps,
    });
  };
  const save = useApiMutation({
    mutationFn: (v: Values) => {
      const price: ModelPrice | undefined = v.price_enabled
        ? {
            currency: initial?.price?.currency || "USD",
            input_per_mtok: v.input,
            output_per_mtok: v.output,
            ...(v.cache_read ? { cache_read_per_mtok: v.cache_read } : {}),
            ...(v.cache_write ? { cache_write_per_mtok: v.cache_write } : {}),
            ...(v.cache_write_1h ? { cache_write_1h_per_mtok: v.cache_write_1h } : {}),
          }
        : undefined;
      const common = {
        model_slug: v.model_slug,
        display_name: v.display_name,
        protocols: v.protocols,
        enabled: v.enabled,
      };
      if (initial) {
        const priceChanged = !sameModelPrice(price, initial.price);
        return api.modelGateway.updateModelCatalogEntry({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { provider: provider.id, model: initial.id },
          body: {
            ...common,
            backend_model: v.backend_model,
            ...(external ? { backend_route_ref: v.backend_route_ref } : {}),
            context_tokens: v.context_tokens ? Number(v.context_tokens) : 0,
            ...(priceChanged
              ? price
                ? { price }
                : initial.price
                  ? { clear_price: true }
                  : {}
              : {}),
          },
        });
      }
      return api.modelGateway.createModelCatalogEntry({
        headers: { "X-OpenGent-Tenant": tenant },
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
    invalidateFilters: () => catalogRouteFilters(queryClient, tenant, provider.id),
    success: initial ? t("modelGateway:models.updated") : t("modelGateway:models.created"),
    toastError: false,
    onSuccess: onClose,
  });
  const guard = useDirtyGuard({
    dirty: form.formState.isDirty,
    blocked: save.isPending,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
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
                  aria-invalid={Boolean(errors.backend_model)}
                  {...form.register("backend_model")}
                />
                <FieldError errors={[errors.backend_model]} />
                <UpstreamModelPicker
                  tenant={tenant}
                  provider={provider}
                  onPick={(m) => {
                    form.setValue("backend_model", m.id, {
                      shouldValidate: true,
                      shouldDirty: true,
                    });
                    if (!form.getValues("model_slug")) {
                      form.setValue("model_slug", m.id, {
                        shouldValidate: true,
                        shouldDirty: true,
                      });
                    }
                    if (m.display_name && !form.getValues("display_name")) {
                      form.setValue("display_name", m.display_name.slice(0, 128), {
                        shouldDirty: true,
                      });
                    }
                    if (m.context_tokens && !form.getValues("context_tokens")) {
                      form.setValue("context_tokens", String(m.context_tokens), {
                        shouldDirty: true,
                      });
                    }
                  }}
                />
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
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5">
                    <FieldLegend variant="label" className="mb-0">
                      {t("modelGateway:models.priceLegend")}
                    </FieldLegend>
                    <HelpTip content={t("modelGateway:models.priceHelp")} />
                  </div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={lookupBusy || !backendModelValue.trim()}
                    onClick={() => void handleLookupModelsDev()}
                  >
                    {lookupBusy ? (
                      <Spinner data-icon="inline-start" />
                    ) : (
                      <SearchIcon data-icon="inline-start" />
                    )}
                    {t("modelGateway:models.lookupRefBtn")}
                  </Button>
                </div>
                {lookupNote ? <p className="text-xs text-muted-foreground">{lookupNote}</p> : null}
                {lookupCaps ? (
                  <div
                    className="flex flex-wrap items-center gap-1.5"
                    data-testid="catalog-lookup-caps"
                  >
                    {lookupCaps.outputTokens ? (
                      <Badge variant="outline" className="text-xs font-normal tabular-nums">
                        {t("modelGateway:models.caps.maxOutput", {
                          tokens: formatNumber(lookupCaps.outputTokens, i18n.language),
                        })}
                      </Badge>
                    ) : null}
                    {lookupCaps.reasoning ? (
                      <Badge variant="secondary" className="text-xs font-normal">
                        {t("modelGateway:models.caps.reasoning")}
                      </Badge>
                    ) : null}
                    {lookupCaps.toolCall ? (
                      <Badge variant="secondary" className="text-xs font-normal">
                        {t("modelGateway:models.caps.toolCall")}
                      </Badge>
                    ) : null}
                    {lookupCaps.vision ? (
                      <Badge variant="secondary" className="text-xs font-normal">
                        {t("modelGateway:models.caps.vision")}
                      </Badge>
                    ) : null}
                    {lookupCaps.family ? (
                      <Badge variant="outline" className="font-mono text-xs font-normal">
                        {lookupCaps.family}
                      </Badge>
                    ) : null}
                  </div>
                ) : null}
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
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={guard.requestClose}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
