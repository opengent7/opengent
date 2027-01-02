import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SheetFooter } from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Button } from "~/components/ui/button";
import { toast } from "~/components/ui/toast";
import { getSessionEpoch } from "~/features/auth/session";
import { customImageKeys, customImagesQuery, imagePolicyQuery } from "~/features/custom-images/api";
import {
  clampPolicyState,
  ImagePolicyFields,
  policyBodyForSubmit,
  policyFormValid,
  type PolicyState,
  policyStateEquals,
  toPolicyState,
} from "~/features/custom-images/components/ImagePolicyCard";
import {
  STANDARD_DEFAULT_IMAGE,
  TenantDefaultImageFields,
} from "~/features/custom-images/components/TenantDefaultImageCard";
import { defaultImageErrorMessage, imageErrorMessage } from "~/features/custom-images/errors";
import { useImageWriteBlocked } from "~/features/custom-images/useImageAccess";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];

type ImagePolicySheetBodyProps = {
  tenant: string;
  onDirtyChange: (dirty: boolean) => void;
};

export function ImagePolicySheetBody({ tenant, onDirtyChange }: ImagePolicySheetBodyProps) {
  const { t } = useTranslation(["customImages", "common", "settings"]);
  const tenantDetail = useQuery(tenantQuery(tenant));
  const imagesQuery = useQuery(customImagesQuery(tenant));
  const policyQuery = useQuery(imagePolicyQuery(tenant));
  const writeBlocked = useImageWriteBlocked();

  const [defaultDraft, setDefaultDraft] = useState<string | null>(null);
  const [policyDraft, setPolicyDraft] = useState<PolicyState | null>(null);
  const [defaultError, setDefaultError] = useState<unknown>(null);
  const [policyError, setPolicyError] = useState<unknown>(null);

  const tenantData: Tenant | undefined = tenantDetail.data;
  const savedDefault = tenantData?.default_custom_image_id ?? STANDARD_DEFAULT_IMAGE;
  const defaultValue = defaultDraft ?? savedDefault;
  const defaultDirty = Boolean(tenantData && defaultValue !== savedDefault);

  const policyView = policyQuery.data;
  const savedPolicy = policyView ? toPolicyState(policyView) : null;
  const clampedPolicy = policyView ? clampPolicyState(policyView) : null;
  const policyValue = policyDraft ?? clampedPolicy;
  const policyDirty = Boolean(
    policyView &&
    !writeBlocked &&
    policyValue &&
    savedPolicy &&
    !policyStateEquals(policyValue, savedPolicy),
  );
  const policyUnsaved = Boolean(
    policyView &&
    !writeBlocked &&
    policyDraft !== null &&
    clampedPolicy &&
    !policyStateEquals(policyDraft, clampedPolicy),
  );
  const policyValid = !policyView || !policyValue || policyFormValid(policyValue, policyView);

  useEffect(() => {
    onDirtyChange(defaultDirty || policyUnsaved);
    return () => onDirtyChange(false);
  }, [defaultDirty, onDirtyChange, policyUnsaved]);

  const saveDefault = useApiMutation({
    mutationFn: (nextVal: string) =>
      api.tenants.update({
        path: { tenant: tenantData?.slug ?? tenant },
        body: { default_custom_image_id: nextVal === STANDARD_DEFAULT_IMAGE ? null : nextVal },
      }),
    invalidate: [tenantKeys.detail(tenant), customImageKeys.projectImagesAll(tenant)],
    toastError: false,
  });

  const savePolicy = useApiMutation({
    mutationFn: (body: PolicyState) => api.tenants.setImagePolicy({ path: { tenant }, body }),
    invalidate: [customImageKeys.policy(tenant)],
    toastError: false,
  });

  const saving = saveDefault.isPending || savePolicy.isPending;
  const canSave = (defaultDirty || policyDirty) && (!policyDirty || policyValid) && !saving;

  const handleSave = async () => {
    if (!canSave) return;
    const epoch = getSessionEpoch();
    setDefaultError(null);
    setPolicyError(null);
    let defaultOk = true;
    let policyOk = true;
    if (defaultDirty) {
      try {
        await saveDefault.mutateAsync(defaultValue);
        if (getSessionEpoch() !== epoch) return;
        setDefaultDraft(null);
      } catch (err) {
        if (getSessionEpoch() !== epoch) return;
        defaultOk = false;
        setDefaultError(err);
      }
    }
    if (policyDirty && policyView && policyValue) {
      if (getSessionEpoch() !== epoch) return;
      try {
        await savePolicy.mutateAsync(policyBodyForSubmit(policyValue, policyView));
        if (getSessionEpoch() !== epoch) return;
        setPolicyDraft(null);
      } catch (err) {
        if (getSessionEpoch() !== epoch) return;
        policyOk = false;
        setPolicyError(err);
      }
    }
    if (getSessionEpoch() !== epoch) return;
    if (defaultOk && policyOk) {
      toast.add({ type: "success", title: t("settings:saved") });
    }
  };

  return (
    <>
      <div className="flex flex-1 flex-col gap-6 overflow-y-auto px-6 py-5">
        <section aria-label={t("customImages:tenantDefault.title")} className="flex flex-col gap-3">
          <h3 className="text-sm font-medium text-foreground">
            {t("customImages:tenantDefault.title")}
          </h3>
          {tenantDetail.isPending || imagesQuery.isPending ? (
            <Skeleton className="h-20" aria-busy="true" />
          ) : tenantDetail.isError ? (
            <ErrorAlert error={tenantDetail.error} onRetry={() => void tenantDetail.refetch()} />
          ) : imagesQuery.isError ? (
            <ErrorAlert error={imagesQuery.error} onRetry={() => void imagesQuery.refetch()} />
          ) : tenantData ? (
            <>
              {defaultError ? (
                <ErrorAlert error={defaultError} message={defaultImageErrorMessage(defaultError)} />
              ) : null}
              <TenantDefaultImageFields
                tenant={tenantData}
                images={imagesQuery.data.items}
                value={defaultValue}
                disabled={saving}
                onChange={setDefaultDraft}
              />
            </>
          ) : null}
        </section>

        <section
          aria-label={t("customImages:imagePolicy.title")}
          className="flex flex-col gap-4 border-t pt-6"
        >
          <h3 className="text-sm font-medium text-foreground">
            {t("customImages:imagePolicy.title")}
          </h3>
          {policyQuery.isPending ? (
            <Skeleton className="h-48" aria-busy="true" />
          ) : policyQuery.isError ? (
            <ErrorAlert error={policyQuery.error} onRetry={() => void policyQuery.refetch()} />
          ) : policyView && policyValue ? (
            <>
              {policyError ? (
                <ErrorAlert
                  error={policyError}
                  message={imageErrorMessage(policyError, "policy")}
                />
              ) : null}
              <ImagePolicyFields
                view={policyView}
                value={policyValue}
                writeBlocked={writeBlocked || saving}
                onChange={setPolicyDraft}
              />
            </>
          ) : null}
        </section>
      </div>

      <SheetFooter className="flex-row justify-end border-t px-6 py-4">
        <Button type="button" disabled={!canSave} onClick={() => void handleSave()}>
          {saving ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </SheetFooter>
    </>
  );
}
