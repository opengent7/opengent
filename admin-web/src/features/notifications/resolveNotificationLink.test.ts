import type { components } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import { resolveNotificationLink } from "~/features/notifications/resolveNotificationLink";

type Notification = components["schemas"]["Notification"];

const make = (over: Partial<Notification>): Notification => ({
  id: "ntf_1",
  type: "unknown",
  title: "Notice",
  body: "Body",
  data: {},
  created_at: "2026-12-08T00:00:00Z",
  ...over,
});

const slugs = (id: string) => (id === "tnt_acme" ? "acme" : undefined);

describe("resolveNotificationLink", () => {
  it("routes platform notifications without requiring a tenant slug", () => {
    expect(resolveNotificationLink(make({ type: "signup.pending" }), slugs)).toEqual({
      to: "/platform/signup-requests",
    });
    expect(resolveNotificationLink(make({ type: "runtime_rollout.paused" }), slugs)).toEqual({
      to: "/platform/runtimes",
      search: { tab: "rollouts" },
    });
  });

  it("routes tenant resource notifications to their target detail pages", () => {
    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "custom_image.build_failed",
          data: { build_id: "bld_1", custom_image_id: "img_1" },
        }),
        slugs,
      ),
    ).toEqual({
      to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
      params: { tenantSlug: "acme", buildId: "bld_1" },
    });

    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "break_glass.break_glass_approval_requested",
          data: { instance_id: "ins_1", grant_id: "grt_1" },
        }),
        slugs,
      ),
    ).toEqual({
      to: "/break-glass/$grantId",
      params: { grantId: "grt_1" },
      search: { tenant: "tnt_acme" },
    });

    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "node.firewall",
          data: { node_id: "nod_1", target_id: "tgt_1" },
        }),
        slugs,
      ),
    ).toEqual({
      to: "/t/$tenantSlug/targets/$targetId",
      params: { tenantSlug: "acme", targetId: "tgt_1" },
    });

    expect(
      resolveNotificationLink(
        make({ tenant_id: "tnt_acme", type: "egress.request.created" }),
        slugs,
      ),
    ).toEqual({
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug: "acme" },
      search: { tab: "requests" },
    });

    expect(
      resolveNotificationLink(make({ tenant_id: "tnt_acme", type: "egress.blocked" }), slugs),
    ).toEqual({
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug: "acme" },
      search: { tab: "blocks" },
    });

    expect(
      resolveNotificationLink(
        make({ tenant_id: "tnt_acme", type: "provider.request.created" }),
        slugs,
      ),
    ).toEqual({
      to: "/t/$tenantSlug/agents",
      params: { tenantSlug: "acme" },
      search: { tab: "requests" },
    });

    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "model_gateway.catalog_auto_disabled",
          data: { provider_id: "prv_1" },
        }),
        slugs,
      ),
    ).toEqual({
      to: "/t/$tenantSlug/config/model-gateway/$providerId",
      params: { tenantSlug: "acme", providerId: "prv_1" },
    });

    expect(
      resolveNotificationLink(
        make({ tenant_id: "tnt_acme", type: "model_gateway.catalog_auto_disabled" }),
        slugs,
      ),
    ).toEqual({
      to: "/t/$tenantSlug/config/model-gateway",
      params: { tenantSlug: "acme" },
    });
  });

  it("avoids bouncing non-tenant-admin users into tenant-admin-only routes", () => {
    const nonAdmin = { canManageTenant: () => false };
    expect(
      resolveNotificationLink(
        make({ tenant_id: "tnt_acme", type: "egress.request.decided" }),
        slugs,
        nonAdmin,
      ),
    ).toBeNull();
    expect(
      resolveNotificationLink(
        make({ tenant_id: "tnt_acme", type: "provider.request.decided" }),
        slugs,
        nonAdmin,
      ),
    ).toBeNull();
    expect(
      resolveNotificationLink(
        make({ tenant_id: "tnt_acme", type: "member.joined" }),
        slugs,
        nonAdmin,
      ),
    ).toBeNull();
    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "custom_image.build_failed",
          data: { build_id: "bld_1", custom_image_id: "img_1" },
        }),
        slugs,
        nonAdmin,
      ),
    ).toBeNull();
    // Project admins with custom_images.view retain access to build & image detail links.
    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "custom_image.build_failed",
          data: { build_id: "bld_1", custom_image_id: "img_1" },
        }),
        slugs,
        { canManageTenant: () => false, canViewCustomImages: () => true },
      ),
    ).toEqual({
      to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
      params: { tenantSlug: "acme", buildId: "bld_1" },
    });
    // Break-glass approval page remains accessible to instance owners regardless of tenant role.
    expect(
      resolveNotificationLink(
        make({
          tenant_id: "tnt_acme",
          type: "break_glass.break_glass_approval_requested",
          data: { instance_id: "ins_1", grant_id: "grt_1" },
        }),
        slugs,
        nonAdmin,
      ),
    ).toEqual({
      to: "/break-glass/$grantId",
      params: { grantId: "grt_1" },
      search: { tenant: "tnt_acme" },
    });
  });

  it("returns null when tenant slug cannot be resolved or type is unrecognized", () => {
    expect(
      resolveNotificationLink(make({ tenant_id: "tnt_unknown", type: "member.joined" }), slugs),
    ).toBeNull();
    expect(
      resolveNotificationLink(make({ tenant_id: "tnt_acme", type: "announcement.general" }), slugs),
    ).toBeNull();
  });
});
