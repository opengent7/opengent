import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { machineKeys } from "~/features/machines/api";
import {
  SandboxCheckResult,
  SandboxCredentialForm,
} from "~/features/machines/components/SandboxCredentialForm";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];

type SandboxTargetCardProps = { tenant: string; target: Target };

/**
 * 沙箱平台目标（需求文档 §8.8）：驱动、托管方式、Endpoint、并发占用、API Key 末 4 位与最近一次校验；可以重新校验或更换 Key。
 * 沙箱平台没有节点。
 */
export function SandboxTargetCard({ tenant, target }: SandboxTargetCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [replacing, setReplacing] = useState(false);
  const sb = target.sandbox;
  const verify = useApiMutation({
    mutationFn: () => api.targets.verifySandboxCredential({ path: { target: target.id } }),
    invalidate: [machineKeys.target(tenant, target.id)],
    success: t("machines:sandbox.verified"),
  });
  if (!sb) return null;
  const missing = sb.key_last4 === "";
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("machines:sandbox.title")}</CardTitle>
        <CardDescription>{t("machines:sandbox.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 pt-4">
        <dl className="grid grid-cols-[8rem_1fr] gap-x-4 gap-y-2 text-xs">
          <dt className="text-muted-foreground">{t("machines:sandbox.driver")}</dt>
          <dd>{t(`machines:sandbox.drivers.${sb.driver}`)}</dd>
          <dt className="text-muted-foreground">{t("machines:sandbox.hosting")}</dt>
          <dd>{t(`machines:sandbox.hostings.${sb.hosting}`)}</dd>
          <dt className="text-muted-foreground">{t("machines:sandbox.endpoint")}</dt>
          <dd className="font-mono break-all">{sb.endpoint}</dd>
          {sb.hosting === "saas" ? (
            <>
              <dt className="text-muted-foreground">{t("machines:sandbox.region")}</dt>
              <dd>{sb.region}</dd>
              <dt className="text-muted-foreground">{t("machines:sandbox.dataProcessor")}</dt>
              <dd>{sb.data_processor}</dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">{t("machines:sandbox.concurrency")}</dt>
          <dd className="tabular-nums">
            {t("machines:sandbox.concurrencyValue", {
              running: sb.running_instances,
              max: sb.max_concurrency,
            })}
          </dd>
          {missing ? null : (
            <>
              <dt className="text-muted-foreground">{t("machines:sandbox.apiKey")}</dt>
              <dd className="font-mono text-muted-foreground">••••{sb.key_last4}</dd>
            </>
          )}
          {sb.check ? (
            <>
              <dt className="text-muted-foreground">{t("machines:k8sApi.checkedAt")}</dt>
              <dd className="tabular-nums">{formatDateTime(sb.check.checked_at)}</dd>
            </>
          ) : null}
        </dl>
        {missing || replacing ? (
          <SandboxCredentialForm
            tenant={tenant}
            targetId={target.id}
            onSaved={() => setReplacing(false)}
          />
        ) : (
          <>
            {sb.check ? <SandboxCheckResult check={sb.check} /> : null}
            <div className="flex gap-2">
              <Button
                variant="outline"
                size="sm"
                disabled={verify.isPending}
                onClick={() => verify.mutate()}
              >
                {verify.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("machines:sandbox.verify")}
              </Button>
              <Button variant="ghost" size="sm" onClick={() => setReplacing(true)}>
                {t("machines:sandbox.replace")}
              </Button>
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
}
