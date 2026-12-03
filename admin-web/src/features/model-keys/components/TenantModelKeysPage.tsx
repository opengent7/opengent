import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import {
  type ModelVirtualKey,
  modelKeyKeys,
  tenantModelKeysQuery,
} from "~/features/model-keys/api";
import { ModelKeysTable } from "~/features/model-keys/components/ModelKeysTable";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";

type TenantModelKeysPageProps = { tenant: string; projectId?: string; cursor?: string };

/** 本租户的模型 API Key（租户管理员）：按项目筛选、查看成员与服务账号签发的 Key，并可吊销。管理员看不到令牌。 */
export function TenantModelKeysPage({ tenant, projectId, cursor }: TenantModelKeysPageProps) {
  const { t } = useTranslation(["modelKeys", "common"]);
  const navigate = useNavigate();
  const setSearch = (s: { project?: string; cursor?: string }) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, ...s }), replace: true });
  const setCursor = (c: string | undefined) => setSearch({ cursor: c });
  const query = useQuery(tenantModelKeysQuery(tenant, projectId, cursor));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "tenant_model_keys", tenant, projectId },
  );
  const [revoking, setRevoking] = useState<ModelVirtualKey | null>(null);
  const revoke = useApiMutation({
    mutationFn: (key: string) =>
      api.modelVirtualKeys.revoke({ path: { key }, headers: { "X-OpenGent-Tenant": tenant } }),
    invalidate: [modelKeyKeys.tenantAll(tenant)],
    success: t("modelKeys:revoked"),
  });
  const policy = query.data?.policy;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("modelKeys:tenantTitle")}
        description={
          policy && !policy.enabled
            ? `${t("modelKeys:tenantDescription")} ${t("modelKeys:tenantPolicyOff")}`
            : t("modelKeys:tenantDescription")
        }
      />
      <ModelKeysTable
        showMember
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        pagination={pagination}
        onRevoke={setRevoking}
        toolbar={
          <FilterSelect
            label={t("modelKeys:fields.project")}
            allLabel={t("modelKeys:allProjects")}
            value={projectId}
            options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
            onChange={(v) => setSearch({ project: v, cursor: undefined })}
          />
        }
        empty={{
          title: t("modelKeys:empty.tenantTitle"),
          description: t("modelKeys:empty.tenantDescription"),
        }}
      />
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
