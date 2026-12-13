import { createFileRoute } from "@tanstack/react-router";

import { AccountPasswordPage } from "~/features/auth/components/ChangePasswordPage";

export const Route = createFileRoute("/_app/account/password")({
  component: AccountPasswordPage,
});
