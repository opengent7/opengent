import { createFileRoute } from "@tanstack/react-router";

import { SectionPlaceholder } from "~/components/SectionPlaceholder";

export const Route = createFileRoute("/_app/platform/tenants")({
  component: () => <SectionPlaceholder navKey="tenants" />,
});
