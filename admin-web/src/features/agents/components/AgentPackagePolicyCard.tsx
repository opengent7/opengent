import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { api } from "~/api/client";
import {
  agentPackagePolicyKey,
  agentPackagePolicyQuery,
  tenantAgentKeys,
} from "~/features/agents/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";

type Policy = components["schemas"]["TenantAgentPackagePolicy"];
type PolicyUpdate = components["schemas"]["UpdateTenantAgentPackagePolicyRequest"];
type AgentPackagePolicyCardProps = { tenant: string };
type AgentPackagePolicyFieldsProps = { tenant: string; policy: Policy };

/**
 * 租户的 Agent 制品策略（需求文档 §9.5、§9.7，待确认第 243、249、250 项）：平台允许时覆盖 Agent CLI 来源、允许成员为自己的
 * 实例选择已发布的版本（成员在客户端或经 API / SDK 选择）、覆盖"不兼容时回退到通道中兼容的版本"。默认值保持原行为。
 */
export function AgentPackagePolicyCard({ tenant }: AgentPackagePolicyCardProps) {
  const { t } = useTranslation("agents");
  const query = useQuery(agentPackagePolicyQuery(tenant));
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("policy.title")}</CardTitle>
        <CardDescription>{t("policy.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <Skeleton className="h-24" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : (
          <AgentPackagePolicyFields tenant={tenant} policy={query.data} />
        )}
      </CardContent>
    </Card>
  );
}

export function AgentPackagePolicyFields({ tenant, policy }: AgentPackagePolicyFieldsProps) {
  const { t } = useTranslation("agents");
  const update = useApiMutation({
    mutationFn: (body: PolicyUpdate) => api.agents.updateTenantPackagePolicy({ body }),
    invalidate: [agentPackagePolicyKey(tenant), tenantAgentKeys.all(tenant)],
    success: t("tenant.saved"),
  });
  const overridable = policy.tenant_override_allowed === true;
  const effective = policy.effective_cli_source ?? policy.platform_cli_source ?? "image";
  return (
    <FieldGroup>
      {policy.effective === false ? (
        <Alert data-testid="agent-package-policy-ineffective">
          <TriangleAlertIcon />
          <AlertDescription>{t("policy.ineffective")}</AlertDescription>
        </Alert>
      ) : null}
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("policy.cliSource.label")}</FieldLabel>
          <HelpTip
            content={overridable ? t("policy.cliSource.help") : t("policy.cliSource.notAllowed")}
          />
        </div>
        <OptionSelect
          label={t("policy.cliSource.label")}
          className="w-72"
          value={policy.cli_source}
          disabled={update.isPending || (!overridable && policy.cli_source === "inherit")}
          options={(["inherit", "image", "package"] as const)
            .filter((v) => overridable || v === "inherit" || v === policy.cli_source)
            .map((v) => ({
              value: v,
              label: t(`policy.cliSource.options.${v}`, {
                platform: t(`policy.sources.${policy.platform_cli_source ?? "image"}`),
              }),
            }))}
          onChange={(v) =>
            update.mutate({ cli_source: v === "image" || v === "package" ? v : "inherit" })
          }
        />
        <FieldDescription>
          {t("policy.cliSource.effective", { source: t(`policy.sources.${effective}`) })}
        </FieldDescription>
      </Field>
      <Field orientation="horizontal">
        <Switch
          id="agent-package-policy-member-choice"
          checked={policy.member_version_choice}
          disabled={update.isPending}
          onCheckedChange={(c) => update.mutate({ member_version_choice: c })}
        />
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="agent-package-policy-member-choice">
            {t("policy.memberChoice.label")}
          </FieldLabel>
          <HelpTip content={t("policy.memberChoice.help")} />
        </div>
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("policy.fallback.label")}</FieldLabel>
          <HelpTip content={t("policy.fallback.help")} />
        </div>
        <OptionSelect
          label={t("policy.fallback.label")}
          className="w-72"
          value={policy.compatible_fallback}
          disabled={update.isPending}
          options={(["inherit", "enabled", "disabled"] as const).map((v) => ({
            value: v,
            label: t(`policy.fallback.options.${v}`),
          }))}
          onChange={(v) =>
            update.mutate({
              compatible_fallback: v === "enabled" || v === "disabled" ? v : "inherit",
            })
          }
        />
        <FieldDescription>
          {t(
            policy.effective_compatible_fallback
              ? "policy.fallback.effectiveOn"
              : "policy.fallback.effectiveOff",
          )}
        </FieldDescription>
      </Field>
    </FieldGroup>
  );
}
