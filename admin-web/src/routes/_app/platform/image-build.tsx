import { createFileRoute } from "@tanstack/react-router";

import { ImageBuildSettingsPage } from "~/features/platform/components/ImageBuildSettingsPage";

export const Route = createFileRoute("/_app/platform/image-build")({
  component: ImageBuildSettingsPage,
});
