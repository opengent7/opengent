import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowRightIcon, TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { tenantQuery } from "~/features/tenants/api";

type GatewayDisabledNoticeProps = { tenant: string };

export function GatewayDisabledNotice({ tenant }: GatewayDisabledNoticeProps) {
  const { t } = useTranslation("modelGateway");
  const detail = useQuery(tenantQuery(tenant));
  if (detail.data?.security_policy.instance_model_gateway !== false) return null;
  return (
    <Alert>
      <TriangleAlertIcon className="text-warning-foreground" />
      <AlertTitle>{t("policyOffNotice.title")}</AlertTitle>
      <AlertDescription className="flex flex-col gap-2">
        <span>{t("policyOffNotice.description")}</span>
        <div>
          <Button
            variant="outline"
            size="sm"
            nativeButton={false}
            render={
              <Link
                to="/t/$tenantSlug/settings"
                params={{ tenantSlug: tenant }}
                search={{ tab: "security" }}
              />
            }
          >
            {t("policyOffNotice.action")}
            <ArrowRightIcon data-icon="inline-end" />
          </Button>
        </div>
      </AlertDescription>
    </Alert>
  );
}
