import { createFileRoute } from "@tanstack/react-router";

import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";

export const Route = createFileRoute("/_app/platform/agents")({
  component: AgentCatalogPage,
});
