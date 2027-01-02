import { createFileRoute } from "@tanstack/react-router";

import { signupRequestsQuery } from "~/features/platform/api";
import { SignupRequestsPage } from "~/features/platform/components/SignupRequestsPage";
import { signupRequestsSearch } from "~/features/platform/verification";

export const Route = createFileRoute("/_app/platform/signup-requests")({
  validateSearch: signupRequestsSearch,
  preloadStaleTime: 0,
  loaderDeps: ({ search }) => ({ status: search.status, cursor: search.cursor }),
  loader: ({ context, deps, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(
      signupRequestsQuery(deps.status === "all" ? undefined : deps.status, deps.cursor),
    );
  },
  component: () => <SignupRequestsPage search={Route.useSearch()} />,
});
