import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { InfoIcon, PlusIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  type CreatedModelVirtualKey,
  type ModelVirtualKey,
  modelKeyKeys,
  myModelKeysQuery,
} from "~/features/model-keys/api";
import {
  buildCreateModelKeyBody,
  CreateModelKeyDialog,
} from "~/features/model-keys/components/CreateModelKeyDialog";
import {
  buildUpdateModelKeyBody,
  EditModelKeyDialog,
} from "~/features/model-keys/components/EditModelKeyDialog";
import { GatewayConnectPanel } from "~/features/model-keys/components/GatewayConnectPanel";
import { ModelKeyOnceDialog } from "~/features/model-keys/components/ModelKeyOnceDialog";
import { ModelKeysTable } from "~/features/model-keys/components/ModelKeysTable";
import { useMe } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";

type MyModelKeysPageProps = { tenant?: string; cursor?: string };

export function MyModelKeysPage({ tenant: tenantParam, cursor }: MyModelKeysPageProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const me = useMe();
  const queryClient = useQueryClient();
  const tenants = me.tenants.filter((m) => m.status === "active");
  const navigate = useNavigate();
  const tenant =
    tenants.find((m) => m.slug === tenantParam)?.slug ??
    tenants.find((m) => m.id === me.last_tenant_id)?.slug ??
    tenants[0]?.slug;
  const setSearch = (s: { tenant?: string; cursor?: string }) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, ...s }), replace: true });
  const setCursor = (c: string | undefined) => setSearch({ cursor: c });
  const query = useQuery({
    ...myModelKeysQuery(me.user.id, tenant ?? "", cursor),
    enabled: tenant !== undefined,
  });
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "my_model_keys", userId: me.user.id, tenant },
  );
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<ModelVirtualKey | null>(null);
  const [rotating, setRotating] = useState<ModelVirtualKey | null>(null);
  const [revoking, setRevoking] = useState<ModelVirtualKey | null>(null);
  const [issued, setIssued] = useState<CreatedModelVirtualKey | null>(null);
  const invalidate = tenant
    ? [modelKeyKeys.mineAll(me.user.id, tenant), modelKeyKeys.tenantAll(tenant)]
    : [];
  const headers = { "X-OpenGent-Tenant": tenant ?? "" };
  const revoke = useApiMutation({
    mutationFn: (key: string) => api.modelVirtualKeys.revokeMyModelKey({ path: { key }, headers }),
    invalidate,
    success: t("modelKeys:revoked"),
  });
  const rotate = useApiMutation({
    mutationFn: (key: string) =>
      api.modelVirtualKeys.rotateMyModelKey({ path: { key }, headers, body: {} }),
    invalidate,
    onSuccess: (result) => setIssued(result),
  });
  const policy = query.data?.policy;
  const canIssue = Boolean(policy?.enabled && policy.gateway_available);

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("modelKeys:title")}
        actions={
          <Button disabled={!canIssue} onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("modelKeys:create")}
          </Button>
        }
      />
      {tenants.length > 1 ? (
        <Field className="max-w-xs">
          <FieldLabel>{t("modelKeys:fields.tenant")}</FieldLabel>
          <OptionSelect
            label={t("modelKeys:fields.tenant")}
            value={tenant}
            options={tenants.map((m) => ({ value: m.slug, label: m.name }))}
            onChange={(v) => setSearch({ tenant: v, cursor: undefined })}
          />
        </Field>
      ) : null}
      {policy && !policy.gateway_available ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("modelKeys:unavailable.title")}</AlertTitle>
          <AlertDescription>{t("modelKeys:unavailable.gateway")}</AlertDescription>
        </Alert>
      ) : policy && !policy.enabled ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("modelKeys:unavailable.title")}</AlertTitle>
          <AlertDescription>{t("modelKeys:unavailable.policy")}</AlertDescription>
        </Alert>
      ) : null}
      <GatewayConnectPanel endpoints={policy?.endpoints} defaultOpen={false} />
      {policy && policy.enabled && policy.gateway_available ? (
        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          {policy.issuers ? (
            <Badge variant="outline">
              {t(`modelKeys:policySummary.issuers.${policy.issuers}`)}
            </Badge>
          ) : null}
          {policy.member_limit !== undefined ? (
            <Badge variant="outline">
              {t("modelKeys:policySummary.memberLimit", { limit: policy.member_limit })}
            </Badge>
          ) : null}
          <Badge variant="outline">
            {t("modelKeys:policySummary.defaultTtl", {
              days: policy.default_ttl_days,
              max: policy.max_ttl_days,
            })}
          </Badge>
        </div>
      ) : null}
      <ModelKeysTable
        accountTenant={tenant}
        data={tenant ? query.data?.items : []}
        isPending={tenant !== undefined && query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        pagination={pagination}
        onEdit={setEditing}
        onRotate={setRotating}
        onRevoke={setRevoking}
        empty={
          tenant === undefined
            ? {
                title: t("modelKeys:noTenantTitle"),
                description: t("modelKeys:noTenantDescription"),
              }
            : {
                title: t("modelKeys:empty.title"),
                description: t("modelKeys:empty.description"),
                action: canIssue ? (
                  <Button onClick={() => setCreating(true)}>{t("modelKeys:create")}</Button>
                ) : undefined,
              }
        }
      />
      {creating && tenant && policy ? (
        <CreateModelKeyDialog
          tenant={tenant}
          maxTTLDays={policy.max_ttl_days}
          defaultTTLDays={policy.default_ttl_days}
          onClose={() => setCreating(false)}
          onCreate={async (input) => {
            const result = await api.modelVirtualKeys.createMyModelKey({
              headers,
              body: buildCreateModelKeyBody(input),
            });
            for (const queryKey of invalidate) {
              void queryClient.invalidateQueries({ queryKey });
            }
            return result;
          }}
        />
      ) : null}
      {editing && tenant ? (
        <EditModelKeyDialog
          tenant={tenant}
          modelKey={editing}
          allowInstancePicker
          onClose={() => setEditing(null)}
          onSave={async (input) => {
            await api.modelVirtualKeys.updateMyModelKey({
              path: { key: editing.id },
              headers,
              body: buildUpdateModelKeyBody(input, true),
            });
            for (const queryKey of invalidate) {
              void queryClient.invalidateQueries({ queryKey });
            }
          }}
        />
      ) : null}
      {issued ? (
        <ModelKeyOnceDialog
          token={issued.token}
          endpoints={issued.endpoints}
          onClose={() => setIssued(null)}
        />
      ) : null}
      <ConfirmDialog
        open={rotating !== null}
        onOpenChange={(open) => !open && setRotating(null)}
        title={t("modelKeys:rotate.title")}
        description={t("modelKeys:rotate.description", {
          name: rotating?.name || `ogvk.…${rotating?.last4 ?? ""}`,
        })}
        confirmLabel={t("modelKeys:rotate.action")}
        onConfirm={async () => {
          if (rotating) await rotate.mutateAsync(rotating.id);
        }}
      />
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(open) => !open && setRevoking(null)}
        title={t("modelKeys:revoke.title")}
        description={t("modelKeys:revoke.description", {
          name: revoking?.name || `ogvk.…${revoking?.last4 ?? ""}`,
        })}
        confirmLabel={t("modelKeys:revoke.action")}
        destructive
        onConfirm={async () => {
          if (revoking) await revoke.mutateAsync(revoking.id);
        }}
      />
    </div>
  );
}
