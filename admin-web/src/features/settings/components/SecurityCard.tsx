import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { isApiError } from "~/api/errors";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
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
  CONTINUATION_MISMATCH_DEFAULT,
  ContinuationMismatchField,
} from "~/features/settings/components/ContinuationMismatchField";
import {
  MODEL_RESTART_CHANGES_DEFAULT,
  ModelRestartChangesField,
} from "~/features/settings/components/ModelRestartChangesField";
import {
  memberLimitValid,
  modelKeySwitchesBody,
  modelKeySwitchesDirty,
  modelKeySwitchesFrom,
  ModelKeySwitchesFields,
} from "~/features/settings/components/ModelKeySwitchesFields";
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

/**
 * 安全策略（需求文档 §6.8.5）：最低沙箱等级、是否允许成员自行添加 Skill / MCP、是否允许直接注入模型 Key（D-057）、
 * 受控访问审批方式、是否允许把实例作为 MCP 端点（M6 M，D-073）、实例是否经模型网关使用已发布路由组（M6 L）、
 * 是否允许签发模型网关虚拟 Key 及其有效期上限（P1）；实例与 Runtime 的可选行为见 RuntimeSwitchesFields。
 */
export function SecurityCard({ tenant }: SecurityCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const { t: tSwitch } = useTranslation("gatewaySwitches");
  const [p, setP] = useState<Policy>({
    ...tenant.security_policy,
    allow_direct_model_keys: tenant.security_policy.allow_direct_model_keys ?? true,
    break_glass_approval: tenant.security_policy.break_glass_approval ?? "notify",
    allow_mcp_endpoint: tenant.security_policy.allow_mcp_endpoint ?? false,
    instance_model_gateway: tenant.security_policy.instance_model_gateway ?? true,
    allow_model_virtual_keys: tenant.security_policy.allow_model_virtual_keys ?? false,
    model_virtual_key_max_ttl_days: tenant.security_policy.model_virtual_key_max_ttl_days ?? 90,
    ...withSwitchDefaults(tenant.security_policy),
    sandbox_upgrade_apply:
      tenant.security_policy.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT,
    continuation_model_mismatch:
      tenant.security_policy.continuation_model_mismatch ?? CONTINUATION_MISMATCH_DEFAULT,
    model_gateway_restart_changes:
      tenant.security_policy.model_gateway_restart_changes ?? MODEL_RESTART_CHANGES_DEFAULT,
    record_backend_cost: tenant.security_policy.record_backend_cost ?? false,
    model_gateway_loop_guard: tenant.security_policy.model_gateway_loop_guard ?? false,
    model_gateway_stream_continuation:
      tenant.security_policy.model_gateway_stream_continuation ?? false,
    model_gateway_pii_masking: tenant.security_policy.model_gateway_pii_masking ?? false,
    model_gateway_content_routing: tenant.security_policy.model_gateway_content_routing ?? false,
  });
  const [maxTTL, setMaxTTL] = useState(String(p.model_virtual_key_max_ttl_days ?? 90));
  const maxTTLValid = /^\d+$/.test(maxTTL) && Number(maxTTL) >= 1 && Number(maxTTL) <= 365;
  const [keySwitches, setKeySwitches] = useState(modelKeySwitchesFrom(tenant.security_policy));
  const [visibility, setVisibility] = useState(visibilitySwitchesFrom(tenant.security_policy));
  const [error, setError] = useState<unknown>(null);
  const dirty =
    modelKeySwitchesDirty(keySwitches, tenant.security_policy) ||
    visibilitySwitchesDirty(visibility, tenant.security_policy) ||
    p.min_sandbox_level !== tenant.security_policy.min_sandbox_level ||
    p.allow_member_capabilities !== tenant.security_policy.allow_member_capabilities ||
    p.allow_direct_model_keys !== (tenant.security_policy.allow_direct_model_keys ?? true) ||
    p.break_glass_approval !== (tenant.security_policy.break_glass_approval ?? "notify") ||
    p.allow_mcp_endpoint !== (tenant.security_policy.allow_mcp_endpoint ?? false) ||
    p.instance_model_gateway !== (tenant.security_policy.instance_model_gateway ?? true) ||
    p.allow_model_virtual_keys !== (tenant.security_policy.allow_model_virtual_keys ?? false) ||
    Number(maxTTL) !== (tenant.security_policy.model_virtual_key_max_ttl_days ?? 90) ||
    switchesDirty(p, tenant.security_policy) ||
    p.sandbox_upgrade_apply !==
      (tenant.security_policy.sandbox_upgrade_apply ?? SANDBOX_UPGRADE_APPLY_DEFAULT) ||
    p.continuation_model_mismatch !==
      (tenant.security_policy.continuation_model_mismatch ?? CONTINUATION_MISMATCH_DEFAULT) ||
    p.model_gateway_restart_changes !==
      (tenant.security_policy.model_gateway_restart_changes ?? MODEL_RESTART_CHANGES_DEFAULT) ||
    p.record_backend_cost !== (tenant.security_policy.record_backend_cost ?? false) ||
    p.model_gateway_loop_guard !== (tenant.security_policy.model_gateway_loop_guard ?? false) ||
    p.model_gateway_stream_continuation !==
      (tenant.security_policy.model_gateway_stream_continuation ?? false) ||
    p.model_gateway_pii_masking !== (tenant.security_policy.model_gateway_pii_masking ?? false) ||
    p.model_gateway_content_routing !==
      (tenant.security_policy.model_gateway_content_routing ?? false);
  const switchesValid = galleryURLValid(p);
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.setSecurityPolicy({
        path: { tenant: tenant.slug },
        body: {
          ...p,
          model_virtual_key_max_ttl_days: Number(maxTTL),
          ...modelKeySwitchesBody(keySwitches),
          ...visibility,
        },
      }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success: t("settings:saved"),
  });
  const blocking =
    isApiError(error, "INVALID_STATE") && Array.isArray(error.details.instance_classes)
      ? (error.details.instance_classes as string[])
      : null;
  const directProviders =
    isApiError(error, "INVALID_STATE") && Array.isArray(error.details.model_provider_ids)
      ? (error.details.model_provider_ids as string[])
      : null;
  return (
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
          ) : directProviders ? (
            <Alert variant="destructive">
              <AlertTitle>{t("settings:security.directBlockedTitle")}</AlertTitle>
              <AlertDescription>
                {t("settings:security.directBlocked", { count: directProviders.length })}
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
          <Field orientation="horizontal">
            <Switch
              id="instance-model-gateway"
              checked={p.instance_model_gateway ?? true}
              onCheckedChange={(c) => setP({ ...p, instance_model_gateway: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="instance-model-gateway">
                {t("settings:security.instanceModelGateway")}
              </FieldLabel>
              <HelpTip content={t("settings:security.instanceModelGatewayHelp")} />
            </div>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="allow-model-virtual-keys"
              checked={p.allow_model_virtual_keys ?? false}
              onCheckedChange={(c) => setP({ ...p, allow_model_virtual_keys: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="allow-model-virtual-keys">
                {t("settings:security.modelVirtualKeys")}
              </FieldLabel>
              <HelpTip content={t("settings:security.modelVirtualKeysHelp")} />
            </div>
          </Field>
          <Field data-invalid={!maxTTLValid || undefined}>
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="model-virtual-key-max-ttl">
                {t("settings:security.modelVirtualKeyMaxTTL")}
              </FieldLabel>
              <HelpTip content={t("settings:security.modelVirtualKeyMaxTTLHelp")} />
            </div>
            <Input
              id="model-virtual-key-max-ttl"
              inputMode="numeric"
              className="w-32 tabular-nums"
              value={maxTTL}
              aria-invalid={!maxTTLValid || undefined}
              onChange={(e) => setMaxTTL(e.target.value.trim())}
            />
            {!maxTTLValid ? (
              <FieldError>{t("settings:security.modelVirtualKeyMaxTTLInvalid")}</FieldError>
            ) : null}
          </Field>
          <ModelKeySwitchesFields value={keySwitches} onChange={setKeySwitches} />
          <ContinuationMismatchField
            value={p.continuation_model_mismatch}
            onChange={(next) => setP({ ...p, continuation_model_mismatch: next })}
          />
          <ModelRestartChangesField
            value={p.model_gateway_restart_changes}
            onChange={(next) => setP({ ...p, model_gateway_restart_changes: next })}
          />
          <Field orientation="horizontal">
            <Switch
              id="record-backend-cost"
              checked={p.record_backend_cost ?? false}
              onCheckedChange={(c) => setP({ ...p, record_backend_cost: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="record-backend-cost">{tSwitch("backendCost.label")}</FieldLabel>
              <HelpTip content={tSwitch("backendCost.help")} />
            </div>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="model-gateway-loop-guard"
              checked={p.model_gateway_loop_guard ?? false}
              onCheckedChange={(c) => setP({ ...p, model_gateway_loop_guard: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="model-gateway-loop-guard">
                {tSwitch("loopGuard.label")}
              </FieldLabel>
              <HelpTip content={tSwitch("loopGuard.help")} />
            </div>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="model-gateway-stream-continuation"
              checked={p.model_gateway_stream_continuation ?? false}
              onCheckedChange={(c) => setP({ ...p, model_gateway_stream_continuation: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="model-gateway-stream-continuation">
                {tSwitch("streamContinuation.label")}
              </FieldLabel>
              <HelpTip content={tSwitch("streamContinuation.help")} />
            </div>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="model-gateway-pii-masking"
              checked={p.model_gateway_pii_masking ?? false}
              onCheckedChange={(c) => setP({ ...p, model_gateway_pii_masking: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="model-gateway-pii-masking">
                {tSwitch("piiMasking.label")}
              </FieldLabel>
              <HelpTip content={tSwitch("piiMasking.help")} />
            </div>
          </Field>
          <Field orientation="horizontal">
            <Switch
              id="model-gateway-content-routing"
              checked={p.model_gateway_content_routing ?? false}
              onCheckedChange={(c) => setP({ ...p, model_gateway_content_routing: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="model-gateway-content-routing">
                {tSwitch("contentRouting.label")}
              </FieldLabel>
              <HelpTip content={tSwitch("contentRouting.help")} />
            </div>
          </Field>
          <RuntimeSwitchesFields value={p} onChange={(next) => setP({ ...p, ...next })} />
          <SandboxUpgradeApplyField
            value={p.sandbox_upgrade_apply}
            onChange={(next) => setP({ ...p, sandbox_upgrade_apply: next })}
          />
          <VisibilitySwitchesFields value={visibility} onChange={setVisibility} />
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={
            !dirty ||
            !maxTTLValid ||
            !switchesValid ||
            !memberLimitValid(keySwitches) ||
            save.isPending
          }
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
