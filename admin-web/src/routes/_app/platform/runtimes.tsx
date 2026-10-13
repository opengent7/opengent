import { createFileRoute } from "@tanstack/react-router";

import { RuntimesPage } from "~/features/platform/components/RuntimesPage";

export const Route = createFileRoute("/_app/platform/runtimes")({
  component: RuntimesPage,
});
