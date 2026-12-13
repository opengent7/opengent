import { createFileRoute } from "@tanstack/react-router";

import { MySessionsPage } from "~/features/auth/components/MySessionsPage";

export const Route = createFileRoute("/_app/account/sessions")({
  component: MySessionsPage,
});
