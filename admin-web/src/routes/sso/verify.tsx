import { createFileRoute } from "@tanstack/react-router";

import { SSOVerifyPage } from "~/features/auth/components/SSOVerifyPage";

export const Route = createFileRoute("/sso/verify")({ component: SSOVerifyPage });
