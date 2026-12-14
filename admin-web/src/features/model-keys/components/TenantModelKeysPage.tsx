import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { InfoIcon, PlusIcon, RotateCcwIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import {
  type ModelVirtualKey,
  modelKeyKeys,
  tenantModelKeysQuery,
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
import { ModelKeysTable } from "~/features/model-keys/components/ModelKeysTable";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { useMe } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";

type TenantModelKeysPageProps = {
  tenant: string;
  projectId?: string;
  userId?: string;
  cursor?: string;
};

export function TenantModelKeysPage({
  tenant,
  projectId,
  userId,
  cursor,
}: TenantModelKeysPageProps) {
  const { t } = useTranslation(["modelKeys", "common", "nav"]);
  const me = useMe();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const setSearch = (s: { project?: string; user?: string; cursor?: string }) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, ...s }), replace: true });
  const setCursor = (c: string | undefined) => setSearch({ cursor: c });
  const query = useQuery(tenantModelKeysQuery(tenant, projectId, cursor, userId));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "tenant_model_keys", tenant, projectId, userId },
  );
  const [creatingMine, setCreatingMine] = useState(false);
  const [editing, setEditing] = useState<ModelVirtualKey | null>(null);
  const [revoking, setRevoking] = useState<ModelVirtualKey | null>(null);
  const revoke = useApiMutation({
    mutationFn: (key: string) =>
      api.modelVirtualKeys.revoke({ path: { key }, headers: { "X-OpenGent-Tenant": tenant } }),
    invalidate: [modelKeyKeys.tenantAll(tenant), modelKeyKeys.mineAll(me.user.id, tenant)],
    success: t("modelKeys:revoked"),
  });
  const policy = query.data?.policy;
  const canIssueMine = Boolean(policy?.enabled && policy.gateway_available);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.modelVirtualKeys")}
        description={t("nav:descriptions.modelVirtualKeys")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <GatewaySettingsButton tenant={tenant} focusSection="keys" />
            <Button size="sm" disabled={!canIssueMine} onClick={() => setCreatingMine(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("modelKeys:issueMine")}
            </Button>
          </div>
        }
      />
      <GatewayDisabledNotice tenant={tenant} />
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
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
            <span>{t("modelKeys:tenantPolicyOff")}</span>
            <GatewaySettingsButton
              tenant={tenant}
              focusSection="keys"
              label={t("modelKeys:openKeySettings")}
              variant="outline"
            />
          </AlertDescription>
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
        tenant={tenant}
        showMember
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        pagination={pagination}
        onEdit={setEditing}
        onRevoke={setRevoking}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <FilterSelect
              label={t("modelKeys:fields.project")}
              allLabel={t("modelKeys:allProjects")}
              value={projectId}
              options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
              onChange={(v) => setSearch({ project: v, cursor: undefined })}
            />
            <MemberFilterPicker
              tenant={tenant}
              label={t("modelKeys:fields.member")}
              allLabel={t("modelKeys:allMembers")}
              value={userId}
              onChange={(v) => setSearch({ user: v, cursor: undefined })}
            />
            {projectId || userId ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() =>
                  setSearch({ project: undefined, user: undefined, cursor: undefined })
                }
              >
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          projectId || userId
            ? {
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() =>
                      setSearch({ project: undefined, user: undefined, cursor: undefined })
                    }
                  >
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                title: t("modelKeys:empty.tenantTitle"),
                description: t("modelKeys:empty.tenantDescription"),
                action: canIssueMine ? (
                  <Button size="sm" onClick={() => setCreatingMine(true)}>
                    {t("modelKeys:issueMine")}
                  </Button>
                ) : undefined,
              }
        }
      />
      {creatingMine && policy ? (
        <CreateModelKeyDialog
          tenant={tenant}
          maxTTLDays={policy.max_ttl_days}
          defaultTTLDays={policy.default_ttl_days}
          onClose={() => setCreatingMine(false)}
          onCreate={async (input) => {
            const result = await api.modelVirtualKeys.createMyModelKey({
              headers: { "X-OpenGent-Tenant": tenant },
              body: buildCreateModelKeyBody(input),
            });
            void queryClient.invalidateQueries({ queryKey: modelKeyKeys.tenantAll(tenant) });
            void queryClient.invalidateQueries({
              queryKey: modelKeyKeys.mineAll(me.user.id, tenant),
            });
            return result;
          }}
        />
      ) : null}
      {editing ? (
        <EditModelKeyDialog
          tenant={tenant}
          modelKey={editing}
          scope="tenant"
          onClose={() => setEditing(null)}
          onSave={async (input) => {
            await api.modelVirtualKeys.update({
              path: { key: editing.id },
              headers: { "X-OpenGent-Tenant": tenant },
              body: buildUpdateModelKeyBody(input, false),
            });
            void queryClient.invalidateQueries({ queryKey: modelKeyKeys.tenantAll(tenant) });
            void queryClient.invalidateQueries({
              queryKey: modelKeyKeys.mineAll(me.user.id, tenant),
            });
          }}
        />
      ) : null}
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(open) => !open && setRevoking(null)}
        title={t("modelKeys:revoke.title")}
        description={t("modelKeys:revoke.adminDescription", {
          name: revoking?.name || `ogvk.…${revoking?.last4 ?? ""}`,
          member: revoking?.user_email || revoking?.user_id || "",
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
