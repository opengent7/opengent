import { createFileRoute } from "@tanstack/react-router";

import { PoolPage } from "~/features/platform/components/PoolPage";

export const Route = createFileRoute("/_app/platform/pool/")({
  component: PoolPage,
});
