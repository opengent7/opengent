import { createFileRoute, Outlet } from "@tanstack/react-router";

/** 实例列表只给租户管理员；实例详情项目管理员也能打开（从项目详情进入），可见性由后端判定。 */
export const Route = createFileRoute("/_app/t/$tenantSlug/instances")({
  component: Outlet,
});
