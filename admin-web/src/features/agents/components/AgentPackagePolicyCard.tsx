import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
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

export function AgentPackagePolicyCard({ tenant }: AgentPackagePolicyCardProps) {
  const { t } = useTranslation("agents");
  const query = useQuery(agentPackagePolicyQuery(tenant));
  const [expanded, setExpanded] = useState(false);
  const defaultImageOnly = query.data ? isDefaultImagePolicy(query.data) : false;
  const open = !defaultImageOnly || expanded;
  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between gap-4">
        <CardTitle className="flex items-center gap-2">
          {t("policy.title")}
          <Badge variant="secondary">{t("policy.deprecatedBadge")}</Badge>
        </CardTitle>
        {defaultImageOnly && open ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 text-xs text-muted-foreground"
            aria-expanded={true}
            onClick={() => setExpanded(false)}
          >
            <ChevronDownIcon data-icon="inline-start" />
            {t("policy.collapse")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <Skeleton className="h-24" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : !open ? (
          <div className="flex flex-col gap-3">
            <p className="text-xs text-muted-foreground">{t("policy.collapsedDescription")}</p>
            <div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-expanded={false}
                onClick={() => setExpanded(true)}
              >
                <ChevronRightIcon data-icon="inline-start" />
                {t("policy.expand")}
              </Button>
            </div>
          </div>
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
