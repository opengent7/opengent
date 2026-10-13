import { createFileRoute, redirect } from "@tanstack/react-router";

import { SectionPlaceholder } from "~/components/SectionPlaceholder";
import { can } from "~/features/access/permissions";

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/$projectId")({
  beforeLoad: ({ context, params }) => {
    if (!can(context.access, "project.manage", { projectId: params.projectId })) {
      throw redirect({ to: "/t/$tenantSlug/projects", params: { tenantSlug: params.tenantSlug } });
    }
  },
  component: () => <SectionPlaceholder navKey="projects" />,
});
