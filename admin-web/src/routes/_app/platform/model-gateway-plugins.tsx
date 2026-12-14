import { createFileRoute, redirect } from "@tanstack/react-router";

export const Route = createFileRoute("/_app/platform/model-gateway-plugins")({
  beforeLoad: () => {
    throw redirect({
      to: "/platform/settings",
      search: { tab: "gateway" },
      hash: "model-gateway-plugins",
      replace: true,
    });
  },
});
