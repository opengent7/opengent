import type { components } from "@opengent/sdk";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import {
  BrandingFields,
  brandingValid,
  type BrandAssetUpload,
} from "~/features/settings/components/BrandingFields";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];
type Branding = components["schemas"]["Branding"];
type BrandingCardProps = {
  tenant: Tenant;
  onDirtyChange?: (dirty: boolean) => void;
};

export function BrandingCard({ tenant, onDirtyChange }: BrandingCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [b, setB] = useState<Branding>(tenant.branding);
  const dirty = JSON.stringify(b) !== JSON.stringify(tenant.branding);

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const save = useApiMutation({
    mutationFn: () => api.branding.setTenant({ path: { tenant: tenant.slug }, body: b }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success: t("settings:saved"),
  });
  const upload = (body: BrandAssetUpload) =>
    api.branding.createTenantBrandAsset({ path: { tenant: tenant.slug }, body });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:branding.title")}</CardTitle>
      </CardHeader>
      <CardContent>
        <BrandingFields value={b} onChange={setB} fallbackName={tenant.name} upload={upload} />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || !brandingValid(b) || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
