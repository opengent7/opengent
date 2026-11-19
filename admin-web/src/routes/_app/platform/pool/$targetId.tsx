import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { POOL_TENANT } from "~/features/machines/api";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import { TARGET_TABS } from "~/features/machines/search";

/** 资源池机器详情：超级管理员以保留系统租户 platform-pool 管理节点、设置与删除（需求文档 §6.8.7）。 */
export const Route = createFileRoute("/_app/platform/pool/$targetId")({
  validateSearch: z.object({ tab: z.enum(TARGET_TABS).catch("nodes").default("nodes") }),
  search: { middlewares: [stripSearchParams({ tab: "nodes" as const })] },
  component: PoolTargetRoute,
});

function PoolTargetRoute() {
  const { targetId } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <TargetDetailPage
      tenant={POOL_TENANT}
      targetId={targetId}
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
