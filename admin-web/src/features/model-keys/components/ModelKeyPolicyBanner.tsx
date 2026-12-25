import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { InfoIcon } from "~/components/icons";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import type { ModelVirtualKeyList } from "~/features/model-keys/api";
import { GatewayConnectPanel } from "~/features/model-keys/components/GatewayConnectPanel";

type ModelKeyPolicyBannerProps = {
  policy?: ModelVirtualKeyList["policy"];
  policyOffMessage: string;
  policyOffAction?: ReactNode;
};

export function ModelKeyPolicyBanner({
  policy,
  policyOffMessage,
  policyOffAction,
}: ModelKeyPolicyBannerProps) {
  const { t } = useTranslation("modelKeys");
  return (
    <>
      {policy && !policy.gateway_available ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("unavailable.title")}</AlertTitle>
          <AlertDescription>{t("unavailable.gateway")}</AlertDescription>
        </Alert>
      ) : policy && !policy.enabled ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("unavailable.title")}</AlertTitle>
          <AlertDescription
            className={
              policyOffAction ? "flex flex-wrap items-center justify-between gap-2" : undefined
            }
          >
            {policyOffAction ? (
              <>
                <span>{policyOffMessage}</span>
                {policyOffAction}
              </>
            ) : (
              policyOffMessage
            )}
          </AlertDescription>
        </Alert>
      ) : null}
      <GatewayConnectPanel endpoints={policy?.endpoints} defaultOpen={false} />
      {policy && policy.enabled && policy.gateway_available ? (
        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          {policy.issuers ? (
            <Badge variant="outline">{t(`policySummary.issuers.${policy.issuers}`)}</Badge>
          ) : null}
          {policy.member_limit !== undefined ? (
            <Badge variant="outline">
              {t("policySummary.memberLimit", { limit: policy.member_limit })}
            </Badge>
          ) : null}
          <Badge variant="outline">
            {t("policySummary.defaultTtl", {
              days: policy.default_ttl_days,
              max: policy.max_ttl_days,
            })}
          </Badge>
        </div>
      ) : null}
    </>
  );
}
