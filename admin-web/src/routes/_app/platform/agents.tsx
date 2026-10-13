import { createFileRoute } from "@tanstack/react-router";

import { SectionPlaceholder } from "~/components/SectionPlaceholder";

export const Route = createFileRoute("/_app/platform/agents")({
  component: () => <SectionPlaceholder navKey="agentCatalog" />,
});
