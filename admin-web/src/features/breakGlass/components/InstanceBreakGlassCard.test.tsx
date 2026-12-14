import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { TenantAccess } from "~/features/access/permissions";
import type { BreakGlassGrant } from "~/features/breakGlass/api";
import { InstanceBreakGlassCard } from "~/features/breakGlass/components/InstanceBreakGlassCard";

const mocks = vi.hoisted(() => ({
  grants: vi.fn(),
  action: vi.fn(),
  me: vi.fn(),
  access: vi.fn(),
}));

vi.mock("~/features/breakGlass/api", async () => {
  const actual = await vi.importActual<typeof import("~/features/breakGlass/api")>(
    "~/features/breakGlass/api",
  );
  return {
    ...actual,
    useBreakGlassGrants: mocks.grants,
    useBreakGlassAction: mocks.action,
  };
});
vi.mock("~/features/projects/api", () => ({
  useMemberNames: () => ({ member: () => undefined, name: (id?: string) => id ?? "" }),
}));
vi.mock("~/features/shell/context", () => ({
  useMe: mocks.me,
  useCurrentAccess: mocks.access,
}));

const grant: BreakGlassGrant = {
  id: "bgg_readonly",
  kind: "break_glass",
  instance_id: "ins_example",
  project_id: "prj_example",
  owner_id: "usr_owner",
  requester_id: "usr_requester",
  reason: "Investigate a stalled coding session",
  duration_minutes: 60,
  include_filesystem: false,
  approval_mode: "notify",
  status: "active",
  created_at: "2099-10-19T12:00:00Z",
  expires_at: "2099-10-19T13:00:00Z",
};

const instance: components["schemas"]["Instance"] = {
  id: grant.instance_id,
  project_id: grant.project_id,
  owner_id: grant.owner_id,
  name: "Example",
  environment_id: "ea59a095-3a71-56f1-bba3-3f5fb120672c",
  environment_id_status: "confirming",
  environment_id_pending: true,
  state: "running",
  desired_state: "running",
  instance_class: "standard",
  resources: { cpu_millis: 1000, memory_bytes: 1024, disk_bytes: 1024 },
  runtime_version_id: "rtv_example",
  status_reason: "",
  status_message: "",
  pinned: false,
  created_at: grant.created_at,
  updated_at: grant.created_at,
};

const tenantAccess: TenantAccess = {
  tenant: { id: "tnt_example", slug: "example", name: "Example", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const card = (
  <InstanceBreakGlassCard
    tenantId="tnt_example"
    tenantSlug="example"
    instance={instance}
    approvalMode="notify"
  />
);

function showGrant(overrides: Partial<BreakGlassGrant> = {}) {
  mocks.grants.mockReturnValue({ data: { items: [{ ...grant, ...overrides }] }, isPending: false });
}

describe("InstanceBreakGlassCard", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.me.mockReturnValue({ user: { id: "usr_requester" } });
    mocks.access.mockReturnValue(tenantAccess);
    showGrant();
    mocks.action.mockReturnValue({ isPending: false, reset: vi.fn() });
    vi.spyOn(window, "open").mockReturnValue(null);
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    ["owner", "tenant_admin", [], false],
    ["requester", "tenant_admin", [], true],
    ["requester", "member", ["prj_example"], true],
    ["requester", "member", ["prj_other"], false],
    ["requester", "member", [], false],
    ["requester", "auditor", [], false],
  ] as const)(
    "restricts requests for %s with role %s and managed projects %j",
    (user, tenantRole, managedProjectIds, allowed) => {
      mocks.me.mockReturnValue({ user: { id: `usr_${user}` } });
      mocks.access.mockReturnValue({ ...tenantAccess, tenantRole, managedProjectIds });
      render(card);

      expect(Boolean(screen.queryByRole("button", { name: "申请受控访问" }))).toBe(allowed);
    },
  );

  it("hides requests without tenant access", () => {
    mocks.access.mockReturnValue(null);
    render(card);

    expect(screen.queryByRole("button", { name: "申请受控访问" })).not.toBeInTheDocument();
  });

  it.each([
    ["requester", "active", true],
    ["requester", "pending", false],
    ["requester", "revoked", false],
    ["requester", "expired", false],
    ["owner", "active", false],
    ["unrelated", "active", false],
  ] as const)(
    "only allows an active grant's requester to connect: %s / %s",
    (user, status, visible) => {
      mocks.me.mockReturnValue({ user: { id: `usr_${user}` } });
      showGrant({ status });
      render(card);

      expect(Boolean(screen.queryByRole("button", { name: "打开只读会话" }))).toBe(visible);
    },
  );

  it("opens the platform read-only page outside the admin router without connecting here", async () => {
    const user = userEvent.setup();
    render(card);

    await user.click(screen.getByRole("button", { name: "打开只读会话" }));
    expect(window.open).toHaveBeenCalledWith(
      `${window.location.origin}/break-glass/bgg_readonly?tenant=tnt_example`,
      "_blank",
      "noopener,noreferrer",
    );
  });

  it.each([
    ["owner", "member", "pending", true],
    ["requester", "member", "active", true],
    ["unrelated", "tenant_admin", "active", true],
    ["unrelated", "member", "active", false],
    ["owner", "tenant_admin", "expired", false],
    ["requester", "tenant_admin", "revoked", false],
  ] as const)("restricts revoke for %s / %s / %s", (user, tenantRole, status, visible) => {
    mocks.me.mockReturnValue({ user: { id: `usr_${user}` } });
    mocks.access.mockReturnValue({ ...tenantAccess, tenantRole });
    showGrant({ status });
    render(card);

    expect(Boolean(screen.queryByRole("button", { name: "撤销" }))).toBe(visible);
  });
});
