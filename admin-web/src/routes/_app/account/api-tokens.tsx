import { createFileRoute } from "@tanstack/react-router";

import { myAPITokensQuery } from "~/features/api-tokens/api";
import { APITokensPage } from "~/features/api-tokens/components/APITokensPage";

export const Route = createFileRoute("/_app/account/api-tokens")({
  preloadStaleTime: 0,
  loader: ({ context, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(myAPITokensQuery(context.me.user.id));
  },
  component: APITokensPage,
});
