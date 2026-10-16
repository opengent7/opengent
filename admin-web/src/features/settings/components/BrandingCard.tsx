import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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
type BrandingCardProps = { tenant: Tenant };

/**
 * 品牌（需求文档 §10.2.13、§10.4）：显示名、主色、浅色 / 深色 Logo。主色在浅色与深色背景上分别检查对比度，不足时提示
 * 该模式下会回退到默认强调色。
 */
export function BrandingCard({ tenant }: BrandingCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [b, setB] = useState<Branding>(tenant.branding);
  const dirty = JSON.stringify(b) !== JSON.stringify(tenant.branding);
  const save = useApiMutation({
    mutationFn: () => api.branding.setTenant({ path: { tenant: tenant.slug }, body: b }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success: t("settings:saved"),
  });
  const upload = (body: BrandAssetUpload) =>
    api.branding.createTenantBrandAsset({ path: { tenant: tenant.slug }, body });
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("settings:branding.title")}</CardTitle>
        <CardDescription>{t("settings:branding.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <BrandingFields value={b} onChange={setB} fallbackName={tenant.name} upload={upload} />
      </CardContent>
      <CardFooter className="justify-end pt-4">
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
