import { createFileRoute } from "@tanstack/react-router";

import { SystemSettingsPage } from "~/features/platform/components/SystemSettingsPage";

export const Route = createFileRoute("/_app/platform/settings")({
  component: SystemSettingsPage,
});
