import { createFileRoute, Outlet } from "@tanstack/react-router";

/** 平台资源池：机器列表与分配（index）、资源池机器详情（$targetId）。 */
export const Route = createFileRoute("/_app/platform/pool")({
  component: Outlet,
});
