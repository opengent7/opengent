import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { ProjectsPage } from "~/features/tenants/components/ProjectsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/")({
  beforeLoad: requireCan("projects.view"),
  component: ProjectsPage,
});
