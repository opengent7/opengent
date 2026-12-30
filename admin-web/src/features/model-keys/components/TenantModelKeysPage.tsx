import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { PlusIcon, RotateCcwIcon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { OptionSelect } from "~/features/config/components/OptionSelect";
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
import { ModelKeyPolicyBanner } from "~/features/model-keys/components/ModelKeyPolicyBanner";
import { ModelKeysTable } from "~/features/model-keys/components/ModelKeysTable";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { useMe } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";

const ALL_PROJECTS = "__all__";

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
  const [openedProjectsTenant, setOpenedProjectsTenant] = useState<string | null>(null);
  const lastRetriedProjectsErrorRef = useRef(0);
  const projectFilterOpened = openedProjectsTenant === tenant;
  const projectsEnabled = projectFilterOpened || Boolean(projectId);
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: projectsEnabled,
  });
  const activateProjects = () => {
    if (!projectsEnabled) {
      lastRetriedProjectsErrorRef.current = 0;
      setOpenedProjectsTenant(tenant);
      return;
    }
    const state = queryClient.getQueryState(tenantProjectsQuery(tenant).queryKey);
    if (
      state?.status === "error" &&
      state.fetchStatus !== "fetching" &&
      state.errorUpdateCount !== lastRetriedProjectsErrorRef.current
    ) {
      lastRetriedProjectsErrorRef.current = state.errorUpdateCount;
      void projects.refetch();
    }
  };
  const loadedProjectOptions = (projects.data ?? []).map((p) => ({ value: p.id, label: p.name }));
  const projectOptions =
    projectId && !loadedProjectOptions.some((o) => o.value === projectId)
      ? [{ value: projectId, label: projectId }, ...loadedProjectOptions]
      : loadedProjectOptions;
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
      <ModelKeyPolicyBanner
        policy={policy}
        policyOffMessage={t("modelKeys:tenantPolicyOff")}
        policyOffAction={
          <GatewaySettingsButton
            tenant={tenant}
            focusSection="keys"
            label={t("modelKeys:openKeySettings")}
            variant="outline"
          />
        }
      />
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
            <div
              className="inline-flex"
              onPointerDownCapture={activateProjects}
              onClickCapture={activateProjects}
              onFocusCapture={activateProjects}
              onKeyDownCapture={(e) => {
                if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown") {
                  activateProjects();
                }
              }}
            >
              <OptionSelect
                label={t("modelKeys:fields.project")}
                value={projectId ?? ALL_PROJECTS}
                className="h-8 min-w-32"
                searchable
                loading={projectsEnabled && projects.isFetching}
                onOpenChange={(open) => {
                  if (open) activateProjects();
                }}
                options={[
                  { value: ALL_PROJECTS, label: t("modelKeys:allProjects") },
                  ...projectOptions,
                ]}
                onChange={(v) =>
                  setSearch({
                    project: !v || v === ALL_PROJECTS ? undefined : v,
                    cursor: undefined,
                  })
                }
              />
            </div>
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
