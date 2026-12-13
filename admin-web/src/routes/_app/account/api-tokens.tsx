import { createFileRoute } from "@tanstack/react-router";

import { APITokensPage } from "~/features/api-tokens/components/APITokensPage";

export const Route = createFileRoute("/_app/account/api-tokens")({
  component: APITokensPage,
});
