import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { providersQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import {
  galleryURLValid,
  RuntimeSwitchesFields,
  switchesDirty,
  withSwitchDefaults,
} from "~/features/settings/components/RuntimeSwitchesFields";
import {
  SANDBOX_UPGRADE_APPLY_DEFAULT,
  SandboxUpgradeApplyField,
} from "~/features/settings/components/SandboxUpgradeApplyField";
import {
  visibilitySwitchesDirty,
  visibilitySwitchesFrom,
  VisibilitySwitchesFields,
} from "~/features/settings/components/VisibilitySwitchesFields";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];
type Policy = components["schemas"]["TenantSecurityPolicy"];
type SecurityCardProps = { tenant: Tenant };
const LEVELS = ["standard", "gvisor", "kata"] as const;

export function securityCardPolicyKey(tenant: Tenant): string {
  const sp = tenant.security_policy;
  return JSON.stringify([
    tenant.id,
    sp.min_sandbox_level,
    sp.allow_member_capabilities,
    sp.allow_direct_model_keys ?? true,
    sp.break_glass_approval ?? "notify",
    sp.allow_mcp_endpoint ?? false,
    sp.ide_terminal_env,
    sp.ide_extension_marketplace,
    sp.ide_extension_gallery_url,
    sp.rebuild_snapshot_fallback,
    sp.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT,
    visibilitySwitchesFrom(sp),
  ]);
}

export function SecurityCard({ tenant }: SecurityCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [p, setP] = useState<Policy>({
    ...tenant.security_policy,
    allow_direct_model_keys: tenant.security_policy.allow_direct_model_keys ?? true,
    break_glass_approval: tenant.security_policy.break_glass_approval ?? "notify",
    allow_mcp_endpoint: tenant.security_policy.allow_mcp_endpoint ?? false,
    ...withSwitchDefaults(tenant.security_policy),
    sandbox_upgrade_apply:
      tenant.security_policy.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT,
  });
  const [visibility, setVisibility] = useState(visibilitySwitchesFrom(tenant.security_policy));
  const [error, setError] = useState<unknown>(null);
  const dirty =
    visibilitySwitchesDirty(visibility, tenant.security_policy) ||
    p.min_sandbox_level !== tenant.security_policy.min_sandbox_level ||
    p.allow_member_capabilities !== tenant.security_policy.allow_member_capabilities ||
    p.allow_direct_model_keys !== (tenant.security_policy.allow_direct_model_keys ?? true) ||
    p.break_glass_approval !== (tenant.security_policy.break_glass_approval ?? "notify") ||
    p.allow_mcp_endpoint !== (tenant.security_policy.allow_mcp_endpoint ?? false) ||
    switchesDirty(
      {
        ide_terminal_env: p.ide_terminal_env,
        ide_extension_marketplace: p.ide_extension_marketplace,
        ide_extension_gallery_url: p.ide_extension_gallery_url,
        rebuild_snapshot_fallback: p.rebuild_snapshot_fallback,
      },
      {
        ide_terminal_env: tenant.security_policy.ide_terminal_env,
        ide_extension_marketplace: tenant.security_policy.ide_extension_marketplace,
        ide_extension_gallery_url: tenant.security_policy.ide_extension_gallery_url,
        rebuild_snapshot_fallback: tenant.security_policy.rebuild_snapshot_fallback,
      },
    ) ||
    p.sandbox_upgrade_apply !==
      (tenant.security_policy.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT);
  const switchesValid = galleryURLValid(p);
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.setSecurityPolicy({
        path: { tenant: tenant.slug },
        body: {
          ...tenant.security_policy,
          min_sandbox_level: p.min_sandbox_level,
          allow_member_capabilities: p.allow_member_capabilities,
          allow_direct_model_keys: p.allow_direct_model_keys,
          break_glass_approval: p.break_glass_approval,
          allow_mcp_endpoint: p.allow_mcp_endpoint,
          ide_terminal_env: p.ide_terminal_env,
          ide_extension_marketplace: p.ide_extension_marketplace,
          ide_extension_gallery_url: p.ide_extension_gallery_url,
          rebuild_snapshot_fallback: p.rebuild_snapshot_fallback,
          sandbox_upgrade_apply: p.sandbox_upgrade_apply,
          ...visibility,
        },
      }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success: t("settings:saved"),
    toastError: false,
  });
  const blocking =
    isApiError(error, "INVALID_STATE") && Array.isArray(error.details.instance_classes)
      ? (error.details.instance_classes as string[])
      : null;
  const directProviders =
    isApiError(error, "INVALID_STATE") &&
    Array.isArray(error.details.model_provider_ids) &&
    error.details.model_provider_ids.length > 0
      ? (error.details.model_provider_ids as string[])
      : null;
  const legacyProviders = useQuery({
    ...providersQuery(tenant.slug),
    enabled: directProviders !== null && directProviders.length > 0,
  });
  const directProviderNames = directProviders
    ? directProviders.map((id) => {
        const match = legacyProviders.data?.items.find((item) => item.id === id);
        return match?.name || id;
      })
    : [];
  const hasNonDefaultAdvanced =
    !(tenant.security_policy.allow_direct_model_keys ?? true) ||
    Boolean(tenant.security_policy.hide_tenant_egress_rules) ||
    Boolean(tenant.security_policy.targets_require_project_membership);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:security.title")}</CardTitle>
        <CardDescription>{t("settings:security.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {blocking ? (
            <Alert variant="destructive">
              <AlertTitle>{t("settings:security.blockedTitle")}</AlertTitle>
              <AlertDescription>
                {t("settings:security.blocked", { classes: blocking.join(", ") })}
              </AlertDescription>
            </Alert>
          ) : directProviders ? (
            <Alert variant="destructive">
              <AlertTitle>{t("settings:security.directBlockedTitle")}</AlertTitle>
              <AlertDescription className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <span>
                  {t("settings:security.directBlocked", {
                    count: directProviders.length,
                    providers: directProviderNames.join(", "),
                  })}
                </span>
                <Link
                  to="/t/$tenantSlug/config/model-providers"
                  params={{ tenantSlug: tenant.slug }}
                  className="font-medium underline underline-offset-4"
                >
                  {t("settings:security.goToLegacyProviders")}
                </Link>
              </AlertDescription>
            </Alert>
          ) : error ? (
            <ErrorAlert error={error} />
          ) : null}
          <Field>
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("settings:security.minSandbox")}</FieldLabel>
              <HelpTip content={t("settings:security.minSandboxHelp")} />
            </div>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("settings:security.minSandbox")}
              value={[p.min_sandbox_level]}
              onValueChange={(v) =>
                v[0] && setP({ ...p, min_sandbox_level: v[0] as Policy["min_sandbox_level"] })
              }
            >
              {LEVELS.map((l) => (
                <ToggleGroupItem key={l} value={l} className="font-mono">
                  {l}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="allow-member-caps"
              checked={p.allow_member_capabilities}
              onCheckedChange={(c) => setP({ ...p, allow_member_capabilities: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="allow-member-caps">
                {t("settings:security.memberCapabilities")}
              </FieldLabel>
              <HelpTip content={t("settings:security.memberCapabilitiesHelp")} />
            </div>
          </Field>
          <Field>
            <FieldLabel>{t("settings:security.breakGlassApproval")}</FieldLabel>
            <OptionSelect
              label={t("settings:security.breakGlassApproval")}
              value={p.break_glass_approval}
              options={[
                { value: "notify", label: t("settings:security.breakGlassNotify") },
                { value: "owner_approval", label: t("settings:security.breakGlassOwnerApproval") },
              ]}
              onChange={(value) => {
                if (value === "notify" || value === "owner_approval") {
                  setP({ ...p, break_glass_approval: value });
                }
              }}
            />
            <FieldDescription>{t("settings:security.breakGlassApprovalWarning")}</FieldDescription>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="allow-mcp-endpoint"
              checked={p.allow_mcp_endpoint ?? false}
              onCheckedChange={(c) => setP({ ...p, allow_mcp_endpoint: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="allow-mcp-endpoint">
                {t("settings:security.mcpEndpoint")}
              </FieldLabel>
              <HelpTip content={t("settings:security.mcpEndpointHelp")} />
            </div>
          </Field>
          <div
            data-testid="security-model-gateway-entry"
            className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-muted/20 p-3.5"
          >
            <div className="flex min-w-0 flex-col gap-0.5">
              <span className="text-sm font-medium">
                {t("settings:security.modelGatewaySummaryTitle")}
              </span>
              <span className="text-xs text-muted-foreground">
                {t("settings:security.modelGatewaySummaryDescription")}
              </span>
            </div>
            <GatewaySettingsButton tenant={tenant.slug} />
          </div>
          <RuntimeSwitchesFields value={p} onChange={(next) => setP({ ...p, ...next })} />
          <SandboxUpgradeApplyField
            value={p.sandbox_upgrade_apply}
            onChange={(next) => setP({ ...p, sandbox_upgrade_apply: next })}
          />
          <AdvancedSection
            title={t("settings:security.advancedTitle")}
            description={t("settings:security.advancedDescription")}
            defaultOpen={hasNonDefaultAdvanced}
            testId="security-advanced-section"
          >
            <VisibilitySwitchesFields value={visibility} onChange={setVisibility} />
            <Field orientation="horizontal">
              <Switch
                id="allow-direct-model-keys"
                checked={p.allow_direct_model_keys ?? true}
                onCheckedChange={(c) => setP({ ...p, allow_direct_model_keys: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="allow-direct-model-keys">
                  {t("settings:security.directModelKeys")}
                </FieldLabel>
                <HelpTip content={t("settings:security.directModelKeysHelp")} />
              </div>
            </Field>
          </AdvancedSection>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || !switchesValid || save.isPending}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
