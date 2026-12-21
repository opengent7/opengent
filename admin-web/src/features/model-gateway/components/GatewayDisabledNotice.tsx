import { useQuery } from "@tanstack/react-query";
import { SlidersHorizontalIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { GatewaySettingsDrawer } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { tenantQuery } from "~/features/tenants/api";

type GatewayDisabledNoticeProps = { tenant: string };

export function GatewayDisabledNotice({ tenant }: GatewayDisabledNoticeProps) {
  const { t } = useTranslation("modelGateway");
  const [drawerOpen, setDrawerOpen] = useState(false);
  const detail = useQuery(tenantQuery(tenant));
  if (detail.data?.security_policy.instance_model_gateway !== false) return null;
  return (
    <>
      <Alert>
        <TriangleAlertIcon className="text-warning-foreground" />
        <AlertTitle>{t("policyOffNotice.title")}</AlertTitle>
        <AlertDescription className="flex flex-col gap-2">
          <span>{t("policyOffNotice.description")}</span>
          <div>
            <Button type="button" variant="outline" size="sm" onClick={() => setDrawerOpen(true)}>
              <SlidersHorizontalIcon data-icon="inline-start" />
              {t("policyOffNotice.action")}
            </Button>
          </div>
        </AlertDescription>
      </Alert>
      <GatewaySettingsDrawer
        tenant={tenant}
        open={drawerOpen}
        onOpenChange={setDrawerOpen}
        focusSection="runtime"
      />
    </>
  );
}
