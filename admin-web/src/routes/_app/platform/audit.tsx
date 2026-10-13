import { createFileRoute } from "@tanstack/react-router";

import { SectionPlaceholder } from "~/components/SectionPlaceholder";

export const Route = createFileRoute("/_app/platform/audit")({
  component: () => <SectionPlaceholder navKey="platformAudit" />,
});
