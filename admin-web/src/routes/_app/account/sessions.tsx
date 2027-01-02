import { createFileRoute } from "@tanstack/react-router";

import { mySessionsQuery } from "~/features/auth/api";
import { MySessionsPage } from "~/features/auth/components/MySessionsPage";

export const Route = createFileRoute("/_app/account/sessions")({
  preloadStaleTime: 0,
  loader: ({ context, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(mySessionsQuery());
  },
  component: MySessionsPage,
});
