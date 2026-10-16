import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { targetsQuery, useAllNodes } from "~/features/machines/api";
import { NodesTable } from "~/features/machines/components/NodesTable";

type NodesPageProps = { tenant: string };

/** 全部机器的节点。 */
export function NodesPage({ tenant }: NodesPageProps) {
  const { t } = useTranslation(["machines", "nav"]);
  const targets = useQuery(targetsQuery(tenant));
  const all = useAllNodes(tenant, targets.data?.items);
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
