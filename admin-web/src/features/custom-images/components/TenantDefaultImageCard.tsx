import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { memo, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { type CustomImage, customImageKeys, customImagesQuery } from "~/features/custom-images/api";
import { defaultImageErrorMessage } from "~/features/custom-images/errors";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];

export const STANDARD_DEFAULT_IMAGE = "__standard__";

export function tenantDefaultCandidates(images: readonly CustomImage[]): CustomImage[] {
  return images.filter(
    (x) => x.scope === "tenant" && x.status === "active" && x.published_revision !== undefined,
  );
}

type TenantDefaultImageFieldsProps = {
  tenant: Tenant;
  images: CustomImage[];
  value: string;
  disabled?: boolean;
  onChange: (value: string) => void;
};

export const TenantDefaultImageFields = memo(function TenantDefaultImageFields({
  tenant,
  images,
  value,
  disabled = false,
  onChange,
}: TenantDefaultImageFieldsProps) {
  const { t } = useTranslation("customImages");
  const candidates = tenantDefaultCandidates(images);
  const current = images.find((x) => x.id === tenant.default_custom_image_id);
  const unavailable =
    tenant.default_custom_image_id !== undefined &&
    !candidates.some((x) => x.id === tenant.default_custom_image_id);
  const options = [
    { value: STANDARD_DEFAULT_IMAGE, label: t("tenantDefault.standard") },
    ...candidates.map((x) => ({
      value: x.id,
      label:
        x.allowed_project_ids.length > 0
          ? t("tenantDefault.limitedOption", {
              name: x.name,
              count: x.allowed_project_ids.length,
            })
          : `${x.name} (${x.key})`,
    })),
    ...(unavailable
      ? [
          {
            value: tenant.default_custom_image_id!,
            label: t("projectImages.unavailableOption", {
              id: current?.name ?? tenant.default_custom_image_id,
            }),
          },
        ]
      : []),
  ];

  return (
    <FieldGroup>
      {unavailable ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertTitle>{t("projectImages.unavailableTitle")}</AlertTitle>
          <AlertDescription>{t("tenantDefault.unavailableHelp")}</AlertDescription>
        </Alert>
      ) : null}
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("tenantDefault.label")}</FieldLabel>
          <HelpTip content={t("tenantDefault.help")} />
        </div>
        <OptionSelect
          label={t("tenantDefault.label")}
          value={value}
          options={options}
          disabled={disabled}
          onChange={onChange}
        />
        {candidates.length === 0 ? (
          <FieldDescription>{t("tenantDefault.noCandidates")}</FieldDescription>
        ) : null}
      </Field>
    </FieldGroup>
  );
});

type TenantDefaultImageCardProps = {
  tenant: Tenant;
  onDirtyChange?: (dirty: boolean) => void;
};

export function TenantDefaultImageCard({ tenant, onDirtyChange }: TenantDefaultImageCardProps) {
  const { t } = useTranslation("customImages");
  const query = useQuery(customImagesQuery(tenant.slug));
  return (
    <Card role="region" aria-label={t("tenantDefault.title")}>
      <CardHeader>
        <CardTitle>{t("tenantDefault.title")}</CardTitle>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-20" aria-busy="true" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} />
        </CardContent>
      ) : (
        <TenantDefaultForm
          key={tenant.default_custom_image_id ?? STANDARD_DEFAULT_IMAGE}
          tenant={tenant}
          images={query.data.items}
          onDirtyChange={onDirtyChange}
        />
      )}
    </Card>
  );
}

type TenantDefaultFormProps = {
  tenant: Tenant;
  images: CustomImage[];
  onDirtyChange?: (dirty: boolean) => void;
};

function TenantDefaultForm({ tenant, images, onDirtyChange }: TenantDefaultFormProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const saved = tenant.default_custom_image_id ?? STANDARD_DEFAULT_IMAGE;
  const [value, setValue] = useState(saved);
  const [error, setError] = useState<unknown>(null);
  const [committed, setCommitted] = useState(saved);
  const unsaved = value !== saved && value !== committed;
  useEffect(() => {
    onDirtyChange?.(unsaved);
    return () => onDirtyChange?.(false);
  }, [onDirtyChange, unsaved]);
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.update({
        path: { tenant: tenant.slug },
        body: { default_custom_image_id: value === STANDARD_DEFAULT_IMAGE ? null : value },
      }),
    invalidate: [tenantKeys.detail(tenant.slug), customImageKeys.projectImagesAll(tenant.slug)],
    success: t("customImages:tenantDefault.saved"),
    toastError: false,
    onSuccess: () => setCommitted(value),
  });
  return (
    <>
      <CardContent className="flex flex-col gap-4">
        {error ? <ErrorAlert error={error} message={defaultImageErrorMessage(error)} /> : null}
        <TenantDefaultImageFields
          tenant={tenant}
          images={images}
          value={value}
          disabled={save.isPending}
          onChange={setValue}
        />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={value === saved || save.isPending}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
