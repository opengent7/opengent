import type { components } from "@opengent/sdk";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon } from "~/components/icons";
import { useEffect, useState } from "react";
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
  CardAction,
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
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  galleryURLValid,
  RUNTIME_SWITCH_DEFAULTS,
  RuntimeSwitchesFields,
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
type SecurityCardProps = {
  tenant: Tenant;
  onDirtyChange?: (dirty: boolean) => void;
};
const LEVELS = ["standard", "gvisor", "kata"] as const;

export function securityCardPolicyKey(tenant: Tenant): string {
  const sp = tenant.security_policy;
  return JSON.stringify([
    tenant.id,
    sp.min_sandbox_level,
    sp.allow_member_capabilities,
    sp.break_glass_approval ?? "notify",
    sp.allow_mcp_endpoint ?? false,
    sp.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env,
    sp.ide_extension_marketplace ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace,
    sp.ide_extension_gallery_url ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_gallery_url,
    sp.rebuild_snapshot_fallback ?? RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback,
    sp.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT,
    visibilitySwitchesFrom(sp),
  ]);
}

export function SecurityCard({ tenant, onDirtyChange }: SecurityCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const sp = tenant.security_policy;
  const [minSandboxLevel, setMinSandboxLevel] = useState<Policy["min_sandbox_level"]>(
    sp.min_sandbox_level,
  );
  const [allowMemberCaps, setAllowMemberCaps] = useState(sp.allow_member_capabilities);
  const [breakGlassApproval, setBreakGlassApproval] = useState<
    NonNullable<Policy["break_glass_approval"]>
  >(sp.break_glass_approval ?? "notify");
  const [allowMcpEndpoint, setAllowMcpEndpoint] = useState(sp.allow_mcp_endpoint ?? false);
  const [runtimeSwitches, setRuntimeSwitches] = useState({
    ide_terminal_env: sp.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env,
    ide_extension_marketplace:
      sp.ide_extension_marketplace ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace,
    ide_extension_gallery_url:
      sp.ide_extension_gallery_url ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_gallery_url,
    rebuild_snapshot_fallback:
      sp.rebuild_snapshot_fallback ?? RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback,
  });
  const [sandboxUpgradeApply, setSandboxUpgradeApply] = useState<
    NonNullable<Policy["sandbox_upgrade_apply"]>
  >(sp.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT);
  const [visibility, setVisibility] = useState(visibilitySwitchesFrom(sp));
  const [error, setError] = useState<unknown>(null);

  const runtimeDirty =
    runtimeSwitches.ide_terminal_env !==
      (sp.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env) ||
    runtimeSwitches.ide_extension_marketplace !==
      (sp.ide_extension_marketplace ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace) ||
    runtimeSwitches.ide_extension_gallery_url !==
      (sp.ide_extension_gallery_url ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_gallery_url) ||
    runtimeSwitches.rebuild_snapshot_fallback !==
      (sp.rebuild_snapshot_fallback ?? RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback);

  const dirty =
    visibilitySwitchesDirty(visibility, sp) ||
    minSandboxLevel !== sp.min_sandbox_level ||
    allowMemberCaps !== sp.allow_member_capabilities ||
    breakGlassApproval !== (sp.break_glass_approval ?? "notify") ||
    allowMcpEndpoint !== (sp.allow_mcp_endpoint ?? false) ||
    runtimeDirty ||
    sandboxUpgradeApply !== (sp.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT);

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const switchesValid = galleryURLValid(runtimeSwitches);
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.setSecurityPolicy({
        path: { tenant: tenant.slug },
        body: {
          ...sp,
          min_sandbox_level: minSandboxLevel,
          allow_member_capabilities: allowMemberCaps,
          break_glass_approval: breakGlassApproval,
          allow_mcp_endpoint: allowMcpEndpoint,
          ide_terminal_env: runtimeSwitches.ide_terminal_env,
          ide_extension_marketplace: runtimeSwitches.ide_extension_marketplace,
          ide_extension_gallery_url: runtimeSwitches.ide_extension_gallery_url,
          rebuild_snapshot_fallback: runtimeSwitches.rebuild_snapshot_fallback,
          sandbox_upgrade_apply: sandboxUpgradeApply,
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

  const hasNonDefaultAdvanced =
    Boolean(sp.hide_tenant_egress_rules) ||
    Boolean(sp.targets_require_project_membership) ||
    (sp.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env) !==
      RUNTIME_SWITCH_DEFAULTS.ide_terminal_env ||
    (sp.ide_extension_marketplace ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace) !==
      RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace ||
    (sp.rebuild_snapshot_fallback ?? RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback) !==
      RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback ||
    (sp.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT) !== SANDBOX_UPGRADE_APPLY_DEFAULT;

  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("settings:security.title")}</CardTitle>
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
                className="flex-wrap"
                aria-label={t("settings:security.minSandbox")}
                value={[minSandboxLevel]}
                onValueChange={(v) =>
                  v[0] && setMinSandboxLevel(v[0] as Policy["min_sandbox_level"])
                }
              >
                {LEVELS.map((l) => (
                  <ToggleGroupItem key={l} value={l}>
                    {t(`settings:security.sandboxLevels.${l}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <FieldDescription>
                {t(`settings:security.sandboxLevelHelp.${minSandboxLevel}`)}
              </FieldDescription>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="allow-member-caps"
                checked={allowMemberCaps}
                onCheckedChange={setAllowMemberCaps}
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
                value={breakGlassApproval}
                options={[
                  { value: "notify", label: t("settings:security.breakGlassNotify") },
                  {
                    value: "owner_approval",
                    label: t("settings:security.breakGlassOwnerApproval"),
                  },
                ]}
                onChange={(value) => {
                  if (value === "notify" || value === "owner_approval") {
                    setBreakGlassApproval(value);
                  }
                }}
              />
              <FieldDescription>
                {t("settings:security.breakGlassApprovalWarning")}
              </FieldDescription>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="allow-mcp-endpoint"
                checked={allowMcpEndpoint}
                onCheckedChange={setAllowMcpEndpoint}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="allow-mcp-endpoint">
                  {t("settings:security.mcpEndpoint")}
                </FieldLabel>
                <HelpTip content={t("settings:security.mcpEndpointHelp")} />
              </div>
            </Field>

            <AdvancedSection
              title={t("settings:security.advancedTitle")}
              description={t("settings:security.advancedDescription")}
              defaultOpen={hasNonDefaultAdvanced}
              forceOpen={!switchesValid}
              testId="security-advanced-section"
            >
              <RuntimeSwitchesFields
                value={runtimeSwitches}
                onChange={(next) =>
                  setRuntimeSwitches({
                    ide_terminal_env:
                      next.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env,
                    ide_extension_marketplace:
                      next.ide_extension_marketplace ??
                      RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace,
                    ide_extension_gallery_url:
                      next.ide_extension_gallery_url ??
                      RUNTIME_SWITCH_DEFAULTS.ide_extension_gallery_url,
                    rebuild_snapshot_fallback:
                      next.rebuild_snapshot_fallback ??
                      RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback,
                  })
                }
              />
              <SandboxUpgradeApplyField
                value={sandboxUpgradeApply}
                onChange={setSandboxUpgradeApply}
              />
              <VisibilitySwitchesFields value={visibility} onChange={setVisibility} />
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

      <Card data-testid="security-model-gateway-entry">
        <CardHeader>
          <CardTitle>{t("settings:security.modelGatewaySummaryTitle")}</CardTitle>
          <CardDescription>{t("settings:security.modelGatewaySummaryDescription")}</CardDescription>
          <CardAction>
            <Button
              variant="outline"
              size="sm"
              nativeButton={false}
              render={
                <Link
                  to="/t/$tenantSlug/config/model-gateway"
                  params={{ tenantSlug: tenant.slug }}
                />
              }
            >
              {t("settings:security.openModelGateway")}
              <ChevronRightIcon data-icon="inline-end" />
            </Button>
          </CardAction>
        </CardHeader>
      </Card>
    </div>
  );
}
