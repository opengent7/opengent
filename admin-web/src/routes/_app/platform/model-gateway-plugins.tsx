import { createFileRoute } from "@tanstack/react-router";

import { ModelGatewayPluginsPage } from "~/features/platform/components/ModelGatewayPluginsPage";

export const Route = createFileRoute("/_app/platform/model-gateway-plugins")({
  component: ModelGatewayPluginsPage,
});
