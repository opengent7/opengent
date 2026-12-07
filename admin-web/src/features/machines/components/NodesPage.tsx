import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { targetsQuery, useAllNodes } from "~/features/machines/api";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { isReadOnlyPool } from "~/features/machines/pool";

type NodesPageProps = { tenant: string };

export function NodesPage({ tenant }: NodesPageProps) {
  const { t } = useTranslation(["machines", "nav"]);
  const targets = useQuery(targetsQuery(tenant));
  // 资源池机器在租户视角只读且不暴露节点，从节点页排除。
  const all = useAllNodes(
    tenant,
    targets.data?.items.filter((x) => !isReadOnlyPool(x, tenant)),
  );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.nodes")} />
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
