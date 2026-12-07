import type { TenantImagePolicyView } from "~/features/custom-images/api";

export const DEFAULT_IMAGE_SWITCHES = {
  build_before_approval: true,
  secret_scan_scope: "files_env_run",
  verification_mode: "first_build_per_revision",
  require_tenant_image_verification: false,
  blocked_runtime_action: "fallback",
  blocked_runtime_grace_hours: 24,
  upgrade_when_image_not_ready: "error",
  revision_rollout: "on_next_start",
  effective_switches: {
    verification_mode: "first_build_per_revision",
    blocked_runtime_action: "fallback",
    blocked_runtime_grace_hours: 24,
  },
  switch_floor: {
    verification_min_mode: "first_build_per_revision",
    allow_blocked_runtime_stay: false,
    blocked_runtime_max_grace_hours: 24,
  },
} as const satisfies Partial<TenantImagePolicyView>;
