import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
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

function isDefaultImagePolicy(policy: Policy): boolean {
  return (
    policy.effective !== false &&
    policy.cli_source === "inherit" &&
    (policy.effective_cli_source ?? policy.platform_cli_source ?? "image") === "image" &&
    policy.tenant_override_allowed !== true &&
    !policy.member_version_choice &&
    policy.compatible_fallback === "inherit"
  );
}

/** 旧版制品策略：放在 Agent 策略页底部的「高级」区，默认折叠；存在非默认配置时自动展开。 */
export function AgentPackagePolicyCard({ tenant }: AgentPackagePolicyCardProps) {
  const { t } = useTranslation("agents");
  const query = useQuery(agentPackagePolicyQuery(tenant));
  // 拿到策略后再挂载折叠区，使「非默认配置自动展开」基于首次拿到的策略，且不会在用户编辑时来回折叠。
  if (query.isPending) return <Skeleton className="h-10" data-testid="agent-package-policy" />;
  return (
    <AdvancedSection
      title={t("policy.title")}
      badge={t("policy.deprecatedBadge")}
      description={t("policy.collapsedDescription")}
      defaultOpen={query.isSuccess && !isDefaultImagePolicy(query.data)}
      forceOpen={query.isError}
      testId="agent-package-policy"
    >
      {query.isError ? (
        <ErrorAlert error={query.error} />
      ) : (
        <AgentPackagePolicyFields tenant={tenant} policy={query.data} />
      )}
    </AdvancedSection>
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
