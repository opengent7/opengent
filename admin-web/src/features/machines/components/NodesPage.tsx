import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { targetsQuery, useAllNodes } from "~/features/machines/api";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { isReadOnlyPool } from "~/features/machines/pool";

type NodesPageProps = { tenant: string };

/** 全部机器的节点。 */
export function NodesPage({ tenant }: NodesPageProps) {
  const { t } = useTranslation(["machines", "nav"]);
  const targets = useQuery(targetsQuery(tenant));
  // 资源池机器只读，租户看不到它的节点（需求文档 §6.8.7），不列入节点页。
  const all = useAllNodes(
    tenant,
    targets.data?.items.filter((x) => !isReadOnlyPool(x, tenant)),
  );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.nodes")} description={t("nav:descriptions.nodes")} />
      <NodesTable
        tenant={tenant}
        showTarget
        nodes={targets.data ? all.nodes : undefined}
        isPending={targets.isPending || all.isPending}
        error={targets.error ?? all.error}
        onRetry={() => {
          void targets.refetch();
          all.refetch();
        }}
        empty={{
          title: t("machines:emptyNodes.title"),
          description: t("machines:emptyNodes.allDescription"),
        }}
      />
    </div>
  );
}
