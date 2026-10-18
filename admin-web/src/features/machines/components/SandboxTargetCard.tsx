import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { StatusBadge } from "~/components/StatusBadge";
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
          {sb.sandbox_url ? (
            <>
              <dt className="text-muted-foreground">{t("machines:sandbox.sandboxUrl")}</dt>
              <dd className="font-mono break-all">{sb.sandbox_url}</dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">{t("machines:sandbox.egressPolicy")}</dt>
          <dd>{t(`machines:sandbox.egressPolicies.${sb.egress_policy}`)}</dd>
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
        {sb.templates?.length ? <SandboxTemplates templates={sb.templates} /> : null}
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

type SandboxTemplatesProps = { templates: Array<components["schemas"]["SandboxTemplate"]> };

/** 目标上由 Runtime 镜像构建的模板（E2B 协议）：规格、状态与失败原因。 */
function SandboxTemplates({ templates }: SandboxTemplatesProps) {
  const { t } = useTranslation("machines");
  const { formatDateTime } = useTimeZoneFormats();
  return (
    <div className="flex flex-col gap-2">
      <div>
        <p className="text-xs font-medium">{t("sandbox.templates")}</p>
        <p className="text-xs text-muted-foreground">{t("sandbox.templatesHelp")}</p>
      </div>
      <ul className="flex flex-col divide-y rounded-md border text-xs">
        {templates.map((tpl) => (
          <li key={tpl.name} className="flex flex-col gap-1 px-3 py-2">
            <div className="flex items-center justify-between gap-2">
              <span className="font-mono break-all">{tpl.image}</span>
              <StatusBadge kind="template" status={tpl.status} />
            </div>
            <div className="flex justify-between gap-2 text-muted-foreground tabular-nums">
              <span>
                {t("sandbox.templateResources", { cpu: tpl.cpu_count, memory: tpl.memory_mb })}
              </span>
              <span>{formatDateTime(tpl.updated_at)}</span>
            </div>
            {tpl.error ? <p className="break-all text-destructive">{tpl.error}</p> : null}
          </li>
        ))}
      </ul>
    </div>
  );
}
