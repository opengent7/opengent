import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { Controller, useForm, useWatch } from "react-hook-form";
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
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allCatalogEntriesQuery,
  allGatewayProvidersQuery,
  PROTOCOLS,
  type RouteMemberInput,
  sameMembers,
} from "~/features/model-gateway/api";

type MemberDialogProps = {
  tenant: string;
  /** 已有成员：同一连接、模型与协议不能重复添加。 */
  existing: readonly RouteMemberInput[];
  onAdd: (member: RouteMemberInput) => void;
  onClose: () => void;
};

/** 从模型目录选择成员：连接 → 已启用的目录条目 → 条目支持的协议。只改本地草稿，保存草稿后才提交。 */
export function MemberDialog({ tenant, existing, onAdd, onClose }: MemberDialogProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const providers = useQuery(allGatewayProvidersQuery(tenant));
  const schema = z
    .object({
      provider_id: z.string().min(1, t("modelGateway:validation.memberProvider")),
      entry_id: z.string().min(1, t("modelGateway:validation.memberModel")),
      protocol: z.enum(PROTOCOLS).or(z.literal("")),
    })
    .superRefine((v, ctx) => {
      if (v.protocol === "") {
        ctx.addIssue({
          code: "custom",
          path: ["protocol"],
          message: t("modelGateway:validation.memberProtocol"),
        });
      }
    });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { provider_id: "", entry_id: "", protocol: "" },
  });
  const providerId = useWatch({ control: form.control, name: "provider_id" });
  const entryId = useWatch({ control: form.control, name: "entry_id" });
  const entries = useQuery({
    ...allCatalogEntriesQuery(tenant, providerId),
    enabled: providerId !== "",
  });
  const enabledEntries = (entries.data ?? []).filter((e) => e.enabled);
  const entry = enabledEntries.find((e) => e.id === entryId);
  const { errors } = form.formState;

  const submit = form.handleSubmit((v) => {
    if (!entry || v.protocol === "") return;
    const member: RouteMemberInput = {
      provider_id: v.provider_id,
      backend_model: entry.backend_model,
      backend_route_ref: entry.backend_route_ref || undefined,
      protocol: v.protocol,
      weight: 1,
    };
    if (existing.some((m) => sameMembers([m], [member]))) {
      form.setError("entry_id", { message: t("modelGateway:validation.memberDuplicate") });
      return;
    }
    onAdd(member);
    onClose();
  });

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("modelGateway:members.add")}</DialogTitle>
          <DialogDescription>{t("modelGateway:members.addDescription")}</DialogDescription>
        </DialogHeader>
        <form noValidate onSubmit={(e) => void submit(e)}>
          <FieldGroup>
            <Field data-invalid={Boolean(errors.provider_id)}>
              <FieldLabel>{t("modelGateway:members.fields.provider")}</FieldLabel>
              {providers.isPending ? (
                <Skeleton className="h-8" />
              ) : providers.isError ? (
                <ErrorAlert error={providers.error} />
              ) : (
                <Controller
                  control={form.control}
                  name="provider_id"
                  render={({ field }) => (
                    <OptionSelect
                      label={t("modelGateway:members.fields.provider")}
                      value={field.value || undefined}
                      placeholder={t("modelGateway:members.selectProvider")}
                      options={providers.data
                        .filter((p) => p.status === "active")
                        .map((p) => ({
                          value: p.id,
                          label: `${p.name} · ${t(`modelGateway:kinds.${p.provider_kind}`)}`,
                        }))}
                      onChange={(id) => {
                        field.onChange(id);
                        form.setValue("entry_id", "");
                        form.setValue("protocol", "");
                      }}
                    />
                  )}
                />
              )}
              <FieldError errors={[errors.provider_id]} />
            </Field>
            <Field data-invalid={Boolean(errors.entry_id)}>
              <FieldLabel>{t("modelGateway:members.fields.backendModel")}</FieldLabel>
              {providerId !== "" && entries.isPending ? (
                <Skeleton className="h-8" />
              ) : entries.isError ? (
                <ErrorAlert error={entries.error} />
              ) : (
                <Controller
                  control={form.control}
                  name="entry_id"
                  render={({ field }) => (
                    <OptionSelect
                      label={t("modelGateway:members.fields.backendModel")}
                      value={field.value || undefined}
                      disabled={providerId === ""}
                      placeholder={t("modelGateway:members.selectModel")}
                      options={enabledEntries.map((e) => ({
                        value: e.id,
                        label: e.backend_route_ref
                          ? `${e.backend_model} (${e.backend_route_ref})`
                          : e.backend_model,
                      }))}
                      onChange={(id) => {
                        field.onChange(id);
                        const next = enabledEntries.find((e) => e.id === id);
                        form.setValue("protocol", next?.protocols[0] ?? "");
                      }}
                    />
                  )}
                />
              )}
              {providerId !== "" && entries.data && enabledEntries.length === 0 ? (
                <FieldDescription>{t("modelGateway:members.noModels")}</FieldDescription>
              ) : null}
              <FieldError errors={[errors.entry_id]} />
            </Field>
            <Field data-invalid={Boolean(errors.protocol)}>
              <FieldLabel>{t("modelGateway:members.fields.protocol")}</FieldLabel>
              <Controller
                control={form.control}
                name="protocol"
                render={({ field }) => (
                  <OptionSelect
                    label={t("modelGateway:members.fields.protocol")}
                    value={field.value || undefined}
                    disabled={!entry}
                    options={(entry?.protocols ?? []).map((p) => ({
                      value: p,
                      label: t(`modelGateway:protocols.${p}`),
                    }))}
                    onChange={(p) => field.onChange(p)}
                  />
                )}
              />
              <FieldError errors={[errors.protocol]} />
            </Field>
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button type="button" variant="outline" onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit">{t("common:actions.add")}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
