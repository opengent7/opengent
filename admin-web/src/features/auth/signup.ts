import { z } from "zod";

import { isApiError } from "~/api/errors";

/** Same URL rules as CreateTenantDialog; reserved slugs are checked by the server. */
export const TENANT_SLUG = /^[a-z0-9][a-z0-9-]{1,62}$/;

export function signupSchema(messages: {
  email: string;
  required: string;
  password: string;
  slug: string;
}) {
  return z.object({
    email: z.email(messages.email),
    name: z.string().trim().min(1, messages.required).max(100, messages.required),
    password: z.string().min(12, messages.password).max(256, messages.password),
    tenant_name: z.string().trim().min(1, messages.required).max(100, messages.required),
    tenant_slug: z.string().regex(TENANT_SLUG, messages.slug),
  });
}

export function signupErrorKey(error: unknown) {
  if (!isApiError(error)) return undefined;
  switch (error.code) {
    case "CONFLICT":
      return "signup.errors.conflict";
    case "RATE_LIMITED":
      return "signup.errors.rateLimited";
    case "PERMISSION_DENIED":
      return "signup.errors.disabled";
    case "INVALID_ARGUMENT":
      return "signup.errors.invalid";
    default:
      return undefined;
  }
}
