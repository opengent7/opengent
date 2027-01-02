import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type SyntheticEvent, useId, useRef, useState } from "react";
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
import { myModelKeyModelsQuery, myProjectInstancesQuery } from "~/features/model-keys/api";
import type { EditModelKeyDialogProps } from "~/features/model-keys/components/EditModelKeyDialog";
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

export function EditModelKeyDialogBody({
  tenant,
  modelKey,
  scope = "mine",
  allowInstancePicker = false,
  onSave,
  onClose,
}: EditModelKeyDialogProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const queryClient = useQueryClient();
  const id = useId();
  const me = useQuery(meQuery());
  const userId = me.data?.user.id ?? "";
  const [error, setError] = useState<unknown>(null);
  const [instancesOpened, setInstancesOpened] = useState(false);
  const [routeGroupsOpened, setRouteGroupsOpened] = useState(false);
  const lastRetriedInstancesErrorRef = useRef(0);
  const lastRetriedRouteGroupsErrorRef = useRef(0);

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
    enabled: !isTenantAdminScope && Boolean(userId),
    retry: false,
  });
  const tenantRouteGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: isTenantAdminScope && routeGroupsOpened,
    retry: false,
  });
  const instancesEnabled =
    allowInstancePicker && !isTenantAdminScope && Boolean(userId) && instancesOpened;
  const instancesQuery = useQuery({
    ...myProjectInstancesQuery(tenant, modelKey.project_id, userId),
    enabled: instancesEnabled,
    retry: false,
  });

  const activateRouteGroups = () => {
    if (!isTenantAdminScope) return;
    if (!routeGroupsOpened) {
      lastRetriedRouteGroupsErrorRef.current = 0;
      setRouteGroupsOpened(true);
      return;
    }
    const state = queryClient.getQueryState(allRouteGroupsQuery(tenant).queryKey);
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedRouteGroupsErrorRef.current
    ) {
      lastRetriedRouteGroupsErrorRef.current = state.errorUpdateCount;
      void tenantRouteGroupsQuery.refetch();
    }
  };

  const activateInstances = () => {
    if (!allowInstancePicker || isTenantAdminScope) return;
    if (!instancesOpened) {
      lastRetriedInstancesErrorRef.current = 0;
      setInstancesOpened(true);
      return;
    }
    if (!userId) return;
    const state = queryClient.getQueryState(
      myProjectInstancesQuery(tenant, modelKey.project_id, userId).queryKey,
    );
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedInstancesErrorRef.current
    ) {
      lastRetriedInstancesErrorRef.current = state.errorUpdateCount;
      void instancesQuery.refetch();
    }
  };

  const instanceFieldLabel = t("modelKeys:fields.instance");
  const handlePickerInteraction = (event: SyntheticEvent) => {
    const target = event.target;
    if (!(target instanceof Element)) return;
    if (isTenantAdminScope) {
      if (
        target.id === `${id}-patterns` ||
        target.id === `${id}-route-groups-search` ||
        Boolean(target.closest("[role='checkbox']"))
      ) {
        activateRouteGroups();
      }
    }
    if (allowInstancePicker && !isTenantAdminScope) {
      const combobox = target.closest("[role='combobox']");
      if (combobox?.getAttribute("aria-label") === instanceFieldLabel) {
        activateInstances();
      }
    }
  };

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
            <div
              className="contents"
              onPointerDownCapture={handlePickerInteraction}
              onClickCapture={handlePickerInteraction}
              onFocusCapture={handlePickerInteraction}
            >
              <ModelKeyFormFields
                id={id}
                disabled={isSubmitting}
                errors={errors}
                register={(name) => form.register(name)}
                modelsLoading={
                  isTenantAdminScope
                    ? routeGroupsOpened && tenantRouteGroupsQuery.isPending
                    : Boolean(userId) && myModelsQuery.isPending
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
                        loading: false,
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
            </div>
            {isTenantAdminScope && !routeGroupsOpened ? (
              <div>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={isSubmitting}
                  onClick={activateRouteGroups}
                >
                  {t("modelKeys:fields.routeGroups")}
                </Button>
              </div>
            ) : null}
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
