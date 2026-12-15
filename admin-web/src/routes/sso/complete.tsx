import { createFileRoute } from "@tanstack/react-router";

import { SSOCompletePage } from "~/features/auth/components/SSOCompletePage";

export const Route = createFileRoute("/sso/complete")({ component: SSOCompletePage });
