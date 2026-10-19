import { createFileRoute } from "@tanstack/react-router";
import { SignupRequestsPage } from "~/features/platform/components/SignupRequestsPage";
import { signupRequestsSearch } from "~/features/platform/verification";

export const Route = createFileRoute("/_app/platform/signup-requests")({
  validateSearch: signupRequestsSearch,
  component: () => <SignupRequestsPage search={Route.useSearch()} />,
});
