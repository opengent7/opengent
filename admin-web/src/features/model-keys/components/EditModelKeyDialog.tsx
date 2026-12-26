import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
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
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { meQuery } from "~/features/auth/api";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import {
  type ModelVirtualKey,
  myModelKeyModelsQuery,
  myProjectInstancesQuery,
} from "~/features/model-keys/api";
import {
  collectModelAndRouteGroupOptions,
  filterBindableInstances,
  MAX_BUDGET_TOKENS_DAILY,
  MAX_BUDGET_USD_DAILY,
  MAX_BUDGET_USD_MONTHLY,
  MAX_CONCURRENCY,
  ModelKeyFormFields,
  type ModelKeySharedFormValues,
  modelKeySharedSchemaFields,
  parseNonNegativeFloat,
  parseNonNegativeInt,
  toggleStringItem,
} from "~/features/model-keys/components/modelKeyForm";
import { parseModelPatterns } from "~/features/model-keys/patterns";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

export type UpdateModelKeyInput = {
  name: string;
  model_patterns: string[];
  route_group_ids: string[];
  instance_id?: string;
  budget_usd_daily: number;
  budget_usd_monthly: number;
  budget_tokens_daily: number;
  max_concurrency: number;
};

export function buildUpdateModelKeyBody(input: UpdateModelKeyInput, includeInstance: boolean) {
  return {
    name: input.name,
    model_patterns: input.model_patterns,
    route_group_ids: input.route_group_ids,
    ...(includeInstance ? { instance_id: input.instance_id ?? "" } : {}),
    budget_usd_daily: input.budget_usd_daily,
    budget_usd_monthly: input.budget_usd_monthly,
    budget_tokens_daily: input.budget_tokens_daily,
    max_concurrency: input.max_concurrency,
  };
}

type EditModelKeyDialogProps = {
  tenant: string;
  modelKey: ModelVirtualKey;
  scope?: "mine" | "tenant";
  allowInstancePicker?: boolean;
  onSave: (input: UpdateModelKeyInput) => Promise<void>;
  onClose: () => void;
};

export function EditModelKeyDialog({
  tenant,
  modelKey,
  scope = "mine",
  allowInstancePicker = false,
  onSave,
  onClose,
}: EditModelKeyDialogProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const id = useId();
  const me = useQuery(meQuery());
  const userId = me.data?.user.id ?? "";
  const [error, setError] = useState<unknown>(null);

  const schema = z.object(modelKeySharedSchemaFields(t));
  const form = useForm<ModelKeySharedFormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: modelKey.name,
      model_patterns: modelKey.model_patterns.join(", "),
      route_group_ids: modelKey.route_group_ids,
      instance_id: modelKey.instance_id ?? "",
      budget_usd_daily:
        modelKey.budget_usd_daily !== undefined ? String(modelKey.budget_usd_daily) : "",
      budget_usd_monthly:
        modelKey.budget_usd_monthly !== undefined ? String(modelKey.budget_usd_monthly) : "",
      budget_tokens_daily:
        modelKey.budget_tokens_daily !== undefined ? String(modelKey.budget_tokens_daily) : "",
      max_concurrency:
        modelKey.max_concurrency !== undefined ? String(modelKey.max_concurrency) : "",
    },
  });

  const currentPatternsRaw = useWatch({ control: form.control, name: "model_patterns" });
  const selectedRouteGroupIds = useWatch({ control: form.control, name: "route_group_ids" });
  const selectedInstanceId = useWatch({ control: form.control, name: "instance_id" });

  const isTenantAdminScope = scope === "tenant";
  const myModelsQuery = useQuery({
    ...myModelKeyModelsQuery(tenant, modelKey.project_id, userId),
    enabled: !isTenantAdminScope,
    retry: false,
  });
  const tenantRouteGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: isTenantAdminScope,
    retry: false,
  });
  const instancesQuery = useQuery({
    ...myProjectInstancesQuery(tenant, modelKey.project_id, userId),
    enabled: allowInstancePicker && !isTenantAdminScope,
    retry: false,
  });

  const optionItems = isTenantAdminScope
    ? (tenantRouteGroupsQuery.data ?? [])
        .filter(
          (group) =>
            group.status === "published" &&
            (!group.allowed_project_ids ||
              group.allowed_project_ids.length === 0 ||
              group.allowed_project_ids.includes(modelKey.project_id)),
        )
        .map((group) => ({ slug: group.model_slug, name: group.name, route_group_id: group.id }))
    : (myModelsQuery.data?.items ?? []);
  const { availableModels, availableRouteGroups } = collectModelAndRouteGroupOptions(
    optionItems,
    modelKey.route_group_ids,
  );
  const parsedCurrentPatterns = parseModelPatterns(currentPatternsRaw) ?? [];
  const bindableInstances = filterBindableInstances(instancesQuery.data?.items ?? []);

  const { errors, isSubmitting, isDirty } = form.formState;
  const guard = useDirtyGuard({
    dirty: isDirty,
    blocked: isSubmitting,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>
            {t("modelKeys:edit.title", {
              name: modelKey.name || `ogvk.…${modelKey.last4}`,
            })}
          </DialogTitle>
          <DialogDescription>{t("modelKeys:edit.description")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async (values) => {
            setError(null);
            const payload = {
              name: values.name.trim(),
              model_patterns: parseModelPatterns(values.model_patterns) ?? [],
              route_group_ids: values.route_group_ids,
              instance_id: values.instance_id,
              budget_usd_daily:
                parseNonNegativeFloat(values.budget_usd_daily, MAX_BUDGET_USD_DAILY) ?? 0,
              budget_usd_monthly:
                parseNonNegativeFloat(values.budget_usd_monthly, MAX_BUDGET_USD_MONTHLY) ?? 0,
              budget_tokens_daily:
                parseNonNegativeInt(values.budget_tokens_daily, MAX_BUDGET_TOKENS_DAILY) ?? 0,
              max_concurrency: parseNonNegativeInt(values.max_concurrency, MAX_CONCURRENCY) ?? 0,
            };
            try {
              await onSave(payload);
              onClose();
            } catch (err) {
              setError(err);
            }
          })}
        >
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field>
              <FieldLabel>{t("modelKeys:fields.project")}</FieldLabel>
              <Input value={modelKey.project_name} disabled readOnly />
            </Field>
            <ModelKeyFormFields
              id={id}
              disabled={isSubmitting}
              errors={errors}
              register={(name) => form.register(name)}
              modelsLoading={
                isTenantAdminScope ? tenantRouteGroupsQuery.isPending : myModelsQuery.isPending
              }
              availableModels={availableModels}
              availableRouteGroups={availableRouteGroups}
              selectedPatterns={parsedCurrentPatterns}
              selectedRouteGroupIds={selectedRouteGroupIds}
              onToggleModelSlug={(slug) =>
                form.setValue(
                  "model_patterns",
                  toggleStringItem(
                    parseModelPatterns(form.getValues("model_patterns")) ?? [],
                    slug,
                  ).join(", "),
                  { shouldValidate: true, shouldDirty: true },
                )
              }
              onToggleRouteGroup={(groupId) =>
                form.setValue(
                  "route_group_ids",
                  toggleStringItem(form.getValues("route_group_ids"), groupId),
                  { shouldValidate: true, shouldDirty: true },
                )
              }
              instancePicker={
                allowInstancePicker
                  ? {
                      value: selectedInstanceId,
                      loading: instancesQuery.isPending,
                      instances: bindableInstances,
                      onChange: (v) =>
                        form.setValue("instance_id", v, {
                          shouldValidate: true,
                          shouldDirty: true,
                        }),
                    }
                  : undefined
              }
            />
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={isSubmitting}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={isSubmitting || !isDirty}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.save")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
