import { createFileRoute } from "@tanstack/react-router";
import { SignupVerifyPage } from "~/features/auth/components/SignupVerifyPage";

export const Route = createFileRoute("/signup/verify")({ component: SignupVerifyPage });
