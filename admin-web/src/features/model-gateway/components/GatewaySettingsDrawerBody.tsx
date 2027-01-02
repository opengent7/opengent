import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { memo, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { meKeys } from "~/features/auth/api";
import { providersQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { modelGatewayKeys, providerPluginsQuery } from "~/features/model-gateway/api";
import type { GatewaySettingsSection } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { modelKeyKeys } from "~/features/model-keys/api";
import {
  CONTINUATION_MISMATCH_DEFAULT,
  ContinuationMismatchField,
} from "~/features/settings/components/ContinuationMismatchField";
import {
  memberLimitValid,
  modelKeySwitchesBody,
  modelKeySwitchesDirty,
  modelKeySwitchesFrom,
  ModelKeySwitchesFields,
} from "~/features/settings/components/ModelKeySwitchesFields";
import {
  MODEL_RESTART_CHANGES_DEFAULT,
  ModelRestartChangesField,
} from "~/features/settings/components/ModelRestartChangesField";
import { withSwitchDefaults } from "~/features/settings/components/RuntimeSwitchesFields";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { llmUsageKeys } from "~/features/usage/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type SubscriptionApproval = NonNullable<Policy["subscription_plugin_approvals"]>[number];

const EMPTY_APPROVALS: SubscriptionApproval[] = [];
const APPROVALS_VIRTUAL_THRESHOLD = 30;
const APPROVALS_ROW_HEIGHT = 54;
const APPROVALS_VIEWPORT_HEIGHT = 288;
const APPROVALS_OVERSCAN = 6;

const policyRevisionIds = new WeakMap<Policy, number>();
let nextPolicyRevisionId = 0;

function getPolicyRevisionKey(policy: Policy): number {
  const existing = policyRevisionIds.get(policy);
  if (existing !== undefined) return existing;
  nextPolicyRevisionId += 1;
  policyRevisionIds.set(policy, nextPolicyRevisionId);
  return nextPolicyRevisionId;
}

function areApprovalsEqual(
  a: readonly SubscriptionApproval[],
  b: readonly SubscriptionApproval[],
): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    const left = a[i];
    const right = b[i];
    if (
      !left ||
      !right ||
      left.spec !== right.spec ||
      left.integrity !== right.integrity ||
      Boolean(left.tos_ack) !== Boolean(right.tos_ack)
    ) {
      return false;
    }
  }
  return true;
}

export type GatewaySettingsDrawerBodyProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  focusSection?: GatewaySettingsSection;
};

export type GatewaySettingsFormProps = {
  tenant: string;
  tenantId?: string;
  policy: Policy;
  focusSection?: GatewaySettingsSection;
  onClose: () => void;
  onRequestClose?: () => void;
  onDirtyChange?: (dirty: boolean, saving: boolean) => void;
  onOpenPii?: () => void;
  onOpenLegacy?: () => void;
};

export function GatewaySettingsDrawerBody({
  tenant,
  open,
  onOpenChange,
  focusSection,
}: GatewaySettingsDrawerBodyProps) {
  const navigate = useNavigate();
  const detail = useQuery({ ...tenantQuery(tenant), enabled: open });
  const [formState, setFormState] = useState({ dirty: false, saving: false });
  const pendingActionRef = useRef<(() => void) | null>(null);
  const closeNow = () => {
    pendingActionRef.current = null;
    setFormState({ dirty: false, saving: false });
    onOpenChange(false);
  };
  const closeAndRun = () => {
    const after = pendingActionRef.current;
    pendingActionRef.current = null;
    closeNow();
    after?.();
  };
  const guard = useDirtyGuard({
    dirty: formState.dirty,
    blocked: formState.saving,
    onClose: closeAndRun,
  });
  const requestCloseOrNavigate = (after?: () => void) => {
    if (formState.saving) return;
    pendingActionRef.current = after ?? null;
    guard.requestClose();
  };
  if (!open) return null;
  return (
    <Sheet
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) requestCloseOrNavigate();
      }}
    >
      <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-xl">
        {detail.data ? (
          <GatewaySettingsForm
            key={`${detail.data.id}:${getPolicyRevisionKey(detail.data.security_policy)}`}
            tenant={tenant}
            tenantId={detail.data.id}
            policy={detail.data.security_policy}
            focusSection={focusSection}
            onClose={closeNow}
            onRequestClose={() => requestCloseOrNavigate()}
            onDirtyChange={(dirty, saving) =>
              setFormState((prev) =>
                prev.dirty === dirty && prev.saving === saving ? prev : { dirty, saving },
              )
            }
            onOpenPii={() => {
              closeNow();
              void navigate({
                to: "/t/$tenantSlug/config/model-gateway-policies",
                params: { tenantSlug: tenant },
                search: { tab: "pii" },
              });
            }}
            onOpenLegacy={() =>
              requestCloseOrNavigate(
                () =>
                  void navigate({
                    to: "/t/$tenantSlug/config/model-providers",
                    params: { tenantSlug: tenant },
                  }),
              )
            }
          />
        ) : detail.isError ? (
          <div className="p-6">
            <ErrorAlert error={detail.error} onRetry={() => void detail.refetch()} />
          </div>
        ) : (
          <div className="flex flex-col gap-4 p-6">
            <Skeleton className="h-28" />
            <Skeleton className="h-44" />
            <Skeleton className="h-28" />
          </div>
        )}
      </SheetContent>
      <ConfirmDialog
        {...guard.confirmProps}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) pendingActionRef.current = null;
          guard.confirmProps.onOpenChange(nextOpen);
        }}
      />
    </Sheet>
  );
}

const D129_FIELD_LABEL_KEYS: Record<string, string> = {
  model_gateway_body_capture: "gatewaySwitches:d129.bodyCapture",
  eval_body_capture: "gatewaySwitches:d129.evalBodyCapture",
  model_gateway_pii_audit_records: "gatewaySwitches:d129.piiAuditRecords",
  model_gateway_upstream_error_echo: "gatewaySwitches:d129.upstreamErrorEcho",
  model_gateway_policy_system_prompt: "gatewaySwitches:d129.policySystemPrompt",
  model_gateway_policy_regex: "gatewaySwitches:d129.policyRegex",
  model_gateway_provider_plugins: "gatewaySwitches:d129.providerPlugins",
  model_gateway_subscription_providers: "gatewaySwitches:d129.subscriptionProviders",
};

const SRI_INTEGRITY_RE = /^sha(256|384|512)-[A-Za-z0-9+/=_-]{32,128}$/;

function approvalKey(entry: { spec: string; integrity: string }): string {
  return `${entry.spec.toLowerCase()}\0${entry.integrity}`;
}

export function GatewaySettingsForm({
  tenant,
  tenantId,
  policy,
  focusSection,
  onClose,
  onRequestClose,
  onDirtyChange,
  onOpenPii,
  onOpenLegacy,
}: GatewaySettingsFormProps) {
  const { t } = useTranslation(["modelGateway", "settings", "gatewaySwitches", "common"]);
  const queryClient = useQueryClient();
  const baseDefaults = withSwitchDefaults(policy);
  const [p, setP] = useState<Policy>({
    ...policy,
    ...baseDefaults,
    instance_model_gateway: policy.instance_model_gateway ?? true,
    allow_direct_model_keys: policy.allow_direct_model_keys ?? true,
    allow_model_virtual_keys: policy.allow_model_virtual_keys ?? false,
    model_virtual_key_max_ttl_days: policy.model_virtual_key_max_ttl_days ?? 90,
    continuation_model_mismatch:
      policy.continuation_model_mismatch ?? CONTINUATION_MISMATCH_DEFAULT,
    model_gateway_restart_changes:
      policy.model_gateway_restart_changes ?? MODEL_RESTART_CHANGES_DEFAULT,
    record_backend_cost: policy.record_backend_cost ?? false,
    model_gateway_pii_masking: policy.model_gateway_pii_masking ?? false,
    model_gateway_loop_guard: policy.model_gateway_loop_guard ?? false,
    model_gateway_stream_continuation: policy.model_gateway_stream_continuation ?? false,
    model_gateway_content_routing: policy.model_gateway_content_routing ?? false,
    model_gateway_body_capture: policy.model_gateway_body_capture ?? false,
    eval_body_capture: policy.eval_body_capture ?? false,
    model_gateway_pii_audit_records: policy.model_gateway_pii_audit_records ?? false,
    model_gateway_upstream_error_echo: policy.model_gateway_upstream_error_echo ?? false,
    model_gateway_policy_system_prompt: policy.model_gateway_policy_system_prompt ?? false,
    model_gateway_policy_regex: policy.model_gateway_policy_regex ?? false,
    model_gateway_provider_plugins: policy.model_gateway_provider_plugins ?? false,
    model_gateway_subscription_providers: policy.model_gateway_subscription_providers ?? false,
    subscription_plugin_approvals: policy.subscription_plugin_approvals ?? EMPTY_APPROVALS,
  });
  const platD129 = policy.platform_model_gateway_d129;
  const [maxTTL, setMaxTTL] = useState(String(p.model_virtual_key_max_ttl_days ?? 90));
  const [maxTTLTouched, setMaxTTLTouched] = useState(false);
  const [keySwitches, setKeySwitches] = useState(modelKeySwitchesFrom(policy));
  const [error, setError] = useState<unknown>(null);
  const [confirmLeavePii, setConfirmLeavePii] = useState(false);

  const sectionRefs = useRef<Partial<Record<GatewaySettingsSection, HTMLElement | null>>>({});

  useEffect(() => {
    if (!focusSection) return;
    const el = sectionRefs.current[focusSection];
    el?.scrollIntoView?.({ block: "start", behavior: "smooth" });
  }, [focusSection]);

  const setSectionRef = (section: GatewaySettingsSection) => (el: HTMLElement | null) => {
    sectionRefs.current[section] = el;
  };

  const approvals = p.subscription_plugin_approvals ?? EMPTY_APPROVALS;
  const savedApprovals = policy.subscription_plugin_approvals ?? EMPTY_APPROVALS;
  const approvalsDirty = !areApprovalsEqual(approvals, savedApprovals);
  const delegationAllowed = Boolean(platD129?.allow_tenant_subscription_plugin_approval);
  const showSubscriptionApprovals = delegationAllowed && Boolean(p.model_gateway_provider_plugins);

  const handleAddApproval = (spec: string, integrity: string) => {
    const candidateKey = approvalKey({ spec, integrity });
    setP((prev) => {
      const current = prev.subscription_plugin_approvals ?? EMPTY_APPROVALS;
      return {
        ...prev,
        subscription_plugin_approvals: [
          ...current.filter((item) => approvalKey(item) !== candidateKey),
          { spec, integrity, tos_ack: true },
        ],
      };
    });
  };

  const handleRevokeApproval = (targetKey: string) => {
    setP((prev) => {
      const current = prev.subscription_plugin_approvals ?? EMPTY_APPROVALS;
      return {
        ...prev,
        subscription_plugin_approvals: current.filter((item) => approvalKey(item) !== targetKey),
      };
    });
  };

  const directProviders =
    isApiError(error, "INVALID_STATE") &&
    Array.isArray(error.details.model_provider_ids) &&
    error.details.model_provider_ids.length > 0
      ? (error.details.model_provider_ids as string[])
      : null;
  const legacyProviders = useQuery({
    ...providersQuery(tenant),
    enabled: directProviders !== null && directProviders.length > 0,
  });
  const legacyProviderNameMap = new Map(
    (legacyProviders.data?.items ?? []).map((item) => [item.id, item.name]),
  );
  const directProviderNames = directProviders
    ? directProviders.map((id) => legacyProviderNameMap.get(id) || id)
    : [];

  const maxTTLValid = /^\d+$/.test(maxTTL) && Number(maxTTL) >= 1 && Number(maxTTL) <= 365;
  const showMaxTTLError = !maxTTLValid && (maxTTLTouched || maxTTL.trim() !== "");
  const savedTTL = policy.model_virtual_key_max_ttl_days ?? 90;
  const instanceGatewayOn = p.instance_model_gateway ?? true;

  const dirty =
    modelKeySwitchesDirty(keySwitches, policy) ||
    approvalsDirty ||
    p.instance_model_gateway !== (policy.instance_model_gateway ?? true) ||
    p.allow_direct_model_keys !== (policy.allow_direct_model_keys ?? true) ||
    p.allow_model_virtual_keys !== (policy.allow_model_virtual_keys ?? false) ||
    (Boolean(p.allow_model_virtual_keys) && Number(maxTTL) !== savedTTL) ||
    p.continuation_model_mismatch !==
      (policy.continuation_model_mismatch ?? CONTINUATION_MISMATCH_DEFAULT) ||
    p.model_gateway_restart_changes !==
      (policy.model_gateway_restart_changes ?? MODEL_RESTART_CHANGES_DEFAULT) ||
    p.record_backend_cost !== (policy.record_backend_cost ?? false) ||
    p.model_gateway_pii_masking !== (policy.model_gateway_pii_masking ?? false) ||
    p.model_gateway_loop_guard !== (policy.model_gateway_loop_guard ?? false) ||
    p.model_gateway_stream_continuation !== (policy.model_gateway_stream_continuation ?? false) ||
    p.model_gateway_content_routing !== (policy.model_gateway_content_routing ?? false) ||
    p.model_gateway_body_capture !== (policy.model_gateway_body_capture ?? false) ||
    p.eval_body_capture !== (policy.eval_body_capture ?? false) ||
    p.model_gateway_pii_audit_records !== (policy.model_gateway_pii_audit_records ?? false) ||
    p.model_gateway_upstream_error_echo !== (policy.model_gateway_upstream_error_echo ?? false) ||
    p.model_gateway_policy_system_prompt !== (policy.model_gateway_policy_system_prompt ?? false) ||
    p.model_gateway_policy_regex !== (policy.model_gateway_policy_regex ?? false) ||
    p.model_gateway_provider_plugins !== (policy.model_gateway_provider_plugins ?? false) ||
    p.model_gateway_subscription_providers !==
      (policy.model_gateway_subscription_providers ?? false) ||
    p.model_gateway_unrouted_keys !== baseDefaults.model_gateway_unrouted_keys;

  const save = useApiMutation({
    mutationFn: () => {
      const body: Policy = {
        ...policy,
        instance_model_gateway: p.instance_model_gateway,
        allow_direct_model_keys: p.allow_direct_model_keys,
        allow_model_virtual_keys: p.allow_model_virtual_keys,
        model_virtual_key_max_ttl_days:
          p.allow_model_virtual_keys && maxTTLValid ? Number(maxTTL) : savedTTL,
        continuation_model_mismatch: p.continuation_model_mismatch,
        model_gateway_restart_changes: p.model_gateway_restart_changes,
        record_backend_cost: p.record_backend_cost,
        model_gateway_pii_masking: p.model_gateway_pii_masking,
        model_gateway_loop_guard: p.model_gateway_loop_guard,
        model_gateway_stream_continuation: p.model_gateway_stream_continuation,
        model_gateway_content_routing: p.model_gateway_content_routing,
        model_gateway_body_capture: p.model_gateway_body_capture,
        eval_body_capture: p.eval_body_capture,
        model_gateway_pii_audit_records: p.model_gateway_pii_audit_records,
        model_gateway_upstream_error_echo: p.model_gateway_upstream_error_echo,
        model_gateway_policy_system_prompt: p.model_gateway_policy_system_prompt,
        model_gateway_policy_regex: p.model_gateway_policy_regex,
        model_gateway_provider_plugins: p.model_gateway_provider_plugins,
        model_gateway_subscription_providers: p.model_gateway_subscription_providers,
        ...(approvalsDirty ? { subscription_plugin_approvals: approvals } : {}),
        ...(p.model_gateway_unrouted_keys !== baseDefaults.model_gateway_unrouted_keys
          ? { model_gateway_unrouted_keys: p.model_gateway_unrouted_keys }
          : {}),
        ...(modelKeySwitchesDirty(keySwitches, policy) ? modelKeySwitchesBody(keySwitches) : {}),
      };
      return api.tenants.setSecurityPolicy({ path: { tenant }, body });
    },
    invalidate: [
      tenantKeys.detail(tenant),
      modelKeyKeys.tenantAll(tenant),
      modelGatewayKeys.providerPlugins(tenant),
      modelGatewayKeys.providers(tenant),
    ],
    success: t("settings:saved"),
    onSuccess: async () => {
      const disabledCapture =
        (Boolean(policy.model_gateway_body_capture) && !p.model_gateway_body_capture) ||
        (Boolean(policy.eval_body_capture) && !p.eval_body_capture) ||
        (Boolean(policy.model_gateway_pii_audit_records) && !p.model_gateway_pii_audit_records) ||
        (Boolean(policy.model_gateway_upstream_error_echo) && !p.model_gateway_upstream_error_echo);
      if (disabledCapture) {
        if (tenantId) {
          queryClient.removeQueries({ queryKey: llmUsageKeys.all(tenantId) });
        }
        queryClient.removeQueries({ queryKey: llmUsageKeys.all(tenant) });
      }
      await queryClient.invalidateQueries({
        predicate: (q) =>
          q.queryKey[0] === meKeys.all[0] &&
          q.queryKey[2] === "model-keys" &&
          q.queryKey[3] === tenant,
      });
      onClose();
    },
    toastError: false,
  });

  useEffect(() => {
    onDirtyChange?.(dirty, save.isPending);
  }, [dirty, save.isPending, onDirtyChange]);

  const highlight = (section: GatewaySettingsSection) =>
    focusSection === section
      ? "rounded-lg border border-primary/50 bg-primary/5 p-4"
      : "rounded-lg border p-4";

  const errorOverride = (() => {
    if (!isApiError(error, "INVALID_STATE")) return undefined;
    const field = typeof error.details.field === "string" ? error.details.field : undefined;
    const labelKey = field ? D129_FIELD_LABEL_KEYS[field] : undefined;
    if (!labelKey) return undefined;
    return t("gatewaySwitches:d129.platformLockedFieldError", {
      field: t(labelKey as never),
    });
  })();

  const hasNonDefaultRuntimeAdvanced =
    Boolean(policy.record_backend_cost) ||
    (instanceGatewayOn &&
      ((policy.model_gateway_restart_changes !== undefined &&
        policy.model_gateway_restart_changes !== MODEL_RESTART_CHANGES_DEFAULT) ||
        (policy.continuation_model_mismatch !== undefined &&
          policy.continuation_model_mismatch !== CONTINUATION_MISMATCH_DEFAULT)));

  const d129Items = [
    {
      id: "gw-set-d129-body",
      field: "model_gateway_body_capture",
      allowed: platD129?.allow_body_capture ?? false,
      label: t("gatewaySwitches:d129.bodyCapture"),
      help: t("gatewaySwitches:d129.bodyCaptureHelp", {
        days: platD129?.body_capture_retention_days ?? 7,
        bytes: platD129?.body_capture_max_bytes ?? 16384,
      }),
    },
    {
      id: "gw-set-d129-eval-body",
      field: "eval_body_capture",
      allowed: platD129?.allow_body_capture ?? false,
      label: t("gatewaySwitches:d129.evalBodyCapture"),
      help: t("gatewaySwitches:d129.evalBodyCaptureHelp", {
        days: platD129?.body_capture_retention_days ?? 7,
        bytes: platD129?.body_capture_max_bytes ?? 16384,
      }),
    },
    {
      id: "gw-set-d129-pii-audit",
      field: "model_gateway_pii_audit_records",
      allowed: platD129?.allow_pii_audit_records ?? false,
      label: t("gatewaySwitches:d129.piiAuditRecords"),
      help: t("gatewaySwitches:d129.piiAuditRecordsHelp"),
    },
    {
      id: "gw-set-d129-error-echo",
      field: "model_gateway_upstream_error_echo",
      allowed: platD129?.allow_upstream_error_echo ?? false,
      label: t("gatewaySwitches:d129.upstreamErrorEcho"),
      help: t("gatewaySwitches:d129.upstreamErrorEchoHelp"),
    },
    {
      id: "gw-set-d129-sys-prompt",
      field: "model_gateway_policy_system_prompt",
      allowed: platD129?.allow_policy_system_prompt ?? false,
      label: t("gatewaySwitches:d129.policySystemPrompt"),
      help: t("gatewaySwitches:d129.policySystemPromptHelp"),
    },
    {
      id: "gw-set-d129-regex",
      field: "model_gateway_policy_regex",
      allowed: platD129?.allow_policy_regex ?? false,
      label: t("gatewaySwitches:d129.policyRegex"),
      help: t("gatewaySwitches:d129.policyRegexHelp"),
    },
    {
      id: "gw-set-d129-provider-plugins",
      field: "model_gateway_provider_plugins",
      allowed: platD129?.allow_provider_plugins ?? false,
      label: t("gatewaySwitches:d129.providerPlugins"),
      help: t("gatewaySwitches:d129.providerPluginsHelp"),
    },
    {
      id: "gw-set-d129-subscription-providers",
      field: "model_gateway_subscription_providers",
      allowed: platD129?.allow_subscription_providers ?? false,
      label: t("gatewaySwitches:d129.subscriptionProviders"),
      help: t("gatewaySwitches:d129.subscriptionProvidersHelp"),
    },
  ] as const;

  const isPlatformLocked = (item: (typeof d129Items)[number]) =>
    !item.allowed && !policy[item.field] && !p[item.field];

  const unlockedD129Items = d129Items.filter((item) => !isPlatformLocked(item));
  const lockedD129Items = d129Items.filter((item) => isPlatformLocked(item));

  const maxTTLField = (
    <Field data-invalid={showMaxTTLError || undefined}>
      <FieldLabel htmlFor="gw-set-max-ttl">
        {t("settings:security.modelVirtualKeyMaxTTL")}
      </FieldLabel>
      <Input
        id="gw-set-max-ttl"
        inputMode="numeric"
        className="w-32 tabular-nums"
        value={maxTTL}
        aria-invalid={showMaxTTLError || undefined}
        onChange={(e) => setMaxTTL(e.target.value.trim())}
        onBlur={() => setMaxTTLTouched(true)}
      />
      {showMaxTTLError ? (
        <FieldError>{t("settings:security.modelVirtualKeyMaxTTLInvalid")}</FieldError>
      ) : null}
    </Field>
  );

  return (
    <>
      <SheetHeader className="border-b">
        <SheetTitle>{t("modelGateway:gatewaySettings.title")}</SheetTitle>
      </SheetHeader>

      <div className="flex flex-1 flex-col gap-5 overflow-y-auto p-6">
        {directProviders ? (
          <Alert variant="destructive">
            <AlertTitle>{t("settings:security.directBlockedTitle")}</AlertTitle>
            <AlertDescription className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span>
                {t("settings:security.directBlocked", {
                  count: directProviders.length,
                  providers: directProviderNames.join(", "),
                })}
              </span>
              {onOpenLegacy ? (
                <Button
                  type="button"
                  variant="link"
                  size="sm"
                  className="h-auto p-0 font-medium underline underline-offset-4"
                  onClick={onOpenLegacy}
                >
                  {t("settings:security.goToLegacyProviders")}
                </Button>
              ) : null}
            </AlertDescription>
          </Alert>
        ) : error ? (
          <ErrorAlert error={error} message={errorOverride} />
        ) : null}

        <section
          ref={setSectionRef("runtime")}
          aria-labelledby="gw-section-runtime"
          className={highlight("runtime")}
        >
          <h3 id="gw-section-runtime" className="mb-3 text-sm font-medium text-foreground">
            {t("modelGateway:gatewaySettings.sections.runtime")}
          </h3>
          <FieldGroup>
            <Field orientation="horizontal">
              <Switch
                id="gw-set-instance-gw"
                checked={instanceGatewayOn}
                onCheckedChange={(c) => setP({ ...p, instance_model_gateway: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="gw-set-instance-gw">
                  {t("settings:security.instanceModelGateway")}
                </FieldLabel>
                <HelpTip content={t("settings:security.instanceModelGatewayHelp")} />
              </div>
            </Field>
            {instanceGatewayOn ? (
              <Field>
                <div className="flex items-center gap-1.5">
                  <FieldLabel>{t("settings:runtimeSwitches.unroutedKeys")}</FieldLabel>
                  <HelpTip content={t("settings:runtimeSwitches.unroutedKeysHelp")} />
                </div>
                <OptionSelect
                  label={t("settings:runtimeSwitches.unroutedKeys")}
                  value={p.model_gateway_unrouted_keys ?? "allow_member_keys"}
                  options={[
                    {
                      value: "allow_member_keys",
                      label: t("settings:runtimeSwitches.unroutedAllow"),
                    },
                    { value: "block_all", label: t("settings:runtimeSwitches.unroutedBlock") },
                  ]}
                  onChange={(x) => {
                    if (x === "allow_member_keys" || x === "block_all") {
                      setP({ ...p, model_gateway_unrouted_keys: x });
                    }
                  }}
                />
              </Field>
            ) : null}
            <AdvancedSection
              title={t("modelGateway:gatewaySettings.runtimeAdvancedTitle")}
              defaultOpen={focusSection === "runtime" || hasNonDefaultRuntimeAdvanced}
              testId="gateway-runtime-advanced"
            >
              {instanceGatewayOn ? (
                <>
                  <ModelRestartChangesField
                    value={p.model_gateway_restart_changes ?? MODEL_RESTART_CHANGES_DEFAULT}
                    onChange={(v) => setP({ ...p, model_gateway_restart_changes: v })}
                  />
                  <ContinuationMismatchField
                    value={p.continuation_model_mismatch ?? CONTINUATION_MISMATCH_DEFAULT}
                    onChange={(v) => setP({ ...p, continuation_model_mismatch: v })}
                  />
                </>
              ) : null}
              <Field orientation="horizontal">
                <Switch
                  id="gw-set-backend-cost"
                  checked={p.record_backend_cost ?? false}
                  onCheckedChange={(c) => setP({ ...p, record_backend_cost: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="gw-set-backend-cost">
                    {t("gatewaySwitches:backendCost.label")}
                  </FieldLabel>
                  <HelpTip content={t("gatewaySwitches:backendCost.help")} />
                </div>
              </Field>
            </AdvancedSection>
          </FieldGroup>
        </section>

        {!instanceGatewayOn ? (
          <section
            ref={setSectionRef("compat")}
            aria-labelledby="gw-section-compat"
            className={highlight("compat")}
          >
            <h3 id="gw-section-compat" className="mb-3 text-sm font-medium text-foreground">
              {t("modelGateway:gatewaySettings.sections.compat")}
            </h3>
            <FieldGroup>
              <Field orientation="horizontal">
                <Switch
                  id="gw-set-allow-direct-model-keys"
                  checked={p.allow_direct_model_keys ?? true}
                  onCheckedChange={(c) => setP({ ...p, allow_direct_model_keys: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="gw-set-allow-direct-model-keys">
                    {t("settings:security.directModelKeys")}
                  </FieldLabel>
                  <HelpTip content={t("settings:security.directModelKeysHelp")} />
                </div>
              </Field>
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="text-muted-foreground">
                  {t("modelGateway:gatewaySettings.legacyHint")}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={save.isPending}
                  onClick={() => (onOpenLegacy ? onOpenLegacy() : (onRequestClose ?? onClose)())}
                >
                  {t("modelGateway:gatewaySettings.openLegacy")}
                </Button>
              </div>
            </FieldGroup>
          </section>
        ) : null}

        <section
          ref={setSectionRef("keys")}
          aria-labelledby="gw-section-keys"
          className={highlight("keys")}
        >
          <h3 id="gw-section-keys" className="mb-3 text-sm font-medium text-foreground">
            {t("modelGateway:gatewaySettings.sections.keys")}
          </h3>
          <FieldGroup>
            <Field orientation="horizontal">
              <Switch
                id="gw-set-virtual-keys"
                checked={p.allow_model_virtual_keys ?? false}
                onCheckedChange={(c) => setP({ ...p, allow_model_virtual_keys: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="gw-set-virtual-keys">
                  {t("settings:security.modelVirtualKeys")}
                </FieldLabel>
                <HelpTip content={t("settings:security.modelVirtualKeysHelp")} />
              </div>
            </Field>
            {p.allow_model_virtual_keys ? (
              <>
                <Alert data-testid="model-virtual-keys-relay-warning">
                  <AlertDescription className="text-xs">
                    {t("settings:security.modelVirtualKeysLocalRelayWarning")}
                  </AlertDescription>
                </Alert>
                <ModelKeySwitchesFields
                  value={keySwitches}
                  onChange={setKeySwitches}
                  maxTTLField={maxTTLField}
                  hideLegend
                />
              </>
            ) : null}
          </FieldGroup>
        </section>

        <section
          ref={setSectionRef("protection")}
          aria-labelledby="gw-section-protection"
          className={highlight("protection")}
        >
          <h3 id="gw-section-protection" className="mb-3 text-sm font-medium text-foreground">
            {t("modelGateway:gatewaySettings.sections.protection")}
          </h3>
          <FieldGroup>
            <Field orientation="horizontal">
              <Switch
                id="gw-set-content-routing"
                checked={p.model_gateway_content_routing ?? false}
                onCheckedChange={(c) => setP({ ...p, model_gateway_content_routing: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="gw-set-content-routing">
                  {t("gatewaySwitches:contentRouting.label")}
                </FieldLabel>
                <HelpTip content={t("gatewaySwitches:contentRouting.help")} />
              </div>
            </Field>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <Field orientation="horizontal" className="flex-1">
                <Switch
                  id="gw-set-pii-masking"
                  checked={p.model_gateway_pii_masking ?? false}
                  onCheckedChange={(c) => setP({ ...p, model_gateway_pii_masking: c })}
                />
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="gw-set-pii-masking">
                    {t("gatewaySwitches:piiMasking.label")}
                  </FieldLabel>
                  <HelpTip content={t("gatewaySwitches:piiMasking.help")} />
                </div>
              </Field>
              {onOpenPii ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="text-xs text-muted-foreground"
                  disabled={save.isPending}
                  onClick={() => {
                    if (dirty) {
                      setConfirmLeavePii(true);
                      return;
                    }
                    onOpenPii();
                  }}
                >
                  {t("modelGateway:gatewaySettings.piiManage")}
                </Button>
              ) : null}
            </div>
            <Field orientation="horizontal">
              <Switch
                id="gw-set-loop-guard"
                checked={p.model_gateway_loop_guard ?? false}
                onCheckedChange={(c) => setP({ ...p, model_gateway_loop_guard: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="gw-set-loop-guard">
                  {t("gatewaySwitches:loopGuard.label")}
                </FieldLabel>
                <HelpTip content={t("gatewaySwitches:loopGuard.help")} />
              </div>
            </Field>
            <Field orientation="horizontal">
              <Switch
                id="gw-set-stream-cont"
                checked={p.model_gateway_stream_continuation ?? false}
                onCheckedChange={(c) => setP({ ...p, model_gateway_stream_continuation: c })}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="gw-set-stream-cont">
                  {t("gatewaySwitches:streamContinuation.label")}
                </FieldLabel>
                <HelpTip content={t("gatewaySwitches:streamContinuation.help")} />
              </div>
            </Field>
          </FieldGroup>
        </section>

        <section
          ref={setSectionRef("d129")}
          aria-labelledby="gw-section-d129"
          className={highlight("d129")}
        >
          <h3 id="gw-section-d129" className="mb-3 text-sm font-medium text-foreground">
            {t("modelGateway:gatewaySettings.sections.d129")}
          </h3>
          <FieldGroup>
            {unlockedD129Items.map((item) => {
              const checked = Boolean(p[item.field]);
              const locked = !item.allowed && !checked;
              return (
                <Field key={item.field} orientation="horizontal">
                  <Switch
                    id={item.id}
                    checked={checked}
                    disabled={locked}
                    onCheckedChange={(c) => setP({ ...p, [item.field]: c })}
                  />
                  <div className="flex flex-wrap items-center gap-1.5">
                    <FieldLabel htmlFor={item.id}>{item.label}</FieldLabel>
                    {!item.allowed ? (
                      <Badge variant="outline" className="text-xs font-normal">
                        {t("gatewaySwitches:d129.platformLocked")}
                      </Badge>
                    ) : null}
                    <HelpTip content={item.help} />
                  </div>
                </Field>
              );
            })}
            {Boolean(policy.model_gateway_subscription_providers) &&
            !p.model_gateway_subscription_providers ? (
              <Alert variant="destructive" data-testid="tenant-disable-subscription-warning">
                <AlertDescription className="text-xs">
                  {t("gatewaySwitches:d129.disableSubscriptionProvidersWarning")}
                </AlertDescription>
              </Alert>
            ) : null}
            {showSubscriptionApprovals ? (
              <SubscriptionApprovalsSection
                tenant={tenant}
                approvals={approvals}
                disabled={save.isPending}
                onAdd={handleAddApproval}
                onRevoke={handleRevokeApproval}
              />
            ) : null}
            {lockedD129Items.length > 0 ? (
              <AdvancedSection
                title={t("modelGateway:gatewaySettings.lockedGovernanceTitle", {
                  count: lockedD129Items.length,
                })}
                description={t("modelGateway:gatewaySettings.lockedGovernanceDescription")}
                borderless={unlockedD129Items.length === 0}
                testId="d129-locked-section"
              >
                <FieldGroup>
                  {lockedD129Items.map((item) => (
                    <Field key={item.field} orientation="horizontal">
                      <Switch id={item.id} checked={false} disabled />
                      <div className="flex flex-wrap items-center gap-1.5">
                        <FieldLabel htmlFor={item.id} className="text-muted-foreground">
                          {item.label}
                        </FieldLabel>
                        <HelpTip content={item.help} />
                      </div>
                    </Field>
                  ))}
                </FieldGroup>
              </AdvancedSection>
            ) : null}
          </FieldGroup>
        </section>
      </div>

      <SheetFooter className="flex-row justify-end gap-2 border-t">
        <Button
          type="button"
          variant="outline"
          onClick={onRequestClose ?? onClose}
          disabled={save.isPending}
        >
          {t("common:actions.cancel")}
        </Button>
        <Button
          type="button"
          disabled={
            !dirty ||
            (Boolean(p.allow_model_virtual_keys) &&
              (!maxTTLValid || !memberLimitValid(keySwitches))) ||
            save.isPending
          }
          onClick={async () => {
            setError(null);
            try {
              await save.mutateAsync();
            } catch (err) {
              setError(err);
            }
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </SheetFooter>
      {onOpenPii ? (
        <ConfirmDialog
          open={confirmLeavePii}
          onOpenChange={setConfirmLeavePii}
          title={t("modelGateway:gatewaySettings.discardForPiiTitle")}
          description={t("modelGateway:gatewaySettings.discardForPiiDescription")}
          confirmLabel={t("modelGateway:gatewaySettings.discardForPiiConfirm")}
          destructive
          inline
          onConfirm={async () => {
            setConfirmLeavePii(false);
            onOpenPii();
          }}
        />
      ) : null}
    </>
  );
}

const SubscriptionApprovalsSection = memo(function SubscriptionApprovalsSection({
  tenant,
  approvals,
  disabled,
  onAdd,
  onRevoke,
}: {
  tenant: string;
  approvals: readonly SubscriptionApproval[];
  disabled: boolean;
  onAdd: (spec: string, integrity: string) => void;
  onRevoke: (targetKey: string) => void;
}) {
  const { t } = useTranslation(["gatewaySwitches"]);
  return (
    <div
      className="mt-1 rounded-md border bg-muted/20 p-3"
      data-testid="subscription-plugin-approvals"
    >
      <div className="mb-2 flex flex-wrap items-center gap-1.5">
        <span className="text-xs font-medium">
          {t("gatewaySwitches:d129.subscriptionApprovalsTitle")}
        </span>
        <HelpTip content={t("gatewaySwitches:d129.subscriptionApprovalsHelp")} />
      </div>
      <SubscriptionApprovalsList approvals={approvals} disabled={disabled} onRevoke={onRevoke} />
      <SubscriptionApprovalDraftForm tenant={tenant} disabled={disabled} onAdd={onAdd} />
    </div>
  );
});

const SubscriptionApprovalsList = memo(function SubscriptionApprovalsList({
  approvals,
  disabled,
  onRevoke,
}: {
  approvals: readonly SubscriptionApproval[];
  disabled: boolean;
  onRevoke: (targetKey: string) => void;
}) {
  const { t } = useTranslation(["gatewaySwitches"]);
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLUListElement>({
      totalCount: approvals.length,
      estimatedRowHeight: APPROVALS_ROW_HEIGHT,
      defaultViewportHeight: APPROVALS_VIEWPORT_HEIGHT,
      threshold: APPROVALS_VIRTUAL_THRESHOLD,
      overscan: APPROVALS_OVERSCAN,
      resetKey: approvals,
      hasHeader: false,
    });

  if (approvals.length === 0) {
    return (
      <p className="mb-2 text-xs text-muted-foreground">
        {t("gatewaySwitches:d129.subscriptionApprovalsEmpty")}
      </p>
    );
  }

  const startOffset = virtualWindow?.startIndex ?? 0;
  const visibleApprovals = virtualWindow
    ? approvals.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : approvals;

  return (
    <ul
      ref={scrollerRef}
      className={
        isVirtualized ? "mb-3 flex max-h-72 flex-col overflow-y-auto" : "mb-3 flex flex-col gap-1.5"
      }
      data-testid="subscription-approvals-list"
    >
      {virtualWindow && virtualWindow.topSpacer > 0 ? (
        <li
          aria-hidden="true"
          data-slot="list-spacer"
          className="shrink-0"
          style={{ height: virtualWindow.topSpacer }}
        />
      ) : null}
      {visibleApprovals.map((entry, idx) => {
        const key = approvalKey(entry);
        return (
          <li
            key={key}
            ref={isVirtualized ? measureRow : undefined}
            data-virtual-index={isVirtualized ? startOffset + idx : undefined}
            className={isVirtualized ? "pb-1.5" : undefined}
          >
            <div className="flex items-center justify-between gap-2 rounded border bg-background px-2.5 py-1.5 text-xs">
              <div className="min-w-0">
                <div className="truncate font-mono font-medium">{entry.spec}</div>
                <div className="truncate font-mono text-xs text-muted-foreground">
                  {entry.integrity}
                </div>
              </div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={disabled}
                onClick={() => onRevoke(key)}
              >
                {t("gatewaySwitches:d129.subscriptionApprovalsRevoke")}
              </Button>
            </div>
          </li>
        );
      })}
      {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
        <li
          aria-hidden="true"
          data-slot="list-spacer"
          className="shrink-0"
          style={{ height: virtualWindow.bottomSpacer }}
        />
      ) : null}
    </ul>
  );
});

const SubscriptionApprovalDraftForm = memo(function SubscriptionApprovalDraftForm({
  tenant,
  disabled,
  onAdd,
}: {
  tenant: string;
  disabled: boolean;
  onAdd: (spec: string, integrity: string) => void;
}) {
  const { t } = useTranslation(["gatewaySwitches"]);
  const [approvalSpec, setApprovalSpec] = useState("");
  const [approvalIntegrity, setApprovalIntegrity] = useState("");
  const [approvalTosAck, setApprovalTosAck] = useState(false);
  const [approvalDraftError, setApprovalDraftError] = useState(false);

  const installedPluginsQuery = useQuery({
    ...providerPluginsQuery(tenant),
    retry: false,
  });
  const installedPluginOptions = (installedPluginsQuery.data?.items ?? [])
    .filter(
      (item) =>
        Boolean(item.spec) &&
        item.status !== "disabled" &&
        (item.auth_methods.length === 0 || item.auth_methods.some((m) => m.type === "oauth")),
    )
    .map((item) => {
      const pinnedSpec =
        item.package_name && item.resolved_version
          ? `${item.package_name}@${item.resolved_version}`
          : item.spec;
      return {
        value: item.id,
        label: item.display_name ? `${item.display_name} (${pinnedSpec})` : pinnedSpec,
        spec: pinnedSpec,
        integrity: SRI_INTEGRITY_RE.test(item.package_digest) ? item.package_digest : "",
      };
    });
  const installedPluginById = new Map(installedPluginOptions.map((item) => [item.value, item]));

  return (
    <div className="flex flex-col gap-2 border-t pt-2.5">
      {installedPluginOptions.length > 0 ? (
        <Field>
          <FieldLabel>{t("gatewaySwitches:d129.subscriptionApprovalsPrefillLabel")}</FieldLabel>
          <OptionSelect
            label={t("gatewaySwitches:d129.subscriptionApprovalsPrefillLabel")}
            value={undefined}
            placeholder={t("gatewaySwitches:d129.subscriptionApprovalsPrefillPlaceholder")}
            options={installedPluginOptions.map((item) => ({
              value: item.value,
              label: item.label,
            }))}
            onChange={(pluginId) => {
              const found = installedPluginById.get(pluginId);
              if (!found) return;
              setApprovalSpec(found.spec);
              if (found.integrity) {
                setApprovalIntegrity(found.integrity);
              }
              setApprovalDraftError(false);
            }}
          />
        </Field>
      ) : null}
      <Field>
        <FieldLabel htmlFor="gw-sub-approval-spec">
          {t("gatewaySwitches:d129.subscriptionApprovalsSpecLabel")}
        </FieldLabel>
        <Input
          id="gw-sub-approval-spec"
          value={approvalSpec}
          placeholder={t("gatewaySwitches:d129.subscriptionApprovalsSpecPlaceholder")}
          className="font-mono text-xs"
          onChange={(e) => {
            setApprovalSpec(e.target.value);
            setApprovalDraftError(false);
          }}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="gw-sub-approval-integrity">
          {t("gatewaySwitches:d129.subscriptionApprovalsIntegrityLabel")}
        </FieldLabel>
        <Input
          id="gw-sub-approval-integrity"
          value={approvalIntegrity}
          placeholder={t("gatewaySwitches:d129.subscriptionApprovalsIntegrityPlaceholder")}
          className="font-mono text-xs"
          onChange={(e) => {
            setApprovalIntegrity(e.target.value);
            setApprovalDraftError(false);
          }}
        />
      </Field>
      <Field orientation="horizontal">
        <Checkbox
          id="gw-sub-approval-tos"
          checked={approvalTosAck}
          onCheckedChange={(checked) => {
            setApprovalTosAck(Boolean(checked));
            setApprovalDraftError(false);
          }}
        />
        <FieldLabel htmlFor="gw-sub-approval-tos" className="text-xs font-normal">
          {t("gatewaySwitches:d129.subscriptionApprovalsTosAck")}
        </FieldLabel>
      </Field>
      {approvalDraftError ? (
        <FieldError>{t("gatewaySwitches:d129.subscriptionApprovalsInvalid")}</FieldError>
      ) : null}
      <div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={disabled}
          onClick={() => {
            const spec = approvalSpec.trim();
            const integrity = approvalIntegrity.trim();
            const sriValid = SRI_INTEGRITY_RE.test(integrity);
            const hasPinnedVersion =
              spec.length > 0 &&
              !spec.includes("*") &&
              spec.lastIndexOf("@") > 0 &&
              spec.lastIndexOf("@") < spec.length - 1;
            if (!hasPinnedVersion || !sriValid || !approvalTosAck) {
              setApprovalDraftError(true);
              return;
            }
            onAdd(spec, integrity);
            setApprovalSpec("");
            setApprovalIntegrity("");
            setApprovalTosAck(false);
            setApprovalDraftError(false);
          }}
        >
          {t("gatewaySwitches:d129.subscriptionApprovalsAdd")}
        </Button>
      </div>
    </div>
  );
});
